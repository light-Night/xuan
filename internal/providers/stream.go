package providers

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Stream rechecks selection and consent before looking up credentials. It
// makes one request; interruptions never replay prompts on another model.
func (r *Router) Stream(ctx context.Context, req Request, emit Emit) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if emit == nil {
		return ErrRequest
	}
	sel, err := r.Route(req)
	if err != nil {
		return err
	}
	if sel.ApprovalDigest != req.Approval {
		return ErrConsent
	}
	target, body, err := payload(sel.Endpoint, req)
	if err != nil {
		return err
	}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return ErrConfig
	}
	post.Header.Set("Content-Type", "application/json")
	var key string
	if sel.Kind != Ollama {
		key, err = r.keys.Lookup(ctx, sel.BaseURL)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || key == "" || strings.IndexFunc(key, func(c rune) bool { return c <= ' ' || c > '~' }) >= 0 {
			return ErrKeychain
		}
		if bytes.Contains(body, []byte(key)) {
			return ErrRequest
		}
		post.Header.Set("Accept", "text/event-stream")
		switch sel.Kind {
		case OpenAI:
			post.Header.Set("Authorization", "Bearer "+key)
		case Anthropic:
			post.Header.Set("x-api-key", key)
			post.Header.Set("anthropic-version", "2023-06-01")
		case Gemini:
			post.Header.Set("x-goog-api-key", key)
		}
	}

	// Keep the caller's cancellation distinct from a silent model service.
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(r.idle, func() { cancel(context.DeadlineExceeded) })
	defer idle.Stop()
	resp, err := r.client.Do(post.WithContext(run))
	if err != nil {
		if ctx.Err() == nil && run.Err() != nil {
			return context.Cause(run)
		}
		return safeTransportError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w (HTTP %d)", ErrUpstream, resp.StatusCode)
	}
	out := &output{emit: emit, key: key, tools: req.Tools, turn: len(req.Messages)}
	err = readEvents(ctx, activeReader{resp.Body, func() { idle.Reset(r.idle) }}, sel.Kind, out)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && run.Err() != nil {
		return context.Cause(run)
	}
	return err
}

type activeReader struct {
	io.Reader
	active func()
}

func (r activeReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.active()
	}
	return n, err
}

// Never return URL errors, response bodies or Keychain diagnostics to the
// caller: errors can become durable audit records and browser events.
func safeTransportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return ErrUpstream
}

const (
	maxEvent  = 2 << 20
	maxStream = 32 << 20
)

func readEvents(ctx context.Context, body io.Reader, kind Kind, out *output) error {
	limited := &io.LimitedReader{R: body, N: maxStream}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 4096), maxEvent)
	var data bytes.Buffer
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scanner.Bytes()
		if kind != Ollama {
			// SSE allows comments, named events and multiline data.
			if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				if data.Len()+len(value) >= maxEvent {
					return outputLimit
				}
				data.Write(bytes.TrimPrefix(value, []byte(" ")))
				data.WriteByte('\n')
			}
			if len(line) > 0 || data.Len() == 0 {
				continue
			}
			line = data.Bytes()
			data.Reset()
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		done, err := out.consume(kind, line)
		if err != nil {
			return err
		}
		if done {
			return out.finish(ctx)
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return outputLimit
		}
		return safeTransportError(ctx, err)
	}
	if limited.N == 0 {
		return outputLimit
	}
	// A clean EOF without the protocol's completion marker is not success.
	return missingDone
}
