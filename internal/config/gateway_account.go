package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// IsAccountOnly reports whether the record registers a gateway account without selecting a model.
// Such a record is never a legacy default, automatic fallback or `-p` target. The runtime copy made
// by WithModel clears the marker and is not account-only.
func (p Profile) IsAccountOnly() bool { return p.GatewayAccount }

func errSelectModel(name string) error {
	return fmt.Errorf("profile %q is a gateway account without a model; select a model to run it", name)
}

func errAccountStoresNoModel(name string) error {
	return fmt.Errorf("profile %q is a gateway account and stores no model; choose a model default instead", name)
}

// ValidateGatewayAccount checks the gateway_account marker. It is valid only on a Claude gateway
// record that selects no model and has an http(s) base URL without userinfo and a credential.
// A record without the marker is not checked.
func (p Profile) ValidateGatewayAccount() error {
	if !p.GatewayAccount {
		return nil
	}
	if p.BackendName() != "claude" || p.AuthMode != "" {
		return errors.New("gateway account applies only to Claude gateway profiles")
	}
	if p.Model != "" {
		return errors.New("gateway account must not select a model")
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("base URL must be http(s) with a host")
	}
	if u.User != nil {
		return errors.New("base URL must not contain credentials")
	}
	if p.TokenCmd == "" && p.Token == "" {
		return errors.New("authentication is required")
	}
	return nil
}

// ValidateGatewayAccounts checks every gateway_account marker in the config.
func (c *Config) ValidateGatewayAccounts() error {
	names := make([]string, 0, len(c.Profiles))
	for name, p := range c.Profiles {
		if p.GatewayAccount {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if err := c.Profiles[name].ValidateGatewayAccount(); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
	}
	return nil
}

// IsClaudeGateway reports whether the record is a Claude gateway profile (base_url plus token), as
// opposed to native login, Codex or AGY.
func (p Profile) IsClaudeGateway() bool { return p.BackendName() == "claude" && p.AuthMode == "" }

// gatewayAuth returns the effective configured credential input. A token command wins over a token,
// like ResolveTokenContext.
func (p Profile) gatewayAuth() (kind, value string) {
	switch {
	case p.TokenCmd != "":
		return "token_cmd", p.TokenCmd
	case p.Token != "":
		return "token", p.Token
	}
	return "", ""
}

// SameGatewayAccount reports whether both records are Claude gateway profiles with exactly the same
// base URL and effective credential input. It compares without normalizing and never reports a
// record without a credential or base URL as equal.
func (p Profile) SameGatewayAccount(o Profile) bool {
	if !p.IsClaudeGateway() || !o.IsClaudeGateway() || p.BaseURL == "" || p.BaseURL != o.BaseURL {
		return false
	}
	kind, value := p.gatewayAuth()
	okind, ovalue := o.gatewayAuth()
	return kind != "" && kind == okind && value == ovalue
}

// GatewayAccountGroup lists, sorted, the persisted names of every gateway record that shares the
// base URL and credential of the named canonical profile, including itself. It is empty when the
// name is unknown, not a gateway profile or has no credential.
func (c *Config) GatewayAccountGroup(name string) []string {
	sel, ok := c.Profiles[name]
	if !ok || !sel.IsClaudeGateway() {
		return nil
	}
	if kind, _ := sel.gatewayAuth(); kind == "" || sel.BaseURL == "" {
		return nil
	}
	var names []string
	for n, p := range c.Profiles {
		if n == name || sel.SameGatewayAccount(p) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// WithModel returns a runtime copy of a Claude gateway profile that runs the given model. The copy
// is how an account-only record runs: it has the model, no gateway_account marker, and is never
// persisted. Any other backend is refused.
func (p Profile) WithModel(model string) (Profile, error) {
	if !p.IsClaudeGateway() {
		return p, errors.New("only a Claude gateway profile can take a selected model")
	}
	model = strings.TrimSpace(model)
	if err := ValidateModelID(model); err != nil {
		return p, err
	}
	p.Model, p.GatewayAccount = model, false
	return p, nil
}

// ResolveForRunModel resolves a profile for a run that selected model, applying the enabled checks of
// ResolveForRun (disabled records, including a paused account, are refused) and then WithModel.
func (c *Config) ResolveForRunModel(name, model string) (string, Profile, error) {
	n, p, err := c.Resolve(name)
	if err == nil || p.Disabled {
		err = p.CheckEnabled(n)
	}
	if err != nil {
		return n, p, err
	}
	p, err = p.WithModel(model)
	return n, p, err
}

// SetGatewayAccountDisabled pauses or resumes one gateway account for administration. name must be
// the persisted name of a Claude gateway profile with a base URL and a credential. Only the
// disabled field changes, in that record and in every gateway record with exactly the same base URL
// and effective credential input (a token command is preferred over a token), so aliases and legacy
// references stop and resume together. The default, caller mappings, the global switch, unrelated
// profiles and unknown JSON are untouched, and the legacy profile disable guards do not apply.
func SetGatewayAccountDisabled(path, name string, disabled bool) error {
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	var profiles map[string]json.RawMessage
	if err := json.Unmarshal(fields["profiles"], &profiles); err != nil || profiles == nil {
		return errors.New("profiles must be a JSON object")
	}
	raw, ok := profiles[name]
	if !ok {
		return errors.New("unknown profile")
	}
	var sel Profile
	if err := json.Unmarshal(raw, &sel); err != nil {
		return errors.New("profile must be a JSON object")
	}
	if !sel.IsClaudeGateway() {
		return errors.New("profile is not a gateway account")
	}
	if kind, _ := sel.gatewayAuth(); kind == "" || sel.BaseURL == "" {
		return errors.New("gateway account needs base_url and a credential")
	}
	changed := false
	for n, r := range profiles {
		var p Profile
		if json.Unmarshal(r, &p) != nil || (n != name && !sel.SameGatewayAccount(p)) || p.Disabled == disabled {
			continue
		}
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(r, &entry); err != nil || entry == nil {
			return errors.New("profile must be a JSON object")
		}
		entry["disabled"], _ = json.Marshal(disabled)
		if profiles[n], err = json.Marshal(entry); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	if fields["profiles"], err = json.Marshal(profiles); err != nil {
		return err
	}
	return writeSettings(path, fields)
}

// UpdateGatewayConnection rotates the connection of an existing gateway and
// any legacy profiles that share it, as one configuration write.
func UpdateGatewayConnection(path, name string, expected, replacement Profile) error {
	validation := replacement
	validation.Model, validation.GatewayAccount = "", true
	if err := validation.ValidateGatewayAccount(); err != nil {
		return err
	}
	if !ValidEndpoint(replacement.Endpoint) {
		return errors.New("unknown endpoint (want cc or llm)")
	}
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	var profiles map[string]json.RawMessage
	if err := json.Unmarshal(fields["profiles"], &profiles); err != nil || profiles == nil {
		return errors.New("profiles must be a JSON object")
	}
	var current Profile
	if err := json.Unmarshal(profiles[name], &current); err != nil || !current.IsClaudeGateway() {
		return errors.New("unknown gateway account")
	}
	if current.BaseURL != expected.BaseURL || current.Token != expected.Token ||
		current.TokenCmd != expected.TokenCmd || current.Endpoint != expected.Endpoint {
		return errors.New("gateway connection changed while editing")
	}
	for member, raw := range profiles {
		var other Profile
		if err := json.Unmarshal(raw, &other); err != nil || member != name && !current.SameGatewayAccount(other) {
			continue
		}
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entry); err != nil || entry == nil {
			return errors.New("profile must be a JSON object")
		}
		for key, value := range map[string]string{"base_url": replacement.BaseURL, "endpoint": replacement.Endpoint,
			"token": replacement.Token, "token_cmd": replacement.TokenCmd} {
			if value == "" {
				delete(entry, key)
			} else {
				entry[key], _ = json.Marshal(value)
			}
		}
		if !current.SameGatewayAccount(replacement) {
			delete(entry, "unavailable")
		}
		profiles[member], err = json.Marshal(entry)
		if err != nil {
			return err
		}
	}
	if fields["profiles"], err = json.Marshal(profiles); err != nil {
		return err
	}
	return writeSettings(path, fields)
}
