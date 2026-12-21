//go:build darwin || linux

package managedmodel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const endpoint = "https://api.anthropic.com/v1/messages"

type configuration struct {
	Socket    string             `json:"socket"`
	CallerUID uint32             `json:"caller_uid"`
	Accounts  map[string]account `json:"accounts"`
}

type account struct {
	KeyFile           string   `json:"key_file"`
	Models            []string `json:"models"`
	MaxOutputTokens   int      `json:"max_output_tokens"`
	RequestsPerMinute int      `json:"requests_per_minute"`
}

type accountState struct {
	policy account
	key    string
	mu     sync.Mutex
	times  []time.Time
}

var reference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var keyValue = regexp.MustCompile(`^[A-Za-z0-9_-]{12,512}$`)

type modelRequest struct {
	Model     string            `json:"model"`
	MaxTokens int               `json:"max_tokens"`
	Messages  []json.RawMessage `json:"messages"`
	System    json.RawMessage   `json:"system,omitempty"`
	Tools     []customTool      `json:"tools,omitempty"`
}

type customTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type server struct {
	callerUID uint32
	accounts  map[string]*accountState
	client    *http.Client
}

// Serve runs the model transport under a dedicated, non-root OS identity.
func Serve(ctx context.Context, configPath string) error {
	uid := uint32(os.Geteuid())
	in, err := protectedFile(configPath, 0, false)
	if err != nil {
		return fmt.Errorf("model service configuration: %w", err)
	}
	var cfg configuration
	err = decodeBounded(in, 64<<10, &cfg)
	_ = in.Close()
	if err != nil {
		return errors.New("invalid model service configuration")
	}
	if uid == 0 || cfg.CallerUID == 0 || cfg.CallerUID == uid {
		return errors.New("model service and caller require separate non-root OS users")
	}
	if len(cfg.Accounts) == 0 || len(cfg.Accounts) > 64 {
		return errors.New("configure between 1 and 64 model accounts")
	}
	if err := protectedDirectory(filepath.Dir(cfg.Socket), uid); err != nil || !filepath.IsAbs(cfg.Socket) {
		return errors.New("model service socket requires a protected service-owned directory")
	}
	accounts := make(map[string]*accountState, len(cfg.Accounts))
	for id, policy := range cfg.Accounts {
		if !validPolicy(id, policy) {
			return errors.New("invalid managed model account policy")
		}
		file, err := protectedFile(policy.KeyFile, uid, true)
		if err != nil {
			return fmt.Errorf("managed model key: %w", err)
		}
		key, err := io.ReadAll(io.LimitReader(file, 1025))
		_ = file.Close()
		value := strings.TrimSpace(string(key))
		if err != nil || len(key) > 1024 || !keyValue.MatchString(value) {
			return errors.New("invalid managed model key file")
		}
		accounts[id] = &accountState{policy: policy, key: value}
	}
	transport := &http.Transport{
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 75 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   callTimeout - 5*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.Socket, Net: "unix"})
	if err != nil {
		return errors.New("could not listen on the configured model service socket")
	}
	defer listener.Close()
	if err := os.Chmod(cfg.Socket, 0666); err != nil {
		return errors.New("could not set model service socket permissions")
	}
	s := server{callerUID: cfg.CallerUID, accounts: accounts, client: client}
	return s.serve(ctx, listener)
}

func validPolicy(id string, policy account) bool {
	if !reference.MatchString(id) || len(policy.Models) == 0 || len(policy.Models) > 64 ||
		policy.MaxOutputTokens < 1 || policy.MaxOutputTokens > 65536 ||
		policy.RequestsPerMinute < 1 || policy.RequestsPerMinute > 600 {
		return false
	}
	for _, model := range policy.Models {
		if !reference.MatchString(model) || !strings.HasPrefix(model, "claude-") {
			return false
		}
	}
	return true
}

func (s server) serve(ctx context.Context, listener *net.UnixListener) error {
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	active := make(chan struct{}, 8)
	var workers sync.WaitGroup
	defer workers.Wait()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		uid, err := peerUID(conn)
		if err != nil || uid != s.callerUID {
			_ = conn.Close()
			continue
		}
		select {
		case active <- struct{}{}:
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() { <-active }()
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(callTimeout))
				_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				var req Request
				if decodeBounded(conn, maxRequest, &req) != nil {
					_ = json.NewEncoder(conn).Encode(response{Error: "invalid model request"})
					return
				}
				_ = json.NewEncoder(conn).Encode(s.invoke(ctx, req))
			}()
		default:
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			_ = json.NewEncoder(conn).Encode(response{Error: "model service is at capacity"})
			_ = conn.Close()
		}
	}
}

func (s server) invoke(ctx context.Context, req Request) response {
	acct := s.accounts[req.Account]
	var message modelRequest
	if acct == nil || decodeBounded(bytes.NewReader(req.Message), maxRequest, &message) != nil {
		return response{Error: "model account or request is not allowed"}
	}
	if !acct.permits(message) {
		return response{Error: "model account or request is not allowed"}
	}
	body, err := json.Marshal(message)
	if err != nil {
		return response{Error: "invalid model request"}
	}
	if !acct.take(time.Now()) {
		return response{Error: "model account is at its rate limit"}
	}
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return response{Error: "could not build provider request"}
	}
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Header.Set("Anthropic-Version", "2026-10-21")
	upstream.Header.Set("X-Api-Key", acct.key)
	result, err := s.client.Do(upstream)
	if err != nil {
		return response{Error: "official model endpoint unavailable"}
	}
	defer result.Body.Close()
	if result.StatusCode != http.StatusOK {
		return response{Error: fmt.Sprintf("official model endpoint returned HTTP %d", result.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(result.Body, maxResponse/2))
	if err != nil || len(data) >= maxResponse/2 || !json.Valid(data) {
		return response{Error: "invalid provider response"}
	}
	for _, account := range s.accounts {
		if bytes.Contains(data, []byte(account.key)) {
			return response{Error: "provider response failed credential safety check"}
		}
	}
	return response{Message: data}
}

func (a *accountState) permits(message modelRequest) bool {
	if message.MaxTokens < 1 || message.MaxTokens > a.policy.MaxOutputTokens || len(message.Messages) == 0 {
		return false
	}
	for _, model := range a.policy.Models {
		if model == message.Model {
			return true
		}
	}
	return false
}

func (a *accountState) take(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	i := 0
	for i < len(a.times) && !a.times[i].After(cutoff) {
		i++
	}
	a.times = append(a.times[:0], a.times[i:]...)
	if len(a.times) >= a.policy.RequestsPerMinute {
		return false
	}
	a.times = append(a.times, now)
	return true
}

func protectedDirectory(dir string, owner uint32) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errors.New("invalid protected directory path")
	}
	for path := dir; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
			return errors.New("directory path is not protected")
		}
		uid := info.Sys().(*syscall.Stat_t).Uid
		if path == dir && uid != owner || path != dir && uid != 0 && uid != owner {
			return errors.New("directory owner is not authorized")
		}
		if path == "/" {
			return nil
		}
	}
}

func protectedFile(path string, uid uint32, secret bool) (*os.File, error) {
	dir := filepath.Dir(path)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("invalid protected file path")
	}
	if err := protectedDirectory(dir, uid); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != uid ||
		info.Mode().Perm()&0022 != 0 || secret && info.Mode().Perm() != 0400 {
		return nil, errors.New("file ownership or permissions are invalid")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("protected file is unavailable")
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		_ = f.Close()
		return nil, errors.New("protected file changed during open")
	}
	return f, nil
}
