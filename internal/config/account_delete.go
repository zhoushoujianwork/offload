package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
)

// DeleteAccount removes exactly the bindings the user reviewed. Keep the
// directory recoverable until the single config replacement has succeeded.
func DeleteAccount(backend, name string, expected []string, check func(*Config, []string) error) error {
	home, err := AccountHome(backend, name, false)
	if err != nil {
		return err
	}
	release, err := LockAccount(backend, name, true)
	if err != nil {
		return err
	}
	defer release()
	path := Path()
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	var cfg Config
	raw, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(raw, &cfg) != nil || cfg.ValidateAliases() != nil || cfg.ValidateCallerDefaults() != nil {
		return errors.New("invalid config")
	}
	var names []string
	for key, p := range cfg.Profiles {
		if p.BackendName() == backend && p.AccountID() == name {
			names = append(names, key)
		}
	}
	sort.Strings(names)
	if expected == nil || !slices.Equal(names, expected) {
		return errors.New("account bindings changed; review profiles before deleting")
	}
	for _, key := range names {
		if namesProfile(cfg.Default, key, cfg.Profiles[key].Aliases) || len(cfg.CallersUsing(key)) > 0 {
			return errors.New("change global and caller defaults before deleting this account")
		}
	}
	if err = check(&cfg, names); err != nil {
		return err
	}
	if len(names) > 0 {
		var profiles map[string]json.RawMessage
		if err = json.Unmarshal(fields["profiles"], &profiles); err != nil {
			return err
		}
		for _, key := range names {
			delete(profiles, key)
		}
		fields["profiles"], err = json.Marshal(profiles)
		if err != nil {
			return err
		}
	}
	// Checking live and scheduled work can take time. Never overwrite edits
	// made during that scan with the earlier config snapshot.
	current, err := modeSettings(path)
	if err != nil {
		return err
	}
	latest, err := json.Marshal(current)
	if err != nil || !bytes.Equal(raw, latest) {
		return errors.New("config changed during deletion; review and retry")
	}
	stage, err := os.MkdirTemp(filepath.Dir(home), ".deleting-")
	if err != nil {
		return err
	}
	defer os.Remove(stage)
	moved := filepath.Join(stage, "account")
	if err = os.Rename(home, moved); err != nil {
		return err
	}
	if len(names) > 0 {
		if err = writeSettings(path, fields); err != nil {
			return errors.Join(err, os.Rename(moved, home))
		}
	}
	if backend == "agy" {
		if err = os.Remove(filepath.Join(Dir(), "agy-quota-"+name+".json")); os.IsNotExist(err) {
			err = nil
		}
	}
	return errors.Join(err, os.RemoveAll(moved))
}
