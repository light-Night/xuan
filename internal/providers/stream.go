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

// Stream rechecks selection and consent before looking up credentials. A
// transient failure observed before any output is retried on the same endpoint;
// interruptions never replay prompts on another model.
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
	}

	// A retry must never replay a request whose deltas already reached the
	// task, so track the first emit across attempts.
	emitted := false
	track := func(d Delta) error {
		emitted = true
		return emit(d)
	}

	var last error
	for attempt := 0; ; attempt++ {
		out := &output{emit: track, key: key, tools: req.Tools, turn: len(req.Messages)}
		last = r.send(ctx, sel, target, body, key, out)
		if last == nil {
			return nil
		}
		if emitted || ctx.Err() != nil || attempt >= r.retries || !retryable(last) {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(r.retryDelay(attempt)):
		}
	}
}

// send performs a single attempt. The caller decides whether a failed attempt
// is retryable.
func (r *Router) send(ctx context.Context, sel Selection, target string, body []byte, key string, out *output) error {
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return ErrConfig
	}
	post.Header.Set("Content-Type", "application/json")
	if sel.Kind != Ollama {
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
		return statusError(resp.StatusCode)
	}
	err = readEvents(ctx, activeReader{resp.Body, func() { idle.Reset(r.idle) }}, sel.Kind, out)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && run.Err() != nil {
		return context.Cause(run)
	}
	return err
}

// statusError carries the HTTP status without exposing the response body or
// endpoint identity. It unwraps to ErrUpstream for callers that only care that
// the model service failed.
type statusError int

func (e statusError) Error() string { return fmt.Sprintf("%s (HTTP %d)", ErrUpstream, int(e)) }
func (e statusError) Unwrap() error { return ErrUpstream }

// transportError marks a connection-level failure. It unwraps to ErrUpstream
// so existing classification is unchanged, but lets the retry loop tell it
// apart from a malformed or model-reported response.
type transportError struct{}

func (transportError) Error() string { return ErrUpstream.Error() }
func (transportError) Unwrap() error { return ErrUpstream }

// retryable reports whether a failed attempt may be replayed on the same
// endpoint. Only rate limiting, server errors and connection failures seen
// before any output are eligible; model-reported faults and cancellations are
// never retried.
func retryable(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var status statusError
	if errors.As(err, &status) {
		return status == http.StatusTooManyRequests || status >= 500
	}
	var transport transportError
	return errors.As(err, &transport)
}

func (r *Router) retryDelay(attempt int) time.Duration {
	d := r.backoff
	for i := 0; i < attempt && d < maxBackoff; i++ {
		d *= 2
	}
	if d > maxBackoff {
		return maxBackoff
	}
	return d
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
	return transportError{}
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
