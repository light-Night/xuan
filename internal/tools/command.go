package tools

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Configuration can only narrow this list. An absolute path alone is not
// confinement: do not permit shells, interpreters, arbitrary file readers,
// network clients, or programs with user-controlled plugin/config paths.
func safeCommand(cmd Command) bool {
	if len(cmd.Args) > 32 {
		return false
	}
	for _, arg := range cmd.Args {
		if len(arg) > 4096 || !validText(arg) {
			return false
		}
	}
	switch cmd.Path {
	case "/bin/echo", "/usr/bin/echo":
		return true
	case "/bin/date", "/usr/bin/date":
		return len(cmd.Args) == 0 || len(cmd.Args) == 1 && cmd.Args[0] == "-u"
	case "/usr/bin/sw_vers", "/usr/bin/uptime", "/usr/bin/whoami":
		return len(cmd.Args) == 0
	case "/usr/bin/uname", "/bin/uname":
		return len(cmd.Args) == 0 || len(cmd.Args) == 1 && cmd.Args[0] == "-a"
	}
	return false
}

func (cmd Command) matches(args []string) bool {
	if len(cmd.Args) != len(args) {
		return false
	}
	for i, template := range cmd.Args {
		if template == "{text}" {
			if !validText(args[i]) || len(args[i]) > 4096 || strings.HasPrefix(args[i], "-") {
				return false
			}
		} else if args[i] != template {
			return false
		}
	}
	return true
}

type cappedOutput struct {
	buf      bytes.Buffer
	limit    int64
	exceeded bool
	cancel   context.CancelFunc
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	if int64(w.buf.Len()+len(p)) > w.limit {
		w.exceeded = true
		w.cancel()
		return 0, ErrLimit
	}
	return w.buf.Write(p)
}

func (e *Engine) runCommand(ctx context.Context, c Call) (Result, error) {
	cmd := e.cfg.Commands[c.Name]
	return runProcess(ctx, cmd.Path, c.Args, e.cfg.MaxBytes)
}

func runProcess(ctx context.Context, path string, args []string, limit int64) (Result, error) {
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(run, path, args...)
	cmd.Env = []string{"LANG=C", "TZ=UTC"}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	output := &cappedOutput{limit: limit, cancel: cancel}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, ErrFailed
	}
	err := cmd.Wait()
	if output.exceeded {
		return Result{Unknown: true}, ErrLimit
	}
	if ctx.Err() != nil {
		return Result{Unknown: true}, ctx.Err()
	}
	if err != nil || !validText(output.buf.String()) {
		return Result{Unknown: true}, ErrFailed
	}
	return Result{Text: output.buf.String(), Untrusted: true}, nil
}
