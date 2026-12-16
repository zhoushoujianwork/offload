package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/zhoushoujianwork/offload/internal/history"
)

// ErrCallerDefaultInUse is returned when disabling or deleting a profile that a caller default
// still names. It is a fixed message so the profile-save JSON path may show it.
var ErrCallerDefaultInUse = errors.New("set another caller default first")

// NormalizeCallerDefaultKey canonicalizes a caller ID for caller_defaults. The synthetic
// "unspecified" caller of an untagged run is refused, because a default for it could never apply.
func NormalizeCallerDefaultKey(caller string) (string, error) {
	n, err := history.NormalizeCaller(caller)
	if err != nil {
		return "", err
	}
	if n == history.CallerUnspecified {
		return "", errors.New(`caller "unspecified" cannot have a default profile`)
	}
	return n, nil
}

// ValidateCallerDefaults checks the shape of caller_defaults. It does not require the named
// profiles to exist, so a hand-deleted profile fails only the runs that need it.
func (c *Config) ValidateCallerDefaults() error {
	for caller, refs := range c.CallerFallbacks {
		if c.CallerDefaults[caller] == "" {
			return fmt.Errorf("caller_fallbacks[%q] requires a caller default", caller)
		}
		for _, ref := range refs {
			if strings.TrimSpace(ref) == "" {
				return errors.New("empty fallback profile")
			}
		}
	}
	for _, caller := range sortedKeys(c.CallerDefaults) {
		n, err := NormalizeCallerDefaultKey(caller)
		if err != nil || n != caller {
			return fmt.Errorf("caller_defaults: invalid caller %q (want canonical lowercase [a-z0-9][a-z0-9._-]{0,63})", caller)
		}
		if strings.TrimSpace(c.CallerDefaults[caller]) == "" {
			return fmt.Errorf("caller_defaults[%q]: profile name must not be empty", caller)
		}
	}
	return nil
}

// DefaultFor returns the profile a new run uses when neither -p nor OFFLOAD_PROFILE chose one.
// A caller that was explicitly supplied and has a mapping wins, and mapped is then true. An empty
// caller or the synthetic "unspecified" never matches, so untagged runs keep the global default.
// The mapped name is returned as stored and is not checked here: the run resolves it like -p, so a
// missing or disabled profile fails the run instead of silently falling back.
func (c *Config) DefaultFor(caller string) (name string, mapped bool) {
	if caller != "" && caller != history.CallerUnspecified {
		if n := c.CallerDefaults[caller]; n != "" {
			return n, true
		}
	}
	return c.EffectiveDefault(), false
}

// CallersUsing lists, in order, the callers whose default is the profile, by canonical name or alias.
func (c *Config) CallersUsing(profile string) []string {
	var callers []string
	for _, caller := range sortedKeys(c.CallerDefaults) {
		if slices.ContainsFunc(c.Candidates(caller), func(ref string) bool { return namesProfile(ref, profile, c.Profiles[profile].Aliases) }) {
			callers = append(callers, caller)
		}
	}
	return callers
}

func namesProfile(ref, canonical string, aliases []string) bool {
	return ref == canonical || slices.Contains(aliases, ref)
}

// SetCallerDefault saves the default profile for one caller. The profile may be an alias; its
// canonical name is stored. The profile must exist and be enabled. Other fields, including unknown
// JSON, are preserved.
func SetCallerDefault(path, caller, name string) error {
	return SetCandidates(path, caller, []string{name})
}

func (c *Config) Candidates(caller string) []string {
	first, _ := c.DefaultFor(caller)
	return append([]string{first}, c.CallerFallbacks[caller]...)
}

// SetCandidates saves primary and quota alternatives together, preserving legacy readers.
func SetCandidates(path, caller string, names []string) error {
	key, err := NormalizeCallerDefaultKey(caller)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return errors.New("missing default profile")
	}
	c, err := Load(path)
	if err != nil {
		return err
	}
	var ordered []string
	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			return errors.New("default profile name must not be empty")
		}
		n, _, err := c.ResolveForRun(name)
		if err != nil {
			return err
		}
		if slices.Contains(ordered, n) {
			return fmt.Errorf("duplicate default profile %q", n)
		}
		ordered = append(ordered, n)
	}
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	defaults := map[string]string{}
	if raw, ok := fields["caller_defaults"]; ok {
		if err := json.Unmarshal(raw, &defaults); err != nil || defaults == nil {
			return errors.New("caller_defaults must be a JSON object of profile names")
		}
	}
	defaults[key] = ordered[0]
	if err := setFallbacks(fields, key, ordered[1:]); err != nil {
		return err
	}
	if fields["caller_defaults"], err = json.Marshal(defaults); err != nil {
		return err
	}
	return writeSettings(path, fields)
}

// ClearCallerDefault removes the saved default profile for one caller, so its runs follow the
// global default again. Clearing a caller that has no mapping succeeds without touching the file.
// The mapped profile need not exist, so a mapping to a hand-deleted profile can be cleared. Other
// fields, including unknown JSON, are preserved; the caller_defaults key is dropped when it
// becomes empty.
func ClearCallerDefault(path, caller string) error {
	key, err := NormalizeCallerDefaultKey(caller)
	if err != nil {
		return err
	}
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	raw, ok := fields["caller_defaults"]
	if !ok {
		return nil
	}
	var defaults map[string]string
	if err := json.Unmarshal(raw, &defaults); err != nil || defaults == nil {
		return errors.New("caller_defaults must be a JSON object of profile names")
	}
	if _, mapped := defaults[key]; !mapped {
		return nil
	}
	delete(defaults, key)
	if err := setCodexFallback(fields, key, false); err != nil {
		return err
	}
	if err := setFallbacks(fields, key, nil); err != nil {
		return err
	}
	if len(defaults) == 0 {
		delete(fields, "caller_defaults")
	} else if fields["caller_defaults"], err = json.Marshal(defaults); err != nil {
		return err
	}
	return writeSettings(path, fields)
}

// callerDefaultsUse reports whether any stored caller default names the profile, by canonical name
// or alias.
func callerDefaultsUse(fields map[string]json.RawMessage, profile string) (bool, error) {
	raw, ok := fields["caller_defaults"]
	if !ok {
		return false, nil
	}
	var defaults map[string]string
	if err := json.Unmarshal(raw, &defaults); err != nil {
		return false, errors.New("caller_defaults must be a JSON object of profile names")
	}
	var profiles map[string]struct {
		Aliases []string `json:"aliases"`
	}
	if raw, ok := fields["profiles"]; ok {
		_ = json.Unmarshal(raw, &profiles) // a malformed profiles object is reported by the caller
	}
	var fallback map[string][]string
	if raw := fields["caller_fallbacks"]; raw != nil {
		if err := json.Unmarshal(raw, &fallback); err != nil {
			return false, err
		}
	}
	for key, primary := range defaults {
		for _, ref := range append([]string{primary}, fallback[key]...) {
			if namesProfile(ref, profile, profiles[profile].Aliases) {
				return true, nil
			}
		}
	}
	return false, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func setFallbacks(fields map[string]json.RawMessage, key string, refs []string) error {
	m := map[string][]string{}
	if raw := fields["caller_fallbacks"]; raw != nil {
		if err := json.Unmarshal(raw, &m); err != nil || m == nil {
			return errors.New("invalid caller_fallbacks")
		}
	}
	if len(refs) == 0 {
		delete(m, key)
	} else {
		m[key] = refs
	}
	if len(m) == 0 {
		delete(fields, "caller_fallbacks")
		return nil
	}
	raw, err := json.Marshal(m)
	fields["caller_fallbacks"] = raw
	return err
}

// SetCodexFallback grants one mapped caller access to fresh managed Codex
// accounts after its own candidates are exhausted. Clearing the caller revokes it.
func SetCodexFallback(path, caller string, enabled bool) error {
	key, err := NormalizeCallerDefaultKey(caller)
	if err != nil {
		return err
	}
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	var defaults map[string]string
	if enabled && (json.Unmarshal(fields["caller_defaults"], &defaults) != nil || defaults[key] == "") {
		return errors.New("set a caller default first")
	}
	if err = setCodexFallback(fields, key, enabled); err != nil {
		return err
	}
	return writeSettings(path, fields)
}

func setCodexFallback(fields map[string]json.RawMessage, key string, enabled bool) error {
	const field = "caller_codex_fallback"
	flags := map[string]bool{}
	if raw, ok := fields[field]; ok && (json.Unmarshal(raw, &flags) != nil || flags == nil) {
		return errors.New("invalid caller_codex_fallback")
	}
	if enabled {
		flags[key] = true
	} else {
		delete(flags, key)
	}
	if len(flags) == 0 {
		delete(fields, field)
	} else {
		fields[field], _ = json.Marshal(flags)
	}
	return nil
}
