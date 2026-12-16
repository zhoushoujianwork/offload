package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type AccountState struct {
	Status    string `json:"status"`
	Disabled  bool   `json:"disabled,omitempty"`
	CheckedAt string `json:"checked_at,omitempty"`
}

var ErrAccount = errors.New("managed account unavailable; check account name and sign-in")

func (p Profile) AccountID() string {
	if p.BackendName() == "codex" {
		return p.CodexAccount
	}
	return p.Account
}
func (p Profile) AccountDisabled() bool {
	return p.AccountID() != "" && ReadAccount(p.BackendName(), p.AccountID()).Disabled
}
func (p Profile) AccountAvailable() bool {
	return p.AccountID() == "" || AccountUsable(p.BackendName(), p.AccountID())
}

func AccountRoot(backend string) (string, error) {
	switch backend {
	case "agy", "claude", "codex":
		return filepath.Join(Dir(), backend+"-accounts"), nil
	}
	return "", ErrAccount
}

// Only the legacy Codex auth leaf may point outside the private account tree.
func AccountHome(backend, name string, create bool) (string, error) {
	root, err := AccountRoot(backend)
	if err != nil || !accountName.MatchString(name) {
		return "", ErrAccount
	}
	if create {
		if err = os.MkdirAll(Dir(), 0700); err != nil {
			return "", ErrAccount
		}
	}
	home := filepath.Join(root, name)
	for _, path := range []string{Dir(), root, home} {
		if create && path != Dir() {
			if err = os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
				return "", ErrAccount
			}
		}
		st, err := os.Lstat(path)
		if err != nil || !st.IsDir() || (backend != "codex" && path == home && st.Mode().Perm()&0077 != 0) {
			return "", ErrAccount
		}
	}
	return home, nil
}

func ReadAccount(backend, name string) AccountState {
	broken := AccountState{Status: "broken"}
	home, err := AccountHome(backend, name, false)
	if err != nil {
		return broken
	}
	state := AccountState{Status: "unchecked"}
	path := filepath.Join(home, ".offload-state.json")
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() || st.Size() > 4096 {
			return broken
		}
		data, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(data, &state) != nil {
			return broken
		}
	} else if !os.IsNotExist(err) || backend != "codex" {
		return broken
	}
	if backend == "codex" {
		if _, err := ManagedAccountHome(name); err != nil {
			state.Status = "broken"
		} else if st, err := os.Lstat(filepath.Join(home, "auth.json")); err == nil && st.Mode()&os.ModeSymlink != 0 {
			state.Status = "linked"
		}
	}
	return state
}
func AccountUsable(backend, name string) bool {
	if name == "" {
		return true
	}
	s := ReadAccount(backend, name)
	return !s.Disabled && (s.Status == "ready" || s.Status == "linked" || s.Status == "unchecked")
}
func WriteAccount(backend, name string, s AccountState) error {
	home, err := AccountHome(backend, name, false)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(home, ".state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	encErr := json.NewEncoder(f).Encode(s)
	if err = f.Close(); err != nil || encErr != nil {
		return ErrAccount
	}
	return os.Rename(f.Name(), filepath.Join(home, ".offload-state.json"))
}
func (s *AccountState) Checked(status string) {
	s.Status = status
	s.CheckedAt = time.Now().UTC().Format(time.RFC3339Nano)
}

func AccountEnv(base []string, backend, name string) ([]string, error) {
	home, err := AccountHome(backend, name, false)
	if err != nil {
		return nil, err
	}
	env := make([]string, 0, len(base)+5)
	for _, v := range base {
		key, _, _ := strings.Cut(v, "=")
		switch key {
		case "CODEX_HOME", "OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "CLAUDE_CONFIG_DIR", "CLAUDECODE", "GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "CLOUDSDK_CONFIG", "GEMINI_CLI_HOME", "ANTIGRAVITY_HOME", "AGY_HOME":
			continue
		}
		if strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_CODE_") {
			continue
		}
		if backend == "agy" && (key == "HOME" || strings.HasPrefix(key, "XDG_") || strings.HasPrefix(key, "GOOGLE_") || strings.HasPrefix(key, "AGY_") || strings.HasPrefix(key, "ANTIGRAVITY_")) {
			continue
		}
		env = append(env, v)
	}
	switch backend {
	case "codex":
		return append(env, "CODEX_HOME="+home), nil
	case "claude":
		return append(env, "CLAUDE_CONFIG_DIR="+home, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"), nil
	default:
		return append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"), "XDG_DATA_HOME="+filepath.Join(home, ".local", "share"), "XDG_CACHE_HOME="+filepath.Join(home, ".cache")), nil
	}
}
