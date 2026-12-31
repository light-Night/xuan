package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"time"

	"xuan/internal/providers"
	"xuan/internal/tools"
)

const (
	maxTurns = 24
	// Consecutive exchanges in which every read-only call failed.
	maxFailedTurns = 2
	// Time spent working. Waiting for the user's approval does not count.
	taskBudget = time.Hour

	lastTurnNotice = "\n\nThe tool budget for this task is used up. Do not call any more tools. Answer now with what you have found, and state clearly what is still unfinished or unverified."

	// A local model can stop after a thinking-only turn, leaving the answer
	// empty. Ask once for plain text before failing the task.
	emptyAnswerNotice = "Write the final answer now as plain text. Do not call any tools."
)

// budget is a deadline that can be paused. Its owner serializes calls.
type budget struct {
	timer   *time.Timer
	left    time.Duration
	started time.Time
}

func withBudget(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc, *budget) {
	ctx, cancel := context.WithCancelCause(parent)
	b := &budget{left: limit, started: time.Now()}
	b.timer = time.AfterFunc(limit, func() { cancel(context.DeadlineExceeded) })
	return ctx, func() {
		b.timer.Stop()
		cancel(context.Canceled)
	}, b
}

func (b *budget) pause() {
	if b.timer.Stop() {
		b.left -= time.Since(b.started)
	}
}

func (b *budget) resume() {
	b.started = time.Now()
	b.timer.Reset(b.left)
}

func timedOut(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}

func readOnly(call providers.ToolCall) bool {
	return slices.Contains([]string{tools.Read, tools.List, tools.Find, tools.Grep, tools.Document, tools.Web, tools.Search}, call.Name)
}

// recovery returns the message that lets the model work around a failed
// read-only call. It is empty when the task must stop: denied or expired
// approvals, paths outside the grant, and anything with side effects. The
// text is fixed so that it never reflects paths, URLs or transport errors.
func recovery(ctx context.Context, call providers.ToolCall, err error, project bool) string {
	if ctx.Err() != nil || !readOnly(call) {
		return ""
	}
	switch {
	case errors.Is(err, tools.ErrPath), errors.Is(err, errProjectRoot):
		if project {
			return `Error: incorrect project path or root. Omit root. Use list with {"path":"."} to find the file. If unavailable, ask for its relative path.`
		}
		return "Error: path not found or wrong type. Check the root ID and relative path. If unavailable, ask the user for the path."
	case errors.Is(err, tools.ErrLimit):
		return "Error: the content exceeds the size limit and was not returned. Use a smaller or more specific source, or tell the user."
	case errors.Is(err, tools.ErrChanged):
		return "Error: the file changed while it was being read. Read it again if you still need it."
	case errors.Is(err, context.DeadlineExceeded):
		return "Error: the operation timed out. Try another source or continue without it."
	case errors.Is(err, tools.ErrFailed):
		return "Error: the operation failed and returned nothing. Try another source or continue without it."
	case errors.Is(err, tools.ErrInvalid):
		if call.Name == tools.Read || call.Name == tools.List {
			var args struct{ Path string }
			if json.Unmarshal(call.Arguments, &args) != nil || !fs.ValidPath(args.Path) {
				return ""
			}
		}
		return "Error: invalid arguments, or the content is not readable text. Correct the call, try another source, or tell the user."
	}
	return ""
}
