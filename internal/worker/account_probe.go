package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/proc"
)

var ErrSignIn = errors.New("account needs authorization")
var errAccountProbe = errors.New("account probe unavailable")

type CodexWindow struct {
	Used    *float64 `json:"usedPercent"`
	Minutes int      `json:"windowDurationMins"`
	Reset   int64    `json:"resetsAt"`
}

// ReadCodexLimits delegates refresh to Codex itself. No identity or raw RPC
// response crosses this boundary. The caller holds the exclusive account lock.
func ReadCodexLimits(ctx context.Context, name string) ([]CodexWindow, error) {
	home, err := config.ManagedAccountHome(name)
	if err != nil {
		return nil, ErrSignIn
	}
	bin, err := codexBin()
	if err != nil {
		return nil, errAccountProbe
	}
	cmd := exec.CommandContext(ctx, bin, "-c", "plugins={}", "-c", "mcp_servers={}", "-c", `cli_auth_credentials_store="file"`, "app-server")
	cmd.Env = codexChildEnv(os.Environ(), home)
	cmd.Dir = home
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, errAccountProbe
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errAccountProbe
	}
	defer stdout.Close()
	proc.Prepare(cmd)
	cmd.Cancel = func() error {
		proc.Group{PID: cmd.Process.Pid, PGID: cmd.Process.Pid}.Kill()
		return cmd.Process.Kill()
	}
	if cmd.Start() != nil {
		return nil, errAccountProbe
	}
	defer func() { _ = cmd.Cancel(); _ = cmd.Wait() }()
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 4096), maxLineKept)
	p := newAppServerParser(stdin, Opts{})
	go scanModelFrames(scan, p.feed, p.fail)
	if p.handshake() != nil {
		return nil, errAccountProbe
	}
	windows, err := readLimits(p, false)
	if errors.Is(err, ErrSignIn) {
		return readLimits(p, true)
	}
	return windows, err
}

func readLimits(p *appServerParser, refresh bool) ([]CodexWindow, error) {
	raw, err := p.request("account/read", map[string]bool{"refreshToken": refresh})
	if err != nil {
		if _, category := config.ClassifyFailure("", err.Error()); category == "authentication failed" {
			return nil, ErrSignIn
		}
		return nil, errAccountProbe
	}
	var account struct{ Account json.RawMessage }
	if json.Unmarshal(raw, &account) != nil || len(account.Account) == 0 {
		return nil, errAccountProbe
	}
	if string(account.Account) == "null" {
		return nil, ErrSignIn
	}
	raw, err = p.request("account/rateLimits/read", map[string]any{})
	if err != nil {
		if _, category := config.ClassifyFailure("", err.Error()); category == "authentication failed" {
			return nil, ErrSignIn
		}
		return nil, errAccountProbe
	}
	var result struct {
		RateLimits struct{ Primary, Secondary CodexWindow }
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil, errAccountProbe
	}
	return []CodexWindow{result.RateLimits.Primary, result.RateLimits.Secondary}, nil
}
