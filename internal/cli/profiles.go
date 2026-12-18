package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/quota"
)

const (
	profilesSchemaVersion = 1
	maxProfileRequest     = 64 << 10
	profilesUsage         = "usage: offload profiles [--json [--refresh-quota|--sync-quota]]"
	profileSaveUsage      = "usage: offload profile save --json   (JSON request on stdin)"
)

// profileEntry is one profile in the machine-readable list. It never carries token or token_cmd.
type profileEntry struct {
	GatewayAccount  bool                `json:"gateway_account,omitempty"`
	GatewayGroup    string              `json:"gateway_group,omitempty"`
	ModelPolicy     *config.ModelPolicy `json:"model_policy,omitempty"`
	AccountDisabled bool                `json:"account_disabled,omitempty"`
	Quota           *quota.Info         `json:"quota,omitempty"`
	Disabled        bool                `json:"disabled"`
	UseFor          string              `json:"use_for"`
	Account         string              `json:"account,omitempty"`
	CodexAccount    string              `json:"codex_account"`
	Name            string              `json:"name"`
	Backend         string              `json:"backend"`
	BaseURL         string              `json:"base_url"`
	BaseURLRedacted bool                `json:"base_url_redacted"`
	Model           string              `json:"model"`
	Endpoint        string              `json:"endpoint"`
	ReasoningEffort string              `json:"reasoning_effort"`
	ServiceTier     string              `json:"service_tier"`
	AuthMode        string              `json:"auth_mode"`
	// ToolRestrictions reports whether -allowed-tools, -disallowed-tools and -tools-disabled are
	// enforced by this profile's backend.
	ToolRestrictions bool `json:"tool_restrictions"`
	// Available is false after an unrecoverable failure; the reason is sanitized.
	Available         bool   `json:"available"`
	UnavailableReason string `json:"unavailable_reason"`
	UnavailableAt     string `json:"unavailable_at"`
	// LastSuccessAt is an RFC3339 timestamp of the last confirmed successful run or retest for an
	// unchanged third-party Claude gateway profile; omitted otherwise.
	LastSuccessAt string `json:"last_success_at,omitempty"`
}

// profileSnapshot is the `offload profiles --json` document (schema_version 1).
type profileSnapshot struct {
	ManagedAccounts   []string `json:"managed_accounts"`
	SchemaVersion     int      `json:"schema_version"`
	ConfigExists      bool     `json:"config_exists"`
	ConfiguredDefault string   `json:"configured_default"`
	DefaultModel      string   `json:"default_model,omitempty"`
	Active            string   `json:"active"`
	ActiveSource      string   `json:"active_source"`
	DelegationMode    string   `json:"delegation_mode"`
	// CallerDefaults maps an explicit --caller ID to its default profile. It never changes
	// configured_default, active or active_source, which stay global.
	CallerCodexFallback map[string]bool     `json:"caller_codex_fallback,omitempty"`
	CallerFallbacks     map[string][]string `json:"caller_fallbacks,omitempty"`
	CallerDefaults      map[string]string   `json:"caller_defaults"`
	Profiles            []profileEntry      `json:"profiles"`
	Warnings            []string            `json:"warnings"`
}

var errConfigUnreadable = errors.New("config could not be read or is invalid")

// safeBaseURL returns the URL only when it carries no userinfo, query or fragment, so private
// parameters never leave the config. The second result reports that a non-empty value was withheld.
func safeBaseURL(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(raw, "?#") || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", true
	}
	return raw, false
}

func authMode(p config.Profile) string {
	switch {
	case p.UsesNativeAuth() || p.BackendName() == "agy":
		return "native"
	case p.TokenCmd != "":
		return "token_cmd"
	case p.Token != "":
		return "token"
	}
	return "none"
}

// buildProfileSnapshot reads the config at path. A missing file is not an error. It does not
// run token_cmd and never copies credentials into the result.
func buildProfileSnapshot(path string) (profileSnapshot, error) {
	snap := profileSnapshot{ManagedAccounts: config.ManagedAccountNames(), SchemaVersion: profilesSchemaVersion, ActiveSource: "none",
		DelegationMode: config.ModeProactive, CallerDefaults: map[string]string{}, Profiles: []profileEntry{}, Warnings: []string{}}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return snap, nil
	}
	cfg, err := config.Load(path)
	if err != nil {
		return snap, errConfigUnreadable
	}
	snap.ConfigExists = true
	snap.CallerCodexFallback = cfg.CallerCodexFallback
	snap.CallerFallbacks = cfg.CallerFallbacks
	snap.ConfiguredDefault = cfg.Default
	snap.DefaultModel = cfg.DefaultModel
	for caller, name := range cfg.CallerDefaults {
		snap.CallerDefaults[caller] = name
	}
	if cfg.DelegationMode != "" {
		if config.ValidMode(cfg.DelegationMode) {
			snap.DelegationMode = cfg.DelegationMode
		} else {
			snap.Warnings = append(snap.Warnings, "The configured delegation mode is not recognized.")
		}
	}
	names := make([]string, 0, len(cfg.Profiles))
	for n := range cfg.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := cfg.Profiles[n]
		base, redacted := safeBaseURL(p.BaseURL)
		policy := p.Policy()
		entry := profileEntry{GatewayAccount: p.GatewayAccount, ModelPolicy: &policy, Account: p.Account, CodexAccount: p.CodexAccount, Name: n, Backend: p.BackendName(), BaseURL: base,
			BaseURLRedacted: redacted, Model: p.Model, Endpoint: p.Endpoint, UseFor: p.UseFor,
			ReasoningEffort: p.ReasoningEffort, ServiceTier: p.ServiceTier, AuthMode: authMode(p),
			ToolRestrictions: p.SupportsToolRestrictions()}.withAvailability(p)
		if p.CodexAccount != "" && entry.Available {
			entry.Quota = displayedCodexQuota(p.CodexAccount, config.ReadAccount("codex", p.CodexAccount).Status)
		}
		if isThirdPartyClaudeGateway(p) {
			entry.LastSuccessAt = readGatewaySuccess(path, n, p)
			if group := cfg.GatewayAccountGroup(n); len(group) > 0 {
				entry.GatewayGroup = group[0]
			}
		}
		snap.Profiles = append(snap.Profiles, entry)
	}
	envName := os.Getenv("OFFLOAD_PROFILE")
	switch {
	case envName != "":
		snap.ActiveSource = "environment"
	case cfg.Default != "":
		snap.ActiveSource = "config"
	}
	if name, _, err := cfg.Resolve(""); err == nil {
		snap.Active = name
	} else if snap.ActiveSource == "environment" {
		snap.Warnings = append(snap.Warnings, "OFFLOAD_PROFILE does not select a usable profile.")
	} else if snap.DefaultModel == "" {
		snap.Warnings = append(snap.Warnings, "The configured default profile is missing or not usable.")
	}
	snap.attachQuota(quota.Cached())
	return snap, nil
}

func (s *profileSnapshot) attachQuota(data quota.Snapshot) {
	s.attachQuotaByAccount(map[string]quota.Snapshot{"": data})
}

func (s *profileSnapshot) attachQuotaByAccount(snaps map[string]quota.Snapshot) {
	now := time.Now()
	for i, p := range s.Profiles {
		if p.Backend != "agy" {
			continue
		}
		data, ok := snaps[p.Account]
		if !ok {
			if p.Account != "" && !config.AccountUsable("agy", p.Account) {
				data = quota.Snapshot{}
			} else {
				data = quota.CachedFor(p.Account)
			}
			snaps[p.Account] = data
		}
		q := data.For(p.Model, now)
		s.Profiles[i].Quota = &q
	}
}

func (s *profileSnapshot) refreshQuota(force bool) {
	snaps := map[string]quota.Snapshot{}
	for _, p := range s.Profiles {
		if p.Backend != "agy" || p.Disabled {
			continue
		}
		if p.Account != "" && !config.AccountUsable("agy", p.Account) {
			continue
		}
		if _, seen := snaps[p.Account]; seen {
			continue
		}
		if force {
			snaps[p.Account] = quota.RefreshFor(context.Background(), p.Account, true)
		} else {
			snaps[p.Account] = quota.SyncFor(context.Background(), p.Account)
		}
	}
	if len(snaps) > 0 {
		s.attachQuotaByAccount(snaps)
	}
}

func writeSnapshot(stdout, stderr io.Writer, snap profileSnapshot) int {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(snap); err != nil {
		return 2
	}
	return writeAll(stdout, stderr, buf.Bytes())
}

// writeAll reports a failed or short write with a fixed message that carries no output content.
func writeAll(w, stderr io.Writer, b []byte) int {
	if n, err := w.Write(b); err != nil || n != len(b) {
		return fail(stderr, errors.New("could not write output"))
	}
	return 0
}

// cmdProfilesArgs keeps the plain-text listing for no arguments and adds --json.
func cmdProfilesArgs(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		return cmdProfiles(stdout, stderr)
	case (len(args) == 1 || len(args) == 2 && (args[1] == "--refresh-quota" || args[1] == "--sync-quota")) && args[0] == "--json":
		snap, err := buildProfileSnapshot(config.Path())
		if err != nil {
			return fail(stderr, err)
		}
		if len(args) == 2 {
			snap.refreshQuota(args[1] == "--refresh-quota")
		}
		return writeSnapshot(stdout, stderr, snap)
	}
	return fail(stderr, errors.New(profilesUsage))
}

// profileSaveRequest is the stdin document of `offload profile save --json`. Pointer fields
// are patches: omitted (or null) keeps the stored value.
type profileSaveRequest struct {
	Disabled        *bool   `json:"disabled"`
	UseFor          *string `json:"use_for"`
	Account         *string `json:"account,omitempty"`
	CodexAccount    *string `json:"codex_account"`
	Name            string  `json:"name"`
	Create          bool    `json:"create"`
	Backend         *string `json:"backend"`
	BaseURL         *string `json:"base_url"`
	Model           *string `json:"model"`
	Endpoint        *string `json:"endpoint"`
	ReasoningEffort *string `json:"reasoning_effort"`
	ServiceTier     *string `json:"service_tier"`
	AuthMode        *string `json:"auth_mode"`
	Secret          *string `json:"secret"`
}

var (
	errRequestTooLarge = errors.New("request exceeds 64 KiB")
	errRequestInvalid  = errors.New("invalid profile request: expected one JSON object with known fields")
)

func readProfileRequest(stdin io.Reader) (profileSaveRequest, error) {
	var req profileSaveRequest
	b, err := io.ReadAll(io.LimitReader(stdin, maxProfileRequest+1))
	if err != nil {
		return req, errRequestInvalid
	}
	if len(b) > maxProfileRequest {
		return req, errRequestTooLarge
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return profileSaveRequest{}, errRequestInvalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return profileSaveRequest{}, errRequestInvalid
	}
	return req, nil
}

// safeSaveErrors are the fixed config validation messages that may be shown to the caller.
// Anything else is replaced so request values, paths and parser details never reach the output.
var safeSaveErrors = map[string]bool{
	"set another default first":                                                  true,
	"invalid Claude reasoning effort":                                            true,
	"use_for must be a single line without control characters":                   true,
	"use_for must be at most 300 characters":                                     true,
	"profile name must not be empty":                                             true,
	"profile already exists":                                                     true,
	"unknown profile":                                                            true,
	"unknown backend":                                                            true,
	"invalid Codex reasoning effort":                                             true,
	"invalid Codex service tier":                                                 true,
	"invalid agy reasoning effort":                                               true,
	"agy uses native credentials and cannot use Offload gateway settings":        true,
	"agy cannot use Codex account or service tier settings":                      true,
	"endpoint applies only to claude profiles":                                   true,
	"base URL must be http(s) with a host":                                       true,
	"model is required":                                                          true,
	"authentication is required":                                                 true,
	"unknown endpoint (want cc or llm)":                                          true,
	"secret is required for token or token_cmd":                                  true,
	"secret is only allowed with token or token_cmd":                             true,
	"unknown auth_mode (want preserve, token, token_cmd, none or native)":        true,
	"auth_mode applies only to claude profiles":                                  true,
	"native auth cannot be combined with base_url, token, token_cmd or endpoint": true,
	"set another caller default first":                                           true,
}

func safeSaveError(err error) error {
	if safeSaveErrors[err.Error()] {
		return err
	}
	return errors.New("profile could not be saved")
}

// disabledOnly is an administrative patch and does not require usable credentials.
func (r profileSaveRequest) disabledOnly() bool {
	return !r.Create && r.Disabled != nil && r.UseFor == nil && r.Account == nil && r.CodexAccount == nil &&
		r.Backend == nil && r.BaseURL == nil && r.Model == nil && r.Endpoint == nil &&
		r.ReasoningEffort == nil && r.ServiceTier == nil && r.AuthMode == nil && r.Secret == nil
}

// applyProfileRequest builds the complete profile from the stored one plus the request patch.
func applyProfileRequest(p config.Profile, req profileSaveRequest) (config.Profile, error) {
	if req.Disabled != nil {
		p.Disabled = *req.Disabled
	}
	if req.Create && req.Backend == nil {
		p.Backend = "claude"
	}
	if req.Backend != nil {
		if *req.Backend != p.BackendName() {
			p.Account = ""
		}
		if p.BackendName() != "agy" && *req.Backend == "agy" {
			p.BaseURL, p.Endpoint, p.AuthMode, p.Token, p.TokenCmd = "", "", "", "", ""
			p.ServiceTier, p.ReasoningEffort = "", ""
		}
		p.Backend = *req.Backend
	}
	if req.BaseURL != nil {
		p.BaseURL = strings.TrimSpace(*req.BaseURL)
	}
	if req.UseFor != nil {
		p.UseFor = *req.UseFor
	}
	if req.Model != nil {
		p.Model = strings.TrimSpace(*req.Model)
	}
	if req.Endpoint != nil {
		p.Endpoint = *req.Endpoint
	}
	if !config.ValidEndpoint(p.Endpoint) {
		return p, errors.New("unknown endpoint (want cc or llm)")
	}
	if req.ReasoningEffort != nil {
		p.ReasoningEffort = *req.ReasoningEffort
	}
	if req.ServiceTier != nil {
		p.ServiceTier = *req.ServiceTier
	} else if req.Create && p.BackendName() == "codex" {
		// Default only new requests; explicit Off/inheritance and saved profiles stay intact.
		p.ServiceTier = "priority"
	}
	if req.Account != nil {
		p.Account = *req.Account
	}
	if req.CodexAccount != nil {
		p.CodexAccount = *req.CodexAccount
	}
	if p.BackendName() != "codex" {
		p.CodexAccount = ""
	}
	mode := "preserve"
	if req.AuthMode != nil {
		mode = *req.AuthMode
	}
	secret := ""
	if req.Secret != nil {
		secret = strings.TrimSpace(*req.Secret)
	}
	switch mode {
	case "preserve", "none":
		if req.Secret != nil {
			return p, errors.New("secret is only allowed with token or token_cmd")
		}
		if mode == "none" {
			p.Token, p.TokenCmd = "", ""
		}
	case "native":
		if req.Secret != nil {
			return p, errors.New("secret is only allowed with token or token_cmd")
		}
		if p.BackendName() == "agy" {
			break // Native credentials are inherent to the agy backend.
		}
		if p.BackendName() != "claude" {
			return p, errors.New("auth_mode applies only to claude profiles")
		}
		// Switching an existing gateway profile to native drops its gateway settings. Fields the
		// request sets explicitly are kept so SaveProfile rejects a contradictory request.
		p.AuthMode = config.AuthModeNative
		p.Token, p.TokenCmd = "", ""
		if req.BaseURL == nil {
			p.BaseURL = ""
		}
		if req.Endpoint == nil {
			p.Endpoint = ""
		}
	case "token", "token_cmd":
		if secret == "" {
			return p, errors.New("secret is required for token or token_cmd")
		}
		if req.Account == nil {
			p.Account = ""
		}
		p.AuthMode = "" // a credential selects the gateway path
		p.Token, p.TokenCmd = "", ""
		if mode == "token" {
			p.Token = secret
		} else {
			p.TokenCmd = secret
		}
	default:
		return p, errors.New("unknown auth_mode (want preserve, token, token_cmd, none or native)")
	}
	return p, nil
}

// cmdProfile handles `offload profile save --json`. Creating selects the new profile as default
// (SaveProfile semantics); editing keeps the saved default. Names are exact and immutable.
func cmdProfile(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "upgrade" {
		return cmdUpgrade(args[1:], stdout, stderr)
	}
	if len(args) >= 1 && args[0] == "models" {
		return cmdProfileModels(args[1:], stdout, stderr)
	}
	if len(args) >= 1 && (args[0] == "disable" || args[0] == "enable" || args[0] == "delete") {
		return cmdProfileLifecycle(args, stdout, stderr)
	}
	if len(args) >= 1 && args[0] == "test" {
		return cmdProfileTest(args[1:], stdout, stderr)
	}
	if len(args) != 2 || args[0] != "save" || args[1] != "--json" {
		return fail(stderr, errors.New(profileSaveUsage))
	}
	req, err := readProfileRequest(stdin)
	if err != nil {
		return fail(stderr, err)
	}
	path := config.Path()
	var base config.Profile
	if !req.Create {
		cfg, err := config.Load(path)
		if err != nil {
			return fail(stderr, errors.New("unknown profile"))
		}
		p, ok := cfg.Profiles[req.Name]
		if !ok {
			return fail(stderr, errors.New("unknown profile"))
		}
		base = p
	}
	profile, err := applyProfileRequest(base, req)
	if err != nil {
		return fail(stderr, safeSaveError(err))
	}
	if !req.Create && (profile.Model != base.Model || profileFingerprint(req.Name, base) != profileFingerprint(req.Name, profile)) {
		// A changed backend or binding must not inherit the previous account's automatic enrollment.
		mode := base.Policy().Mode
		if profile.BackendName() != base.BackendName() || profile.AccountID() != base.AccountID() || isThirdPartyClaudeGateway(profile) != isThirdPartyClaudeGateway(base) {
			profile.ModelPolicy = nil
			mode = profile.Policy().Mode
		}
		profile.ModelPolicy = &config.ModelPolicy{Mode: mode}
	}
	if req.disabledOnly() {
		err = config.SetProfileDisabled(path, req.Name, *req.Disabled)
	} else {
		err = config.SaveProfile(path, req.Name, profile, req.Create)
	}
	if err != nil {
		return fail(stderr, safeSaveError(err))
	}
	snap, err := buildProfileSnapshot(path)
	if err != nil {
		return fail(stderr, err)
	}
	return writeSnapshot(stdout, stderr, snap)
}

func (e profileEntry) withAvailability(p config.Profile) profileEntry {
	e.Available = p.Available()

	e.Disabled = p.Disabled
	e.AccountDisabled = p.AccountDisabled()
	if p.Unavailable != nil {
		e.UnavailableReason, e.UnavailableAt = config.SanitizeReason(p.Unavailable.Reason), p.Unavailable.At
	}
	if !p.AccountAvailable() {
		e.UnavailableReason = "Account disabled or sign-in required"
	}
	return e
}
