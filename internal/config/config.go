// Package config loads worker backend profiles.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhoushoujianwork/offload/internal/procutil"
)

// Profile selects a worker backend and its model/configuration.
type Profile struct {
	ModelPolicy     *ModelPolicy `json:"model_policy,omitempty"`
	Disabled        bool         `json:"disabled,omitempty"`
	UseFor          string       `json:"use_for,omitempty"`
	Account         string       `json:"account,omitempty"`
	CodexAccount    string       `json:"codex_account,omitempty"`
	Aliases         []string     `json:"aliases,omitempty"`
	IdleTimeout     string       `json:"idle_timeout,omitempty"`
	Backend         string       `json:"backend,omitempty"` // claude (default), codex, or agy
	BaseURL         string       `json:"base_url"`
	Model           string       `json:"model"`
	ReasoningEffort string       `json:"reasoning_effort,omitempty"`
	ServiceTier     string       `json:"service_tier,omitempty"`
	// Endpoint is the gateway kind: "cc" (Claude Code proxy) or "llm" (generic LLM gateway); claude backend only, informational.
	Endpoint string `json:"endpoint,omitempty"`
	// AuthMode is empty for a gateway profile (base_url plus token or token_cmd) or "native" for a
	// Claude profile that uses the installed Claude Code's own official login. Claude backend only.
	AuthMode string `json:"auth_mode,omitempty"`
	// Unavailable is set when a run or test found an unrecoverable failure.
	Unavailable *Unavailable `json:"unavailable,omitempty"`
	// TokenCmd prints the token on stdout (e.g. `security find-generic-password -s offload-minimax -w`).
	// Preferred over Token so secrets stay out of the config file.
	TokenCmd string `json:"token_cmd,omitempty"`
	Token    string `json:"token,omitempty"`
	// GatewayAccount marks a Claude gateway record that registers only the account (base_url plus
	// credential) and selects no execution model. It is persisted only with an empty model, is never
	// a legacy default or `-p` target, and runs only through a runtime copy that carries a requested
	// model (see ResolveForRunModel).
	GatewayAccount bool `json:"gateway_account,omitempty"`
}

type Config struct {
	Default  string             `json:"default"`
	Profiles map[string]Profile `json:"profiles"`
	// DelegationMode controls how proactively a supervising agent is instructed to
	// delegate work via offload: "basic" or "proactive". Empty means unset.
	DelegationMode string `json:"delegation_mode,omitempty"`
	// Limits caps concurrent workers and sets build defaults for their child processes.
	Limits Limits `json:"limits,omitempty"`
	// CallerDefaults maps a --caller ID to the profile its new runs use when neither -p nor
	// OFFLOAD_PROFILE is set. Values are canonical profile names. It selects a profile; it is not
	// authentication or access control.
	CallerCodexFallback map[string]bool     `json:"caller_codex_fallback,omitempty"`
	CallerFallbacks     map[string][]string `json:"caller_fallbacks,omitempty"`
	CallerDefaults      map[string]string   `json:"caller_defaults,omitempty"`
	// DefaultModel and CallerModels select an opaque model id for new runs, independent of the
	// profile mappings above, which stay readable until a model is chosen. CallerModels keys are
	// canonical caller IDs. See ModelFor.
	DefaultModel string            `json:"default_model,omitempty"`
	CallerModels map[string]string `json:"caller_models,omitempty"`
}

// Gateway kinds accepted in Profile.Endpoint.
const (
	EndpointCC  = "cc"
	EndpointLLM = "llm"
)

// ValidEndpoint reports whether s is an accepted endpoint value (empty means unset).
func ValidEndpoint(s string) bool {
	return s == "" || s == EndpointCC || s == EndpointLLM
}

// Delegation modes understood by `offload mode` and `install-agent -mode`.
const (
	ModeBasic     = "basic"
	ModeProactive = "proactive"
)

// ValidMode reports whether m is a supported delegation mode.
func ValidMode(m string) bool {
	return m == ModeBasic || m == ModeProactive
}

// EffectiveMode returns the configured delegation mode, defaulting to ModeProactive
// when unset. c may be nil (no config loaded), which also defaults to ModeProactive
// for backward compatibility.
func (c *Config) EffectiveMode() string {
	if c == nil || c.DelegationMode == "" {
		return ModeProactive
	}
	return c.DelegationMode
}

// Dir is the directory holding offload's config.
func Dir() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "offload")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "offload")
}

// Path is the config file location.
func Path() string { return filepath.Join(Dir(), "config.json") }

// Load reads and parses the config file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no config at %s (see README: Configuration)", path)
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.ValidateAliases(); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.ValidateCallerDefaults(); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.ValidateModelDefaults(); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.ValidateGatewayAccounts(); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &c, nil
}

// Resolve picks a profile by name or alias ("" means OFFLOAD_PROFILE, then config default).
func (c *Config) resolveNamed(name string) (string, Profile, error) {
	if name == "" {
		name = os.Getenv("OFFLOAD_PROFILE")
	}
	if name == "" {
		name = c.Default
	}
	p, ok := c.Profiles[name]
	if !ok {
		match := ""
		for full, candidate := range c.Profiles {
			for _, alias := range candidate.Aliases {
				if alias == name {
					if match != "" {
						return name, Profile{}, fmt.Errorf("ambiguous profile %q; available: %s", name, c.ProfileChoices())
					}
					match, p = full, candidate
				}
			}
		}
		if match == "" {
			return name, p, fmt.Errorf("unknown profile %q; available: %s", name, c.ProfileChoices())
		}
		name = match
	}
	if !p.ValidBackend() {
		return name, p, fmt.Errorf("profile %q has unknown backend %q", name, p.Backend)
	}
	if err := p.ValidateAgySettings(); err != nil {
		return name, p, err
	}
	if err := p.ValidateAuthMode(); err != nil {
		return name, p, fmt.Errorf("profile %q: %w", name, err)
	}
	if p.GatewayAccount {
		// An account-only record resolves for administration. ResolveForRun refuses it for a run.
		if err := p.ValidateGatewayAccount(); err != nil {
			return name, p, fmt.Errorf("profile %q: %w", name, err)
		}
	} else if p.BackendName() == "claude" && !p.UsesNativeAuth() && (p.BaseURL == "" || p.Model == "") {
		return name, p, fmt.Errorf("profile %q needs base_url and model", name)
	}
	if err := p.ValidateCodexSettings(); err != nil {
		return name, p, err
	}
	if !ValidEndpoint(p.Endpoint) {
		return name, p, fmt.Errorf("profile %q has unknown endpoint %q (want cc or llm)", name, p.Endpoint)
	}
	if p.Endpoint != "" && p.BackendName() != "claude" {
		return name, p, fmt.Errorf("profile %q: endpoint applies only to claude profiles", name)
	}
	return name, p, nil
}

// SupportsToolRestrictions reports whether the backend can enforce explicit tool allow or deny
// lists. Claude forwards them to the CLI.
func (p Profile) SupportsToolRestrictions() bool {
	return p.BackendName() == "claude"
}

// AuthModeNative marks a Claude profile that uses the installed Claude Code's official login.
const AuthModeNative = "native"

// UsesNativeAuth reports whether the profile runs Claude with its own official login instead of a
// gateway. It is true only for a Claude profile with auth_mode "native".
func (p Profile) UsesNativeAuth() bool {
	return p.AuthMode == AuthModeNative && p.BackendName() == "claude"
}

// ValidateAuthMode checks the persisted auth_mode. Native profiles are Claude-only, need a model and
// carry no gateway settings, because the worker neither sets nor reads them.
func (p Profile) ValidateAuthMode() error {
	if p.Account != "" && (!accountName.MatchString(p.Account) || !(p.BackendName() == "agy" || p.BackendName() == "claude" && p.UsesNativeAuth())) {
		return errors.New("account requires native Claude or AGY authentication")
	}
	if p.CodexAccount != "" && p.BackendName() != "codex" {
		return errors.New("codex_account requires Codex")
	}
	switch p.AuthMode {
	case "":
		return nil
	case AuthModeNative:
	default:
		return fmt.Errorf("unknown profile auth_mode (want native or unset)")
	}
	if p.BackendName() != "claude" {
		return fmt.Errorf("auth_mode applies only to claude profiles")
	}
	if strings.TrimSpace(p.Model) == "" {
		return fmt.Errorf("model is required")
	}
	if p.BaseURL != "" || p.Token != "" || p.TokenCmd != "" || p.Endpoint != "" {
		return fmt.Errorf("native auth cannot be combined with base_url, token, token_cmd or endpoint")
	}
	return nil
}

func (p Profile) BackendName() string {
	if p.Backend == "" {
		return "claude"
	}
	return p.Backend
}

func (p Profile) ValidBackend() bool {
	switch p.BackendName() {
	case "claude", "codex", "agy":
		return true
	default:
		return false
	}
}

// SetDefault updates only the default field, preserving other configuration fields.
func SetDefault(path, name string) error {
	c, err := Load(path)
	if err != nil {
		return err
	}
	if name == "" {
		return errors.New("default profile name must not be empty")
	}
	resolved, profile, err := c.Resolve(name)
	if err != nil {
		return err
	}
	if profile.IsAccountOnly() {
		return errSelectModel(resolved) // a legacy default must name a profile that runs
	}
	if err := profile.CheckEnabled(resolved); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	fields["default"], _ = json.Marshal(resolved)
	return writeSettings(path, fields)
}

// ResolveToken returns the profile's token, running token_cmd when set.
func (p Profile) ResolveToken() (string, error) {
	return p.ResolveTokenContext(context.Background())
}

// ResolveTokenContext is ResolveToken, except that cancelling ctx stops token_cmd and its
// descendants and returns promptly. A cancelled ctx never starts token_cmd.
func (p Profile) ResolveTokenContext(ctx context.Context) (string, error) {
	if p.TokenCmd == "" {
		if p.Token == "" {
			return "", errors.New("profile has neither token_cmd nor token")
		}
		return p.Token, nil
	}
	cmd := procutil.CommandContext(ctx, "sh", "-c", p.TokenCmd)
	// Do not wait indefinitely for a descendant that holds the output pipe after cancellation.
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("token_cmd cancelled: %w", ctx.Err())
		}
		return "", fmt.Errorf("token_cmd failed: %w", err)
	}
	t := strings.TrimSpace(string(out))
	if t == "" {
		return "", errors.New("token_cmd printed nothing")
	}
	return t, nil
}
