package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCommandPolicyAndArgumentBinding(t *testing.T) {
	for _, cmd := range []Command{
		{Path: "echo"}, {Path: "/bin/sh"}, {Path: "/bin/cat"},
		{Path: "/usr/bin/env"}, {Path: "/bin/date", Args: []string{"{text}"}},
	} {
		if _, err := New(Config{Commands: map[string]Command{"x": cmd}}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted command %+v", cmd)
		}
	}
	cmd := Command{Path: "/bin/echo", Args: []string{"fixed", "{text}"}}
	cfg := Config{Allow: all(), Commands: map[string]Command{"show": cmd}}
	e := engine(t, cfg)
	cmd.Args[0] = "changed"
	delete(cfg.Commands, "show")
	input := "hello; $HOME"
	call := Call{Kind: CommandKind, Name: "show", Args: []string{"fixed", input}}
	result, err := e.Execute(t.Context(), scope(), call, func(a Approval) {
		if a.Detail != `["/bin/echo","fixed","hello; $HOME"]` {
			t.Fatal(a.Detail)
		}
		call.Args[1] = "mutated"
		a.Call.Args[1] = "mutated again"
		approve(t, e)(a)
	})
	if err != nil || result.Text != "fixed "+input+"\n" || !result.Untrusted {
		t.Fatalf("got %+v %v", result, err)
	}
	for _, args := range [][]string{{}, {"changed", "sample"}, {"fixed", "-n"}, {"fixed", "x", "y"}} {
		call.Args = args
		if _, err := e.Execute(t.Context(), scope(), call, nil); !errors.Is(err, ErrDenied) {
			t.Fatalf("unexpected args accepted: %q", args)
		}
	}
}

func TestProcessLimitsAndEnvironment(t *testing.T) {
	t.Setenv("XUAN_TEST_SECRET", "do not inherit")
	r, err := runProcess(t.Context(), "/usr/bin/env", nil, 4096, nil)
	if err != nil || !strings.Contains(r.Text, "LANG=C") || strings.Contains(r.Text, "XUAN_TEST_SECRET") {
		t.Fatalf("environment was not isolated: %v", err)
	}
	r, err = runProcess(t.Context(), "/bin/echo", []string{"too big"}, 3, nil)
	if !errors.Is(err, ErrLimit) || !r.Unknown || r.Text != "" {
		t.Fatalf("output cap: %+v %v", r, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	r, err = runProcess(ctx, "/bin/sleep", []string{"10"}, 100, nil)
	if !errors.Is(err, context.DeadlineExceeded) || !r.Unknown || time.Since(start) > 3*time.Second {
		t.Fatalf("command cancellation: %+v %v", r, err)
	}
}
