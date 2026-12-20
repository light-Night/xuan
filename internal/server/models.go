package server

import (
	"net/http"
	"strings"

	"xuan/internal/access"
	"xuan/internal/agent"
	"xuan/internal/providers"
)

// Only called behind access.Public: HTTP already requires a literal loopback
// peer, the local Host and a pairing bound to the local origin. The HTTPS
// relay also connects from loopback, but can never use these routes.
func directModelAccess(r *http.Request) bool {
	if r.TLS != nil {
		return false
	}
	for name := range r.Header {
		if name == "Forwarded" || name == "Via" || name == "X-Real-Ip" || strings.HasPrefix(name, "X-Forwarded-") {
			return false
		}
	}
	return true
}

func (s Server) modelRoutes(mux *http.ServeMux) {
	local := func(fn endpoint) endpoint {
		return func(r *http.Request, d access.Device) (any, error) {
			if !directModelAccess(r) || !d.Has("chat") {
				return nil, agent.ErrDenied
			}
			return fn(r, d)
		}
	}
	mux.Handle("GET /api/settings/models", local(s.modelSettings))
	mux.Handle("POST /api/settings/models", local(func(r *http.Request, d access.Device) (any, error) {
		var in struct {
			agent.ModelChange
			Key string `json:"key"`
		}
		r.Body = http.MaxBytesReader(nil, r.Body, 32<<10)
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if err := s.Agent.ChangeModel(r.Context(), d.ID, in.ModelChange, in.Key); err != nil {
			return nil, err
		}
		return s.modelSettings(r, d)
	}))
	mux.Handle("GET /api/settings/ollama", local(func(r *http.Request, d access.Device) (any, error) {
		base, tags, err := providers.Installed(r.Context(), s.Agent.Config().Models)
		return object{"url": base, "tags": tags}, err
	}))
}

func (s Server) modelSettings(_ *http.Request, _ access.Device) (any, error) {
	models := s.Agent.Config().Models
	list := make([]object, 0, len(models))
	for _, m := range models {
		list = append(list, object{"id": m.ID, "name": m.Name, "model": m.Model, "provider": m.Kind, "url": m.BaseURL})
	}
	return object{"models": list, "revision": agent.ModelRevision(models)}, nil
}
