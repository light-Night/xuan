package providers

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

type keychain struct{}

// The macOS system utility reads the login Keychain without requiring cgo
// in xuand. Only the endpoint and service name are passed on the command
// line; the password is returned on a private stdout pipe, never logged.
func (keychain) Lookup(ctx context.Context, account string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", ErrKeychain
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password",
		"-s", KeychainService, "-a", account, "-w")
	cmd.Env = []string{}
	out, err := cmd.Output()
	if err != nil {
		return "", ErrKeychain
	}
	defer clear(out)
	return strings.TrimSuffix(string(out), "\n"), nil
}
