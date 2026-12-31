// Package server exposes two disjoint handlers: authenticated browser traffic
// and Mac-only policy management on the local Unix socket.
package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"time"

	"xuan/internal/access"
	"xuan/internal/agent"
	"xuan/internal/knowledge"
	"xuan/internal/providers"
	"xuan/internal/store"
)

type Server struct {
	Store  *store.Store
	Agent  *agent.Controller
	Access *access.Manager
}

type object = map[string]any
type endpoint func(*http.Request, access.Device) (any, error)

func (fn endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	d, _ := access.DeviceFrom(r.Context())
	v, err := fn(r, d)
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, agent.ErrDenied):
			status = http.StatusForbidden
		case errors.Is(err, sql.ErrNoRows), errors.Is(err, knowledge.ErrNotFound):
			status = http.StatusNotFound
		case errors.Is(err, agent.ErrState):
			status = http.StatusConflict
		}
		w.WriteHeader(status)
		v = object{"error": agent.SafeError(err)}
	} else if v == nil {
		v = object{"ok": true}
	}
	_ = json.NewEncoder(w).Encode(v)
}

func decode(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		return agent.ErrInvalid
	}
	return nil
}

func (s Server) Admin() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /admin/config", endpoint(func(_ *http.Request, _ access.Device) (any, error) {
		return s.Agent.SavedConfig(), nil
	}))
	mux.Handle("PUT /admin/config", endpoint(func(r *http.Request, _ access.Device) (any, error) {
		cfg := agent.Config{Roots: []agent.Root{}, Commands: []agent.Command{}, MCP: []agent.Server{}}
		if err := decode(r, &cfg); err != nil {
			return nil, err
		}
		return nil, s.Agent.Configure(r.Context(), cfg)
	}))
	mux.Handle("POST /admin/reindex", endpoint(func(r *http.Request, _ access.Device) (any, error) {
		return nil, s.Agent.Reindex(r.Context())
	}))
	mux.Handle("GET /admin/folder-request", endpoint(func(r *http.Request, _ access.Device) (any, error) {
		return object{"pending": s.Agent.PendingFolder(r.Context(), r.URL.Query().Get("wait") == "1")}, nil
	}))
	mux.Handle("POST /admin/folder-request", endpoint(func(r *http.Request, _ access.Device) (any, error) {
		var in struct {
			ID    string `json:"id"`
			Allow *bool  `json:"allow"`
			Path  string `json:"path"`
		}
		if decode(r, &in) != nil || in.Allow == nil || in.ID == "" {
			return nil, agent.ErrInvalid
		}
		return nil, s.Agent.ConfirmFolder(r.Context(), in.ID, *in.Allow, in.Path)
	}))
	return s.Access.Admin(mux)
}

func (s Server) Public(web fs.FS) http.Handler {
	mux := http.NewServeMux()
	s.modelRoutes(mux)
	mux.Handle("GET /api/session", endpoint(s.session))
	mux.Handle("GET /api/projects", endpoint(func(r *http.Request, d access.Device) (any, error) {
		projects, err := s.Agent.Projects(r.Context(), d)
		return object{"projects": projects}, err
	}))
	mux.Handle("POST /api/projects", endpoint(func(r *http.Request, d access.Device) (any, error) {
		var in agent.ProjectSpec
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return s.Agent.CreateProject(r.Context(), d, in)
	}))
	mux.Handle("POST /api/folders", endpoint(func(r *http.Request, d access.Device) (any, error) {
		var in struct {
			Root string `json:"root"`
			Path string `json:"path"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		names, binding, err := s.Agent.Folders(d, in.Root, in.Path)
		return object{"folders": names, "binding": binding}, err
	}))
	mux.Handle("POST /api/folder-requests", endpoint(func(r *http.Request, d access.Device) (any, error) {
		var in agent.FolderChange
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return s.Agent.RequestFolder(d, r.TLS != nil, in)
	}))
	for _, pattern := range []string{"GET /api/folder-requests/{id}", "DELETE /api/folder-requests/{id}"} {
		mux.Handle(pattern, endpoint(func(r *http.Request, d access.Device) (any, error) {
			return s.Agent.FolderStatus(d, r.PathValue("id"), r.Method == http.MethodDelete)
		}))
	}
	mux.Handle("GET /api/tasks", endpoint(s.list))
	mux.Handle("POST /api/tasks", endpoint(func(r *http.Request, d access.Device) (any, error) {
		spec := agent.Spec{LocalOnly: true}
		if err := decode(r, &spec); err != nil {
			return nil, err
		}
		return s.Agent.Start(r.Context(), d, spec)
	}))
	mux.Handle("GET /api/tasks/{id}", endpoint(s.task))
	mux.Handle("DELETE /api/tasks/{id}", endpoint(func(r *http.Request, d access.Device) (any, error) {
		deleted, err := s.Agent.DeleteTasks(r.Context(), d, []string{r.PathValue("id")}, r.URL.Query().Get("thread") == "1")
		return object{"deleted": deleted}, err
	}))
	mux.Handle("POST /api/tasks/delete", endpoint(func(r *http.Request, d access.Device) (any, error) {
		var in struct {
			IDs    []string `json:"ids"`
			Thread *bool    `json:"thread"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		includeThread := true
		if in.Thread != nil {
			includeThread = *in.Thread
		}
		deleted, err := s.Agent.DeleteTasks(r.Context(), d, in.IDs, includeThread)
		return object{"deleted": deleted}, err
	}))
	mux.Handle("GET /api/stats/tokens", endpoint(s.tokenStats))
	mux.Handle("GET /api/tasks/{id}/audit", endpoint(func(r *http.Request, d access.Device) (any, error) {
		if _, err := s.task(r, d); err != nil {
			return nil, err
		}
		events, err := s.Store.Audit(r.Context(), r.PathValue("id"))
		return object{"events": events}, err
	}))
	mux.Handle("POST /api/tasks/{id}/run", endpoint(func(r *http.Request, d access.Device) (any, error) {
		var in struct {
			Steps []string `json:"steps"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return nil, s.Agent.Run(r.Context(), d, r.PathValue("id"), in.Steps)
	}))
	mux.Handle("POST /api/tasks/{id}/stop", endpoint(func(r *http.Request, d access.Device) (any, error) {
		return nil, s.Agent.Stop(r.Context(), d, r.PathValue("id"))
	}))
	mux.Handle("POST /api/tasks/{id}/approve", endpoint(func(r *http.Request, d access.Device) (any, error) {
		var in struct {
			ID    string `json:"id"`
			Allow *bool  `json:"allow"`
		}
		if decode(r, &in) != nil || in.Allow == nil || in.ID == "" {
			return nil, agent.ErrInvalid
		}
		return nil, s.Agent.Decide(r.Context(), d, r.PathValue("id"), in.ID, *in.Allow)
	}))
	mux.HandleFunc("GET /api/events", s.events)
	mux.Handle("GET /api/search", endpoint(func(r *http.Request, d access.Device) (any, error) {
		if !d.Has("read") {
			return nil, agent.ErrDenied
		}
		refs, err := s.Agent.Search(r.Context(), r.URL.Query().Get("q"), r.URL.Query()["root"])
		return object{"citations": refs}, err
	}))
	mux.Handle("POST /api/search/reindex", endpoint(func(r *http.Request, d access.Device) (any, error) {
		if !d.Has("read") {
			return nil, agent.ErrDenied
		}
		return object{"ok": true}, s.Agent.Reindex(r.Context())
	}))
	for _, pattern := range []string{"GET /api/memories", "POST /api/memories", "PUT /api/memories/{id}", "DELETE /api/memories/{id}"} {
		mux.Handle(pattern, endpoint(s.memories))
	}
	mux.Handle("GET /api/memory-candidates", endpoint(s.memoryCandidates))
	mux.Handle("POST /api/memory-candidates/{id}", endpoint(s.memoryCandidates))
	for _, pattern := range []string{"GET /api/skills", "POST /api/skills", "PUT /api/skills/{id}", "DELETE /api/skills/{id}"} {
		mux.Handle(pattern, endpoint(s.skills))
	}
	for _, pattern := range []string{"GET /api/schedules", "POST /api/schedules", "PUT /api/schedules/{id}", "DELETE /api/schedules/{id}"} {
		mux.Handle(pattern, endpoint(s.schedules))
	}
	mux.Handle("POST /api/schedules/{id}/run", endpoint(func(r *http.Request, d access.Device) (any, error) {
		return s.Agent.RunSchedule(r.Context(), d, r.PathValue("id"))
	}))
	mux.Handle("GET /api/", http.NotFoundHandler())
	static := http.FileServerFS(web)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'")
		static.ServeHTTP(w, r)
	})
	return s.Access.Public(mux)
}

func (s Server) session(r *http.Request, d access.Device) (any, error) {
	cfg := s.Agent.Config()
	models, roots := []object{}, []object{}
	for _, model := range cfg.Models {
		local := model.Kind == providers.Ollama
		if local || d.Has("cloud") {
			ctxTokens := model.Capabilities.ContextTokens
			if ctxTokens <= 0 {
				ctxTokens = providers.DefaultContextTokens(model.Kind)
			}
			models = append(models, object{
				"id": model.ID, "name": model.Name, "model": model.Model,
				"provider": model.Kind, "local": local, "contextTokens": ctxTokens,
			})
		}
	}
	if d.Has("read") || d.Has("write") {
		for _, root := range cfg.Roots {
			roots = append(roots, object{"id": root.ID, "name": root.Name, "writable": root.Writable})
		}
	}
	return object{"device": d, "csrf": access.CSRFFrom(r.Context()), "models": models,
		"manageModels": directModelAccess(r), "roots": roots}, nil
}

func (s Server) memories(r *http.Request, d access.Device) (any, error) {
	if !d.Has("memory") {
		return nil, agent.ErrDenied
	}
	k := s.Agent.Knowledge
	ctx, id := r.Context(), r.PathValue("id")
	switch r.Method {
	case http.MethodGet:
		rows, err := k.ListMemories(ctx)
		return object{"memories": rows}, err
	case http.MethodDelete:
		return nil, k.DeleteMemory(ctx, id)
	}
	var in struct {
		Text string `json:"text"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if r.Method == http.MethodPost {
		return k.CreateMemory(ctx, in.Text)
	}
	return k.UpdateMemory(ctx, id, in.Text)
}

func (s Server) memoryCandidates(r *http.Request, d access.Device) (any, error) {
	if !d.Has("memory") {
		return nil, agent.ErrDenied
	}
	k := s.Agent.Knowledge
	ctx := r.Context()
	if r.Method == http.MethodGet {
		rows, err := k.ListCandidates(ctx)
		return object{"candidates": rows}, err
	}
	var in struct {
		Confirm *bool `json:"confirm"`
	}
	if decode(r, &in) != nil || in.Confirm == nil {
		return nil, agent.ErrInvalid
	}
	if *in.Confirm {
		return k.ConfirmCandidate(ctx, r.PathValue("id"))
	}
	return nil, k.DismissCandidate(ctx, r.PathValue("id"))
}

func (s Server) skills(r *http.Request, d access.Device) (any, error) {
	ctx, id := r.Context(), r.PathValue("id")
	switch r.Method {
	case http.MethodGet:
		rows, err := s.Agent.Skills(ctx, d)
		return object{"skills": rows}, err
	case http.MethodDelete:
		return nil, s.Agent.DeleteSkill(ctx, d, id)
	}
	var in agent.SkillSpec
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if r.Method == http.MethodPost {
		return s.Agent.CreateSkill(ctx, d, in)
	}
	return s.Agent.UpdateSkill(ctx, d, id, in)
}

func (s Server) schedules(r *http.Request, d access.Device) (any, error) {
	ctx, id := r.Context(), r.PathValue("id")
	switch r.Method {
	case http.MethodGet:
		rows, err := s.Agent.Schedules(ctx, d)
		return object{"schedules": rows}, err
	case http.MethodDelete:
		return nil, s.Agent.DeleteSchedule(ctx, d, id)
	}
	var in agent.ScheduleSpec
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if r.Method == http.MethodPost {
		return s.Agent.CreateSchedule(ctx, d, in)
	}
	return s.Agent.UpdateSchedule(ctx, d, id, in)
}

func (s Server) task(r *http.Request, d access.Device) (any, error) {
	t, err := s.Store.Get(r.Context(), r.PathValue("id"))
	if err != nil || !agent.Visible(d, t) {
		return nil, sql.ErrNoRows
	}
	s.Agent.AttachApproval(d, &t)
	return t, nil
}

func (s Server) list(r *http.Request, d access.Device) (any, error) {
	tasks, seq, err := s.Store.List(r.Context())
	if err != nil {
		return nil, err
	}
	visible := tasks[:0]
	for _, t := range tasks {
		if agent.Visible(d, t) {
			s.Agent.AttachApproval(d, &t)
			visible = append(visible, t)
		}
	}
	return object{"tasks": visible, "seq": seq}, nil
}

func parseTimeParam(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	if ms, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if ms < 0 {
			return 0, agent.ErrInvalid
		}
		return ms, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC().UnixMilli(), nil
	}
	return 0, agent.ErrInvalid
}

func (s Server) tokenStats(r *http.Request, d access.Device) (any, error) {
	if !d.Has("chat") {
		return nil, agent.ErrDenied
	}
	q := r.URL.Query()
	fromMs, err := parseTimeParam(q.Get("from"))
	if err != nil {
		return nil, err
	}
	toMs, err := parseTimeParam(q.Get("to"))
	if err != nil {
		return nil, err
	}
	if fromMs > 0 && toMs > 0 && fromMs > toMs {
		return nil, agent.ErrInvalid
	}
	tzOffset := 0
	if raw := q.Get("tzOffset"); raw != "" {
		tzOffset, err = strconv.Atoi(raw)
		if err != nil {
			return nil, agent.ErrInvalid
		}
	}
	return s.Store.TokenStats(r.Context(), store.UsageQuery{
		FromMs:          fromMs,
		ToMs:            toMs,
		ModelID:         q.Get("model"),
		TZOffsetMinutes: tzOffset,
	})
}

func (s Server) events(w http.ResponseWriter, r *http.Request) {
	d, ok := access.DeviceFrom(r.Context())
	if !ok || r.Method != http.MethodGet {
		http.Error(w, "unauthorized", 401)
		return
	}
	var after int64
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("after")
	}
	if raw != "" {
		cursor, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || cursor < 0 {
			http.Error(w, "invalid cursor", 400)
			return
		}
		after = cursor
	}
	ctrl := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	if err := ctrl.Flush(); err != nil {
		return
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	visible := map[string]bool{}
	for {
		events, wake, err := s.Store.Events(r.Context(), after)
		if err != nil {
			return
		}
		for _, event := range events {
			if r.Context().Err() != nil {
				return
			}
			after = event.Seq
			if event.Task != nil {
				visible[event.TaskID] = agent.Visible(d, *event.Task)
				s.Agent.AttachApproval(d, event.Task)
			} else if event.Type == "deleted" {
				delete(visible, event.TaskID)
			} else if _, ok := visible[event.TaskID]; !ok {
				// The cursor can resume in the middle of a stream.
				t, err := s.Store.Get(r.Context(), event.TaskID)
				if err != nil {
					if errors.Is(err, sql.ErrNoRows) {
						continue
					}
					return
				}
				visible[event.TaskID] = agent.Visible(d, t)
			}
			if event.Type != "deleted" && !visible[event.TaskID] {
				continue
			}
			data, err := json.Marshal(event)
			if err != nil {
				return
			}
			_ = ctrl.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.Seq, data); err != nil || ctrl.Flush() != nil {
				return
			}
			_ = ctrl.SetWriteDeadline(time.Time{})
		}
		if len(events) > 0 {
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-tick.C:
			if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil || ctrl.Flush() != nil {
				return
			}
		}
	}
}
