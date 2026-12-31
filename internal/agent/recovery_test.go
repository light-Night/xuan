package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xuan/internal/access"
	"xuan/internal/providers"
	"xuan/internal/store"
	"xuan/internal/tools"
)

const answerFrame = `{"done":true,"message":{"content":"finished"}}`

func toolFrame(calls ...string) string {
	for i, call := range calls {
		name, args, _ := strings.Cut(call, " ")
		calls[i] = fmt.Sprintf(`{"function":{"name":%q,"arguments":%s}}`, name, args)
	}
	return `{"done":true,"message":{"tool_calls":[` + strings.Join(calls, ",") + `]}}`
}

// scripted runs a task on "notes" against a model that answers with reply(n)
// for the nth request, and returns the request bodies through the pointer.
func scripted(t *testing.T, setup func(*Controller, string), reply func(n int) string) (*Controller, access.Device, store.Task, *[]string) {
	t.Helper()
	var bodies []string // the task sends one request at a time
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		io.WriteString(w, reply(len(bodies))+"\n")
	}))
	t.Cleanup(mock.Close)
	c, d := controller(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.md"), []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := c.Config()
	cfg.Roots = []Root{{ID: "notes", Path: dir, Writable: true}}
	cfg.Models = []providers.Endpoint{{ID: "local", Kind: providers.Ollama, Model: "mock", BaseURL: mock.URL}}
	if err := c.Configure(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if setup != nil {
		setup(c, dir)
	}
	task, err := c.Start(t.Context(), d, Spec{
		Prompt: "go", LocalOnly: true, AutoRun: true, Permissions: []string{"read", "write"}, Roots: []string{"notes"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c, d, task, &bodies
}

func TestReadFailuresReturnToModel(t *testing.T) {
	ok := `read {"root":"notes","path":"ok.md"}`
	for _, tc := range []struct{ name, path, want string }{
		{"missing", "gone.md", "path not found"},
		{"too large", "big.md", "size limit"},
		{"not text", "data.bin", "not readable text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, d, task, bodies := scripted(t, func(_ *Controller, dir string) {
				os.WriteFile(filepath.Join(dir, "big.md"), []byte(strings.Repeat("x", 200<<10)), 0600)
				os.WriteFile(filepath.Join(dir, "data.bin"), []byte{0xff, 0, 0xfe}, 0600)
			}, func(n int) string {
				// A success in between must reset the failure count.
				if n > 6 {
					return answerFrame
				}
				if n%2 == 0 {
					return toolFrame(ok)
				}
				return toolFrame(`read {"root":"notes","path":"` + tc.path + `"}`)
			})
			done := waitStatus(t, c, d, task.ID, "completed")
			if done.Answer != "finished" || len(*bodies) != 7 || !strings.Contains((*bodies)[1], tc.want) {
				t.Fatalf("answer %q after %d requests: %s", done.Answer, len(*bodies), (*bodies)[1])
			}
			audit, err := c.store.Audit(t.Context(), task.ID)
			raw, _ := json.Marshal(audit)
			if err != nil || !strings.Contains(string(raw), "tool_error") || strings.Contains(string(raw), tc.path) {
				t.Fatal("incorrect audit", string(raw), err)
			}
		})
	}
}

func TestRepeatedReadFailuresStop(t *testing.T) {
	c, d, task, bodies := scripted(t, nil, func(int) string {
		return toolFrame(`read {"root":"notes","path":"gone.md"}`)
	})
	failed := waitStatus(t, c, d, task.ID, "failed")
	if failed.Error != tools.ErrPath.Error() || len(*bodies) != maxFailedTurns+1 {
		t.Fatal(failed.Error, len(*bodies))
	}
}

func TestFailedReadNeverContinuesToWriteInSameExchange(t *testing.T) {
	c, d, task, bodies := scripted(t, nil, func(int) string {
		return toolFrame(`read {"root":"notes","path":"gone.md"}`, `write {"root":"notes","path":"new.md","content":"guess"}`)
	})
	if failed := waitStatus(t, c, d, task.ID, "failed"); failed.Error != tools.ErrPath.Error() || len(*bodies) != 1 {
		t.Fatal(failed.Error, len(*bodies))
	}
}

func TestDeniedWriteStillStops(t *testing.T) {
	c, d, task, bodies := scripted(t, nil, func(int) string {
		return toolFrame(`write {"root":"notes","path":"new.md","content":"x"}`)
	})
	waiting := waitStatus(t, c, d, task.ID, "waiting")
	if err := c.Decide(t.Context(), d, task.ID, waiting.Approval.ID, false); err != nil {
		t.Fatal(err)
	}
	if failed := waitStatus(t, c, d, task.ID, "failed"); failed.Error != tools.ErrDenied.Error() || len(*bodies) != 1 {
		t.Fatal(failed.Error, len(*bodies))
	}
}

func TestLastTurnAsksForAnswerInsteadOfFailing(t *testing.T) {
	for _, obeys := range []bool{true, false} {
		c, d, task, bodies := scripted(t, nil, func(n int) string {
			if n == maxTurns && obeys {
				return answerFrame
			}
			return toolFrame(`read {"root":"notes","path":"ok.md"}`)
		})
		status := map[bool]string{true: "completed", false: "failed"}[obeys]
		done := waitStatus(t, c, d, task.ID, status)
		notice := "tool budget for this task is used up"
		if len(*bodies) != maxTurns || strings.Contains((*bodies)[maxTurns-2], notice) || !strings.Contains((*bodies)[maxTurns-1], notice) {
			t.Fatal("notice missing or early after", len(*bodies))
		}
		if obeys && done.Answer != "finished" || !obeys && done.Error != errLimit.Error() {
			t.Fatal(done.Answer, done.Error)
		}
	}
}

func TestApprovalWaitDoesNotUseTaskBudget(t *testing.T) {
	const limit = time.Second
	c, d, task, _ := scripted(t, func(c *Controller, _ string) { c.budget = limit }, func(n int) string {
		if n == 1 {
			return toolFrame(`write {"root":"notes","path":"new.md","content":"x"}`)
		}
		return answerFrame
	})
	waiting := waitStatus(t, c, d, task.ID, "waiting")
	time.Sleep(limit + 200*time.Millisecond)
	if err := c.Decide(t.Context(), d, task.ID, waiting.Approval.ID, true); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, c, d, task.ID, "completed")
}

func TestTaskBudgetFailsInsteadOfStopping(t *testing.T) {
	c, d, task, _ := scripted(t, func(c *Controller, _ string) { c.budget = 100 * time.Millisecond }, func(int) string {
		time.Sleep(300 * time.Millisecond)
		return answerFrame
	})
	if failed := waitStatus(t, c, d, task.ID, "failed"); failed.Error != context.DeadlineExceeded.Error() {
		t.Fatal(failed.Error)
	}
}

func TestRecoveryOnlyCoversHarmlessFailures(t *testing.T) {
	call := func(name, args string) providers.ToolCall {
		return providers.ToolCall{Name: name, Arguments: json.RawMessage(args)}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		ctx  context.Context
		call providers.ToolCall
		err  error
		want bool
	}{
		{t.Context(), call(tools.Web, `{}`), tools.ErrFailed, true},
		{t.Context(), call(tools.Web, `{}`), context.DeadlineExceeded, true},
		{t.Context(), call(tools.Search, `{}`), tools.ErrInvalid, true},
		{canceled, call(tools.Web, `{}`), tools.ErrFailed, false},
		{t.Context(), call(tools.Web, `{}`), tools.ErrDenied, false},
		{t.Context(), call(tools.Web, `{}`), tools.ErrExpired, false},
		{t.Context(), call(tools.Read, `{"path":"../x"}`), tools.ErrInvalid, false},
		{t.Context(), call(tools.Read, `{"path":"/x"}`), tools.ErrInvalid, false},
		{t.Context(), call(tools.Write, `{}`), tools.ErrFailed, false},
		{t.Context(), call(tools.CommandKind, `{}`), tools.ErrFailed, false},
		{t.Context(), call(tools.MCP, `{}`), tools.ErrFailed, false},
		{t.Context(), call(tools.Read, `{"path":"x"}`), errors.New("secret"), false},
	} {
		if got := recovery(tc.ctx, tc.call, tc.err, false); (got != "") != tc.want {
			t.Errorf("%s %v: %q", tc.call.Name, tc.err, got)
		}
	}
}

func TestFollowUpCarriesToolSummary(t *testing.T) {
	c, d, first, bodies := scripted(t, nil, func(n int) string {
		if n == 1 {
			return toolFrame(`read {"root":"notes","path":"ok.md"}`)
		}
		return answerFrame
	})
	waitStatus(t, c, d, first.ID, "completed")
	second, err := c.Start(t.Context(), d, Spec{
		ParentID: first.ID, Prompt: "继续", LocalOnly: true, AutoRun: true,
		Permissions: []string{"read", "write"}, Roots: []string{"notes"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, c, d, second.ID, "completed")
	if len(*bodies) < 3 || !strings.Contains((*bodies)[2], "已执行工具：读取文件内容") {
		t.Fatalf("follow-up request missing tool summary: %v", *bodies)
	}
}

func TestThinkingAndFastMode(t *testing.T) {
	c, d, task, bodies := scripted(t, nil, func(int) string {
		return `{"done":true,"message":{"thinking":"先想一下","content":"快速回答"}}`
	})
	done := waitStatus(t, c, d, task.ID, "completed")
	if done.Thinking != "先想一下" || done.Answer != "快速回答" {
		t.Fatalf("thinking=%q answer=%q", done.Thinking, done.Answer)
	}
	fastTask, err := c.Start(t.Context(), d, Spec{
		Prompt: "快答", LocalOnly: true, AutoRun: true, Fast: true,
		Permissions: []string{"read"}, Roots: []string{"notes"},
	})
	if err != nil {
		t.Fatal(err)
	}
	fastDone := waitStatus(t, c, d, fastTask.ID, "completed")
	for _, step := range fastDone.Plan {
		if step.ID == "retrieval" {
			t.Fatalf("fast mode should skip retrieval step: %+v", fastDone.Plan)
		}
	}
	if len(*bodies) < 2 || !strings.Contains((*bodies)[1], "Fast mode is enabled") {
		t.Fatalf("fast mode notice missing: %v", *bodies)
	}
}

const thinkingOnlyFrame = `{"done":true,"message":{"thinking":"先想一下"}}`

func TestThinkingOnlyTurnIsRetriedOnce(t *testing.T) {
	c, d, task, bodies := scripted(t, nil, func(n int) string {
		if n == 1 {
			return thinkingOnlyFrame
		}
		return answerFrame
	})
	done := waitStatus(t, c, d, task.ID, "completed")
	if done.Answer != "finished" || len(*bodies) != 2 {
		t.Fatalf("answer %q after %d requests", done.Answer, len(*bodies))
	}
	if !strings.Contains((*bodies)[1], "Write the final answer now as plain text") {
		t.Fatalf("retry is missing the nudge: %s", (*bodies)[1])
	}
}

func TestPersistentThinkingOnlyTurnFails(t *testing.T) {
	c, d, task, bodies := scripted(t, nil, func(int) string { return thinkingOnlyFrame })
	failed := waitStatus(t, c, d, task.ID, "failed")
	if failed.Error != errEmptyAnswer.Error() || failed.Answer != "" || len(*bodies) != 2 {
		t.Fatalf("error=%q answer=%q requests=%d", failed.Error, failed.Answer, len(*bodies))
	}
}
