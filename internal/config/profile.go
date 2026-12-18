package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var aliasPattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// ValidateAliases checks the shared namespace of profile names and aliases.
func (c *Config) ValidateAliases() error {
	owners := make(map[string]string)
	names := make([]string, 0, len(c.Profiles))
	for name := range c.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, alias := range c.Profiles[name].Aliases {
			if !aliasPattern.MatchString(alias) {
				return fmt.Errorf("profile %q: invalid alias %q (must match [a-z0-9-]{1,32})", name, alias)
			}
			if _, exists := c.Profiles[alias]; exists {
				return fmt.Errorf("profile %q: alias %q conflicts with a profile name", name, alias)
			}
			if owner, exists := owners[alias]; exists {
				return fmt.Errorf("duplicate alias %q in profiles %q and %q", alias, owner, name)
			}
			owners[alias] = name
		}
	}
	return nil
}

// ProfileChoices lists profile names and their aliases in a stable order.
func (c *Config) ProfileChoices() string {
	choices := make([]string, 0, len(c.Profiles))
	for name, p := range c.Profiles {
		if p.IsAccountOnly() {
			continue
		}
		if len(p.Aliases) > 0 {
			name += " (aliases: " + strings.Join(p.Aliases, ", ") + ")"
		}
		choices = append(choices, name)
	}
	sort.Strings(choices)
	return strings.Join(choices, "; ")
}

// ValidateCodexSettings checks optional overrides without requiring native defaults.
func (p Profile) ValidateCodexSettings() error {
	if p.BackendName() != "codex" {
		return nil
	}
	if p.CodexAccount != "" && !accountName.MatchString(p.CodexAccount) {
		return fmt.Errorf("invalid managed account name")
	}
	switch p.ReasoningEffort {
	case "", "low", "medium", "high", "xhigh", "max", "ultra":
	default:
		return fmt.Errorf("invalid Codex reasoning effort")
	}
	switch p.ServiceTier {
	case "", "default", "priority":
	default:
		return fmt.Errorf("invalid Codex service tier")
	}
	return nil
}

// NormalizeUseFor validates and trims the optional task hint.
func NormalizeUseFor(s string) (string, error) {
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return "", fmt.Errorf("use_for must be a single line without control characters")
		}
	}
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > 300 {
		return "", fmt.Errorf("use_for must be at most 300 characters")
	}
	return s, nil
}

// ValidateClaudeSettings checks the effort levels supported by Claude CLI.
func (p Profile) ValidateClaudeSettings() error {
	if p.BackendName() != "claude" {
		return nil
	}
	switch p.ReasoningEffort {
	case "", "low", "medium", "high", "xhigh", "max":
		return nil
	default:
		return fmt.Errorf("invalid Claude reasoning effort")
	}
}

func (p Profile) ValidateAgySettings() error {
	if p.BackendName() != "agy" {
		return nil
	}
	if p.BaseURL != "" || p.Token != "" || p.TokenCmd != "" || p.Endpoint != "" || p.AuthMode != "" {
		return fmt.Errorf("agy uses native credentials and cannot use Offload gateway settings")
	}
	if p.CodexAccount != "" || p.ServiceTier != "" {
		return fmt.Errorf("agy cannot use Codex account or service tier settings")
	}
	switch p.ReasoningEffort {
	case "", "low", "medium", "high", "xhigh", "max":
		return nil
	default:
		return fmt.Errorf("invalid agy reasoning effort")
	}
}

// SaveProfile saves a complete bundle, preserving unknown JSON and unrelated profiles.
// Adding selects the new profile; editing preserves the saved default. A gateway account record
// (GatewayAccount) selects no model, is never selected, and leaves the saved default alone.
func SaveProfile(path, name string, p Profile, add bool) error {
	if add {
		name = strings.TrimSpace(name)
	}
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("profile name must not be empty")
	}
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	profiles := map[string]json.RawMessage{}
	if raw, ok := fields["profiles"]; ok {
		if err := json.Unmarshal(raw, &profiles); err != nil {
			return err
		}
		if profiles == nil {
			return fmt.Errorf("profiles must be a JSON object")
		}
	}
	var defaultName string
	_ = json.Unmarshal(fields["default"], &defaultName)
	if add && p.AccountDisabled() {
		return fmt.Errorf("managed account is disabled")
	}
	// An account-only record is never selected as a default, so adding or pausing it needs no other
	// default.
	if p.Disabled && !p.GatewayAccount && (add || name == defaultName) {
		return fmt.Errorf("set another default first")
	}
	if p.Disabled && !add && !p.GatewayAccount {
		if used, err := callerDefaultsUse(fields, name); err != nil {
			return err
		} else if used {
			return ErrCallerDefaultInUse
		}
	}
	raw, exists := profiles[name]
	if add && exists {
		return fmt.Errorf("profile already exists")
	}
	if !add && !exists {
		return fmt.Errorf("unknown profile")
	}
	if p.GatewayAccount && !add {
		// The marker is written only into new records, never retrofitted into a profile that runs.
		var current Profile
		if err := json.Unmarshal(raw, &current); err != nil || !current.GatewayAccount {
			return fmt.Errorf("gateway_account can only be set when adding a profile")
		}
	}
	if !p.ValidBackend() {
		return fmt.Errorf("unknown backend")
	}
	if err := p.ValidateAgySettings(); err != nil {
		return err
	}
	if err := p.ValidateCodexSettings(); err != nil {
		return err
	}
	if err := p.ValidateClaudeSettings(); err != nil {
		return err
	}
	p.UseFor, err = NormalizeUseFor(p.UseFor)
	if err != nil {
		return err
	}
	if p.Account != "" {
		if _, err := AccountHome(p.BackendName(), p.Account, false); err != nil {
			return err
		}
	}
	if p.CodexAccount != "" {
		if _, err := ManagedAccountHome(p.CodexAccount); err != nil {
			return err
		}
	}
	if !ValidEndpoint(p.Endpoint) {
		return fmt.Errorf("unknown endpoint %q (want cc or llm)", p.Endpoint)
	}
	if p.Endpoint != "" && p.BackendName() != "claude" {
		return fmt.Errorf("endpoint applies only to claude profiles")
	}
	if err := p.ValidateAuthMode(); err != nil {
		return err
	}
	if err := p.ValidateGatewayAccount(); err != nil {
		return err
	}
	if p.BackendName() == "claude" && !p.UsesNativeAuth() && !p.GatewayAccount {
		u, err := url.Parse(p.BaseURL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("base URL must be http(s) with a host")
		}
		if strings.TrimSpace(p.Model) == "" {
			return fmt.Errorf("model is required")
		}
		if p.TokenCmd == "" && p.Token == "" {
			return fmt.Errorf("authentication is required")
		}
	}
	profile := map[string]json.RawMessage{}
	if exists {
		if err := json.Unmarshal(raw, &profile); err != nil {
			return err
		}
		if profile == nil {
			return fmt.Errorf("profile must be a JSON object")
		}
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return err
	}
	var known map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &known); err != nil {
		return err
	}
	for _, key := range []string{"disabled", "use_for", "account", "codex_account", "aliases", "backend", "base_url", "model", "token", "token_cmd", "reasoning_effort", "service_tier", "idle_timeout", "endpoint", "auth_mode", "gateway_account"} {
		delete(profile, key)
	}
	for key, value := range known {
		profile[key] = value
	}
	profiles[name], err = json.Marshal(profile)
	if err != nil {
		return err
	}
	fields["profiles"], err = json.Marshal(profiles)
	if err != nil {
		return err
	}
	var candidate Config
	if err := json.Unmarshal(fields["profiles"], &candidate.Profiles); err != nil {
		return err
	}
	if err := candidate.ValidateAliases(); err != nil {
		return err
	}
	if add && !p.GatewayAccount {
		fields["default"], _ = json.Marshal(name)
	}
	return writeSettings(path, fields)
}
