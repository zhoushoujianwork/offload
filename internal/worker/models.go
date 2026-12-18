package worker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/proc"
)

// ModelChoice is one model a backend or gateway offers. ReleasedAt and
// IsDefault are optional catalog metadata and are left out of the JSON when
// unknown, so catalogs written before they existed stay valid both ways.
type ModelChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// ReleasedAt is Unix seconds. Only an Anthropic-compatible /v1/models
	// created_at supplies it; no other backend infers a release date.
	ReleasedAt int64 `json:"released_at,omitempty"`
	// IsDefault is set only when the backend's own catalog names the model as
	// its default: Codex isDefault, the Antigravity current model option, or
	// the "default" value of the Claude Code model list. Gateways never set it.
	IsDefault bool `json:"is_default,omitempty"`
}

// DiscoverModels asks the profile's harness or gateway for model choices without submitting a prompt.
func DiscoverModels(ctx context.Context, p config.Profile, dir string) (models []ModelChoice, current, source string, err error) {
	if p.BackendName() == "claude" && !p.UsesNativeAuth() {
		models, err = gatewayModels(ctx, p)
		return models, "", "claude-models-api", err
	}
	if id := p.AccountID(); id != "" {
		unlock, err := config.LockAccount(p.BackendName(), id, false)
		if err != nil {
			return nil, "", "", err
		}
		defer unlock()
	}
	if !p.AccountAvailable() {
		return nil, "", "", errors.New("managed account unavailable")
	}
	var cmd *exec.Cmd
	switch p.BackendName() {
	case "agy":
		source = "antigravity-acp"
		cmd = exec.CommandContext(ctx, "agy", "acp")
	case "codex":
		source = "codex-app-server"
		bin, err := codexBin()
		if err != nil {
			return nil, "", source, errors.New("Codex CLI is unavailable")
		}
		var home string
		if p.CodexAccount != "" {
			home, err = config.ManagedAccountHome(p.CodexAccount)
			if err != nil {
				return nil, "", source, err
			}
		}
		cmd = exec.CommandContext(ctx, bin, "-c", "plugins={}", "-c", "mcp_servers={}", "app-server")
		cmd.Env = codexChildEnv(os.Environ(), home)
	default:
		source = "claude-code"
		bin, err := claudeBin()
		if err != nil {
			return nil, "", source, errors.New("Claude Code CLI is unavailable")
		}
		cmd = exec.CommandContext(ctx, bin, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--disable-slash-commands", "--setting-sources", "")
		cmd.Env = childEnv(os.Environ(), Opts{Profile: p}, "")
	}
	if p.Account != "" {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env, err = config.AccountEnv(cmd.Env, p.BackendName(), p.Account)
		if err != nil {
			return nil, "", source, err
		}
	}
	cmd.Dir = dir
	if err := ctx.Err(); err != nil {
		return nil, "", source, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", source, err
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", source, err
	}
	defer stdout.Close()
	proc.Prepare(cmd)
	cmd.Cancel = func() error {
		proc.Group{PID: cmd.Process.Pid, PGID: cmd.Process.Pid}.Kill()
		return cmd.Process.Kill()
	}
	if err := cmd.Start(); err != nil {
		return nil, "", source, errors.New("model discovery could not start the backend CLI")
	}
	defer func() {
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}()
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 4096), maxLineKept)
	switch p.BackendName() {
	case "agy":
		protocol := newAgyACP(ctx, stdin)
		go scanModelFrames(scan, protocol.feed, func(error) { close(protocol.processDone) })
		models, current, err = agyModels(protocol, dir)
	case "codex":
		protocol := newAppServerParser(stdin, Opts{})
		go scanModelFrames(scan, protocol.feed, protocol.fail)
		models, current, err = codexModels(protocol)
	default:
		models, err = claudeModels(stdin, scan)
	}
	if ctx.Err() != nil {
		return nil, "", source, ctx.Err()
	}
	// Raw protocol errors can contain provider configuration or credentials.
	if err != nil {
		return nil, "", source, errors.New("backend CLI did not return a model catalog")
	}
	return models, current, source, nil
}

func scanModelFrames(scan *bufio.Scanner, feed func([]byte), stop func(error)) {
	for scan.Scan() {
		feed(scan.Bytes())
	}
	stop(errors.Join(io.EOF, scan.Err()))
}

func agyModels(p *agyACP, dir string) ([]ModelChoice, string, error) {
	if _, err := p.initialize(); err != nil {
		return nil, "", err
	}
	var session agySessionResult
	if err := p.request("session/new", map[string]any{"cwd": dir, "mcpServers": []any{}}, &session); err != nil {
		return nil, "", err
	}
	for _, option := range session.ConfigOptions {
		if !option.isModel() {
			continue
		}
		var models []ModelChoice
		add := func(value, name string) {
			models = append(models, ModelChoice{ID: value, Name: name, IsDefault: value != "" && value == option.CurrentValue})
		}
		for _, choice := range option.Options {
			if choice.Value != "" {
				add(choice.Value, choice.Name)
			}
			for _, item := range choice.Options {
				add(item.Value, item.Name)
			}
		}
		return models, option.CurrentValue, nil
	}
	return nil, "", errors.New("ACP did not advertise model selection options")
}

func codexModels(p *appServerParser) ([]ModelChoice, string, error) {
	if err := p.handshake(); err != nil {
		return nil, "", err
	}
	var models []ModelChoice
	var current, cursor string
	for range 100 {
		params := map[string]any{"includeHidden": false}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := p.request("model/list", params)
		if err != nil {
			return nil, "", err
		}
		var page struct {
			Data []struct {
				Model, DisplayName string
				IsDefault          bool
			}
			NextCursor string
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, "", err
		}
		for _, item := range page.Data {
			models = append(models, ModelChoice{ID: item.Model, Name: item.DisplayName, IsDefault: item.IsDefault && item.Model != ""})
			if item.IsDefault {
				current = item.Model
			}
		}
		if page.NextCursor == "" {
			return models, current, nil
		}
		cursor = page.NextCursor
	}
	return nil, "", errors.New("Codex model catalog exceeded pagination limit")
}

func claudeModels(stdin io.Writer, scan *bufio.Scanner) ([]ModelChoice, error) {
	if _, err := io.WriteString(stdin, `{"type":"control_request","request_id":"offload-models","request":{"subtype":"initialize"}}`+"\n"); err != nil {
		return nil, err
	}
	for scan.Scan() {
		var frame struct {
			Type     string
			Response struct {
				Subtype   string
				RequestID string `json:"request_id"`
				Response  struct {
					Models []struct{ Value, DisplayName string }
				}
			}
		}
		if err := json.Unmarshal(scan.Bytes(), &frame); err != nil {
			return nil, err
		}
		if frame.Type != "control_response" || frame.Response.RequestID != "offload-models" {
			continue
		}
		if frame.Response.Subtype != "success" {
			break
		}
		var models []ModelChoice
		for _, item := range frame.Response.Response.Models {
			// Claude Code names its own default with the literal value "default".
			models = append(models, ModelChoice{ID: item.Value, Name: item.DisplayName, IsDefault: item.Value == "default"})
		}
		return models, nil
	}
	return nil, errors.New("Claude Code did not return models")
}

func gatewayModels(ctx context.Context, p config.Profile) ([]ModelChoice, error) {
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("profile gateway URL is invalid")
	}
	path := strings.TrimRight(u.Path, "/")
	u.Path = strings.TrimSuffix(path, "/v1") + "/v1/models"
	u.RawPath = ""
	token, err := p.ResolveTokenContext(ctx)
	if err != nil {
		return nil, errors.New("profile gateway credentials are unavailable")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var models []ModelChoice
	for range 100 {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, errors.New("could not construct model catalog request")
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("anthropic-version", "2023-06-01")
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.New("profile gateway model catalog request failed")
		}
		var page struct {
			Data []struct {
				ID          string
				DisplayName string `json:"display_name"`
				// Any JSON type is accepted so one odd value cannot hide the catalog.
				CreatedAt json.RawMessage `json:"created_at"`
			}
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxLineKept)).Decode(&page)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("profile gateway model catalog returned HTTP %d", resp.StatusCode)
		}
		if decodeErr != nil || page.Data == nil {
			return nil, errors.New("profile gateway returned an invalid model catalog")
		}
		for _, item := range page.Data {
			models = append(models, ModelChoice{ID: item.ID, Name: item.DisplayName, ReleasedAt: gatewayReleasedAt(item.CreatedAt)})
		}
		if !page.HasMore {
			return models, nil
		}
		query := u.Query()
		if page.LastID == "" || page.LastID == query.Get("after_id") {
			return nil, errors.New("profile gateway returned an invalid model catalog cursor")
		}
		query.Set("after_id", page.LastID)
		u.RawQuery = query.Encode()
	}
	return nil, errors.New("profile gateway model catalog exceeded pagination limit")
}

// gatewayReleasedAt converts an RFC 3339 created_at string to Unix seconds.
// Missing, non-string, malformed and epoch (or earlier) values mean unknown.
func gatewayReleasedAt(raw json.RawMessage) int64 {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return 0
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil || at.Unix() <= 0 {
		return 0
	}
	return at.Unix()
}
