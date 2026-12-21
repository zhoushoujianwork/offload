package worker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zhoushoujianwork/offload/internal/config"
)

// EnvSecrets selects values for SDK output and transcript redaction.
// Exempt only the exact public Python switch. Another variable with the
// same value still requires masking, even for a one-character credential.
// The returned map is read-only and may alias set.
func EnvSecrets(set map[string]string) map[string]string {
	const flag = "PYTHONDONTWRITEBYTECODE"
	if set[flag] != "1" {
		return set
	}
	secrets := maps.Clone(set)
	delete(secrets, flag)
	return secrets
}

// NewEnvironment creates an owned, persistent native home and empty workspace.
// Retention belongs to the caller; this is configuration isolation, not a sandbox.
func NewEnvironment() (string, error) {
	root, err := os.MkdirTemp("", "offload-environment-")
	if err != nil {
		return "", err
	}
	if err := initializeEnvironment(root, true); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(root)
}

// NewEnvironmentAt exclusively creates an environment at a caller-selected root.
// It never removes or overwrites a root that existed before this call.
func NewEnvironmentAt(root string) (string, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", errors.New("environment root must be a clean absolute path")
	}
	if err := initializeEnvironment(root, false); err != nil {
		return "", err
	}
	return root, nil
}

func initializeEnvironment(root string, exists bool) error {
	created, ready := root, false
	defer func() {
		if !ready {
			_ = os.RemoveAll(created)
		}
	}()
	if !exists {
		if err := os.Mkdir(root, 0700); err != nil {
			created = ""
			return err
		}
	} else {
		canonical, err := filepath.EvalSymlinks(root)
		if err != nil {
			return err
		}
		root, created = canonical, canonical
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil || canonical != root {
		return errors.New("environment root must not contain symlinks")
	}
	for _, name := range []string{"workspace", "home", "codex", "claude", "config", "cache", "data"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(root, "environment.json"), []byte(`{"version":1}`), 0600); err != nil {
		return err
	}
	ready = true
	return nil
}

func privateEnvironmentFile(path string) ([]byte, error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0077 != 0 || before.Size() > 1<<20 {
		return nil, errors.New("isolated environment requires a private regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.New("isolated environment file changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, errors.New("isolated environment file exceeds limit")
	}
	return raw, nil
}

func environmentDirectory(root string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return errors.New("environment root must be a clean absolute path")
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil || canonical != root {
		return errors.New("environment root must not contain symlinks")
	}
	for _, name := range []string{"", "workspace", "home", "codex", "claude", "config", "cache", "data"} {
		st, err := os.Lstat(filepath.Join(root, name))
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm()&0077 != 0 {
			return errors.New("environment directories must be private and not symlinks")
		}
	}
	raw, err := privateEnvironmentFile(filepath.Join(root, "environment.json"))
	if err != nil {
		return err
	}
	var metadata struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(raw, &metadata) != nil || metadata.Version != 1 {
		return errors.New("unrecognized isolated environment")
	}
	return nil
}

// ValidateEnvironment applies the same layout checks that guard execution to an
// existing isolated environment root: a clean canonical absolute path, private
// non-symlink directories, and a recognized environment.json. It reads no
// credentials and changes nothing.
func ValidateEnvironment(root string) error { return environmentDirectory(root) }

func (o *Opts) prepareEnvironment(sourceHome string) (func() error, error) {
	host := o.Native != nil && o.Native.HostEnvironment
	nativeHome := o.Native != nil && o.Native.ClaudeUserHome
	if nativeHome {
		if o.EnvironmentDirectory == "" || !o.Profile.UsesNativeAuth() || o.Profile.Account != "" || o.Context != nil {
			return nil, errors.New("Claude user HOME requires a default native-auth profile with isolated worker state")
		}
		account, err := user.Current()
		if err != nil || account.Username == "" || !filepath.IsAbs(account.HomeDir) || filepath.Clean(account.HomeDir) != account.HomeDir {
			return nil, errors.New("could not resolve the current OS user's HOME for Claude login")
		}
		o.claudeUserHome, o.claudeUser = account.HomeDir, account.Username
	}
	var hostHome string
	if host {
		if o.EnvironmentDirectory == "" || o.Context != nil {
			return nil, errors.New("host environment requires separate managed native state")
		}
		var err error
		hostHome, err = os.UserHomeDir()
		if err != nil || !filepath.IsAbs(hostHome) {
			return nil, errors.New("host environment requires an absolute user HOME")
		}
	}
	if o.EnvironmentDirectory == "" {
		if o.Native != nil && (o.Native.NativeProject || o.Native.SharedWorkspace) {
			return nil, errors.New("native project discovery and shared workspaces require an isolated environment")
		}
		return func() error { return nil }, nil
	}
	if o.Profile.UsesNativeAuth() && !nativeHome {
		return nil, errors.New("a native-auth Claude profile cannot be combined with an isolated environment: the environment replaces the home that holds the official login")
	}
	root := o.EnvironmentDirectory
	if err := environmentDirectory(root); err != nil {
		return nil, err
	}
	if o.Native != nil && o.Native.ProfileDirectory != "" {
		return nil, errors.New("an explicit native profile cannot be combined with an isolated environment")
	}
	shared := o.Native != nil && o.Native.SharedWorkspace
	if shared {
		dir, err := filepath.EvalSymlinks(o.Dir)
		if err != nil || !filepath.IsAbs(o.Dir) || dir != o.Dir {
			return nil, errors.New("a shared workspace must be a canonical absolute directory")
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("a shared workspace must be a private directory")
		}
	} else if o.Dir != filepath.Join(root, "workspace") {
		return nil, errors.New("isolated execution requires its owned workspace; mount task directories explicitly")
	}
	if o.Native != nil && o.Native.NativeProject {
		name := "CLAUDE.md"
		if o.Profile.BackendName() == "codex" {
			name = "AGENTS.md"
		}
		if _, err := privateEnvironmentFile(filepath.Join(o.Dir, name)); err != nil {
			return nil, fmt.Errorf("native project requires a private regular %s: %w", name, err)
		}
	}
	bindingValues := []string{o.ProfileName, o.Profile.BackendName(), o.Profile.CodexAccount, sourceHome}
	if nativeHome {
		bindingValues = append(bindingValues, "claude-user-home-v1", o.claudeUserHome)
	}
	if host {
		bindingValues = append(bindingValues, "host-environment-v1", hostHome)
	}
	if shared {
		bindingValues = append(bindingValues, "shared-workspace-v1", o.Dir)
	}
	if o.Native != nil && o.Native.CodexAppServer {
		manifest, err := exactSkillManifest(o.Native.SkillRoots)
		if err != nil {
			return nil, err
		}
		paths := append([]string(nil), manifest.Paths...)
		sort.Strings(paths)
		bindingValues = append(bindingValues, "codex-app-server-exact-skills-v1")
		bindingValues = append(bindingValues, paths...)
	}
	binding, _ := json.Marshal(bindingValues)
	sum := sha256.Sum256(binding)
	identity := []byte(hex.EncodeToString(sum[:]))
	path := filepath.Join(root, "binding")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = f.Write(identity)
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
	} else if errors.Is(err, os.ErrExist) {
		var existing []byte
		existing, err = privateEnvironmentFile(path)
		if err == nil && !bytes.Equal(existing, identity) {
			err = errors.New("isolated environment belongs to another execution profile or account")
		}
	}
	if err != nil {
		return nil, err
	}
	if host {
		o.environment = ApplyEnvChanges(os.Environ(), map[string]string{"HOME": hostHome}, nil)
	} else {
		o.environment = []string{"HOME=" + filepath.Join(root, "home"), "XDG_CONFIG_HOME=" + filepath.Join(root, "config"), "XDG_CACHE_HOME=" + filepath.Join(root, "cache"), "XDG_DATA_HOME=" + filepath.Join(root, "data"), "XDG_STATE_HOME=" + filepath.Join(root, "data"), "CLAUDE_CONFIG_DIR=" + filepath.Join(root, "claude")}
		keys := []string{"PATH", "TMPDIR", "LANG", "LC_ALL", "SSL_CERT_FILE", "SSL_CERT_DIR"}
		if o.Context != nil && o.Context.Clean {
			keys = []string{"PATH", "LANG", "LC_ALL"}
			o.environment = append(o.environment, "TMPDIR="+filepath.Join(root, "cache"))
		}
		for _, key := range keys {
			if value, ok := os.LookupEnv(key); ok {
				o.environment = append(o.environment, key+"="+value)
			}
		}
	}
	if nativeHome {
		// Claude uses the prefix as an executable for stdio MCP as well as
		// shell commands. The wrapper restores the isolated tool HOME.
		f, err := os.CreateTemp(root, "claude-shell-")
		if err != nil {
			return nil, err
		}
		path := f.Name()
		home := "'" + strings.ReplaceAll(filepath.Join(root, "home"), "'", "'\"'\"'") + "'"
		_, writeErr := f.WriteString("#!/bin/sh\nexport HOME=" + home + "\nexec /bin/sh -c \"$1\"\n")
		if err := errors.Join(writeErr, f.Close(), os.Chmod(path, 0700)); err != nil {
			_ = os.Remove(path)
			return nil, err
		}
		o.claudeShellPrefix = path
		return func() error { return os.Remove(path) }, nil
	}
	if o.Profile.BackendName() != "codex" {
		if o.Native != nil && !nativeHome {
			snapshot := *o.Native
			snapshot.ProfileDirectory = filepath.Join(root, "claude")
			o.Native = &snapshot
		}
		return func() error { return nil }, nil
	}
	destination := filepath.Join(root, "codex")
	o.CodexHome = destination
	if o.Resume != "" {
		if _, err := codexRollout(o.Resume, destination); err != nil {
			return nil, errors.New("native session is not recorded in this isolated environment")
		}
	}
	if o.Context != nil && o.Context.Clean {
		if _, err := os.Lstat(filepath.Join(destination, "auth.json")); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("clean Codex context requires an absent native auth.json")
		}
		return func() error { return nil }, nil
	}
	target := filepath.Join(destination, "auth.json")
	source := filepath.Join(sourceHome, "auth.json")
	if st, err := os.Lstat(source); err == nil && st.Mode()&os.ModeSymlink != 0 {
		if st, err := os.Lstat(sourceHome); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("linked authentication requires a real source home")
		}
		resolved, account, err := config.ResolveOAuthFile(source)
		if err != nil {
			return nil, err
		}
		if existing, err := os.Lstat(target); err == nil {
			if existing.Mode()&os.ModeSymlink != 0 {
				current, _, err := config.ResolveOAuthFile(target)
				if err != nil || current != resolved {
					return nil, errors.New("isolated authentication belongs to another source")
				}
			} else {
				raw, err := privateEnvironmentFile(target)
				if err != nil {
					return nil, err
				}
				current, err := config.OAuthAccountID(raw)
				if err != nil || current != account {
					return nil, errors.New("isolated authentication belongs to another account")
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := config.LinkAuthFile(destination, resolved); err != nil {
			return nil, err
		}
		return func() error { return nil }, nil
	}
	if _, err := os.Lstat(target); err == nil {
		if _, err = privateEnvironmentFile(target); err != nil {
			return nil, err
		}
		return func() error { return nil }, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	auth, err := privateEnvironmentFile(source)
	if err != nil {
		return nil, errors.New("isolated Codex execution requires file-backed authentication for the selected account")
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = file.Write(auth)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
	} else if errors.Is(err, os.ErrExist) {
		_, err = privateEnvironmentFile(target)
	}
	if err != nil {
		return nil, err
	}
	// This environment owns its authentication snapshot and native refreshes.
	// Never race a source account's login/logout or overwrite its credentials.
	return func() error { return nil }, nil
}

func (o Opts) baseEnvironment() []string {
	base := os.Environ()
	if o.environment != nil {
		base = append([]string(nil), o.environment...)
	}
	return ApplyEnvChanges(base, o.EnvSet, o.EnvUnset)
}

// ApplyEnvChanges returns a copy of base with unset names removed and set
// values added or replacing existing entries. It never touches the process
// environment, so concurrent runs cannot affect each other.
func ApplyEnvChanges(base []string, set map[string]string, unset []string) []string {
	if len(set) == 0 && len(unset) == 0 {
		return base
	}
	drop := make(map[string]bool, len(set)+len(unset))
	for _, k := range unset {
		drop[k] = true
	}
	for k := range set {
		drop[k] = true
	}
	out := make([]string, 0, len(base)+len(set))
	for _, kv := range base {
		if k, _, _ := strings.Cut(kv, "="); !drop[k] {
			out = append(out, kv)
		}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+set[k])
	}
	return out
}
