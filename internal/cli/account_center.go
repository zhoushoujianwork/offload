package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/quota"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

type accountRow struct {
	Backend   string      `json:"backend"`
	Name      string      `json:"name"`
	Profiles  []string    `json:"profiles"`
	Status    string      `json:"status"`
	CheckedAt string      `json:"checked_at,omitempty"`
	Quota     *quota.Info `json:"quota,omitempty"`
}

func accountRows() ([]accountRow, error) {
	cfg := &config.Config{}
	if _, err := os.Stat(config.Path()); !os.IsNotExist(err) {
		cfg, err = config.Load(config.Path())
		if err != nil {
			return nil, errConfigUnreadable
		}
	}
	rows := []accountRow{}
	for _, backend := range []string{"codex", "claude", "agy"} {
		root, _ := config.AccountRoot(backend)
		entries, _ := os.ReadDir(root)
		names := map[string][]string{}
		for _, entry := range entries {
			if _, err := config.AccountHome(backend, entry.Name(), false); err == nil {
				names[entry.Name()] = []string{}
			}
		}
		for profile, p := range cfg.Profiles {
			if id := p.AccountID(); p.BackendName() == backend && id != "" {
				names[id] = append(names[id], profile)
			}
		}
		for name, profiles := range names {
			sort.Strings(profiles)
			state := config.ReadAccount(backend, name)
			if state.Disabled {
				state.Status = "disabled"
			}
			row := accountRow{Backend: backend, Name: name, Profiles: profiles, Status: state.Status, CheckedAt: state.CheckedAt}
			if backend == "codex" {
				row.Quota = displayedCodexQuota(name, state.Status)
			}
			rows = append(rows, row)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Backend == b.Backend {
			return a.Name < b.Name
		}
		return a.Backend < b.Backend
	})
	return rows, nil
}

func accountCenter(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(args) == 2 && args[1] == "--json" && (args[0] == "list" || args[0] == "sync") {
		rows, err := accountRows()
		if err != nil {
			return fail(stderr, err)
		}
		if args[0] == "sync" {
			if err = config.CheckEnabledAt(config.Path()); err != nil {
				return fail(stderr, err)
			}
			syncAccounts(ctx, rows)
			rows, err = accountRows()
			if err != nil {
				return fail(stderr, err)
			}
		}
		if err = json.NewEncoder(stdout).Encode(map[string]any{"accounts": rows}); err != nil {
			return 2
		}
		return 0
	}
	if len(args) != 3 || args[0] == "sync" {
		return fail(stderr, errors.New("usage: accounts list|sync --json or accounts login|check|enable|disable <backend> <name>"))
	}
	if err := accountAction(ctx, args[0], args[1], args[2]); err != nil {
		return fail(stderr, err)
	}
	return 0
}

// codexRetryGap spaces repeated Codex checks after a failed or incomplete attempt.
// It stays below the App's 30 second poll, so every poll can retry once.
const codexRetryGap = 20 * time.Second

// syncDue reports whether a silent check should run. Codex follows its balance:
// a missing, unknown, RefreshAhead-old or reset balance is renewed, and an
// unchecked account is retried. Other accounts keep the MaxAge interval.
func syncDue(row accountRow, now time.Time) bool {
	checked, err := time.Parse(time.RFC3339, row.CheckedAt)
	known := err == nil && !checked.After(now)
	if row.Backend == "codex" {
		if known && now.Sub(checked) < codexRetryGap {
			return false
		}
		return row.Status == "unchecked" || row.Quota.RefreshDue(now)
	}
	return !known || now.Sub(checked) >= quota.MaxAge
}

// Never start interactive authentication or use a linked credential from a timer.
// A busy account keeps its state and balance and is retried on the next call.
func syncAccounts(ctx context.Context, rows []accountRow) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, row := range rows {
		if row.Status != "ready" && row.Status != "unchecked" {
			continue
		}
		if !syncDue(row, time.Now()) {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			_ = accountAction(ctx, "sync", row.Backend, row.Name)
		}()
	}
	wg.Wait()
}

var errLogin = errors.New("sign-in required; use the account login action")
var errCheck = errors.New("account check incomplete; retry later")

func accountAction(ctx context.Context, action, backend, name string) error {
	login := action == "login"
	home, err := config.AccountHome(backend, name, login)
	if err != nil {
		return err
	}
	release, err := config.LockAccount(backend, name, true)
	if err != nil {
		return err
	}
	defer release()
	state := config.ReadAccount(backend, name)
	switch action {
	case "disable", "enable":
		state.Disabled = action == "disable"
		return config.WriteAccount(backend, name, state)
	case "check", "sync":
		if action == "sync" && state.Status == "login_required" {
			return errLogin
		}
		if state.Disabled || state.Status == "broken" || state.Status == "linked" {
			return config.ErrAccount
		}
	case "login":
		ctx, cancel := context.WithTimeout(ctx, 9*time.Minute)
		defer cancel()
		if backend == "codex" {
			err = loginCodex(ctx, home)
		} else {
			err = nativeAuth(ctx, backend, name, true)
			if err == nil && backend == "agy" {
				// Reauthorization must never inherit a previous identity's balances.
				_ = os.Remove(filepath.Join(config.Dir(), "agy-quota-"+name+".json"))
			}
		}
		if err != nil {
			return err
		}
	default:
		return config.ErrAccount
	}
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if backend == "codex" {
		err = checkCodex(probe, name, home)
	} else {
		err = nativeAuth(probe, backend, name, false)
	}
	switch {
	case err == nil:
		state.Checked("ready")
	case errors.Is(err, errLogin):
		state.Checked("login_required")
	default:
		if state.Status != "login_required" || login {
			state.Checked("unchecked")
		}
	}
	if writeErr := config.WriteAccount(backend, name, state); writeErr != nil {
		return writeErr
	}
	if err == nil && action != "sync" {
		cfg, _ := config.Load(config.Path())
		if cfg != nil {
			for n, p := range cfg.Profiles {
				if p.BackendName() == backend && p.AccountID() == name && p.Unavailable != nil && strings.HasPrefix(p.Unavailable.Reason, "authentication failed:") {
					_ = config.MarkAvailable(config.Path(), n)
				}
			}
		}
	}
	return err
}

func nativeAuth(ctx context.Context, backend, name string, login bool) error {
	env, err := config.AccountEnv(os.Environ(), backend, name)
	if err != nil {
		return err
	}
	bin, args := "agy", []string{"login", "--status"}
	if login {
		args = []string{"login"}
	}
	if backend == "claude" {
		bin, err = worker.ClaudeExecutable()
		if err != nil {
			return errCheck
		}
		args = []string{"auth", "status", "--json"}
		if login {
			args = []string{"auth", "login", "--claudeai"}
		}
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.Dir, err = config.AccountHome(backend, name, false)
	if err != nil {
		return err
	}
	cmd.WaitDelay = time.Second
	// The provider owns its browser flow. No login output or tokens reach App logs.
	if login {
		if cmd.Run() != nil {
			return errors.New("native sign-in did not complete")
		}
		return nil
	}
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return errCheck
	}
	if backend == "claude" {
		var result struct {
			LoggedIn *bool `json:"loggedIn"`
		}
		if json.Unmarshal(out, &result) != nil || result.LoggedIn == nil {
			return errCheck
		}
		if !*result.LoggedIn {
			return errLogin
		}
	} else if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 {
		return errLogin
	}
	if err != nil {
		return errCheck
	}
	return nil
}

// Stage a fresh OAuth grant. Never write through, delete or copy the old link target.
func loginCodex(ctx context.Context, home string) error {
	stage, err := os.MkdirTemp(filepath.Dir(home), ".login-")
	if err != nil {
		return config.ErrAccount
	}
	defer os.RemoveAll(stage)
	const fileStore = "cli_auth_credentials_store = \"file\"\n"
	if os.WriteFile(filepath.Join(stage, "config.toml"), []byte(fileStore), 0600) != nil {
		return config.ErrAccount
	}
	bin := os.Getenv("OFFLOAD_CODEX")
	if bin == "" {
		bin = "codex"
	}
	cmd := exec.CommandContext(ctx, bin, "login")
	cmd.Env = managedCodexEnv(os.Environ(), stage)
	cmd.Dir = stage
	cmd.WaitDelay = time.Second
	if cmd.Run() != nil {
		return errors.New("Codex sign-in did not complete")
	}
	incoming := filepath.Join(stage, "auth.json")
	st, err := os.Lstat(incoming)
	if err != nil || !st.Mode().IsRegular() || os.Chmod(incoming, 0600) != nil {
		return errLogin
	}
	_, id, err := config.ResolveOAuthFile(incoming)
	if err != nil {
		return errLogin
	}
	dest := filepath.Join(home, "auth.json")
	if st, err := os.Lstat(dest); err == nil {
		_, old, resolveErr := config.ResolveOAuthFile(dest)
		if resolveErr == nil && id != old {
			return errors.New("different Codex identity; add a new account instead")
		}
		if resolveErr != nil {
			if _, statErr := os.Stat(dest); st.Mode()&os.ModeSymlink == 0 || !os.IsNotExist(statErr) {
				return errors.New("cannot verify current account identity")
			}
		}
	} else if !os.IsNotExist(err) {
		return config.ErrAccount
	}
	cfg := filepath.Join(home, "config.toml")
	if st, err := os.Lstat(cfg); os.IsNotExist(err) {
		if os.Rename(filepath.Join(stage, "config.toml"), cfg) != nil {
			return config.ErrAccount
		}
	} else if err != nil || !st.Mode().IsRegular() {
		return config.ErrAccount
	}
	if os.Rename(incoming, dest) != nil {
		return config.ErrAccount
	}
	return nil
}

// A failed native login affects every model of this account. Never turn a
// provider error into a new browser session or overwrite a newer sign-in.
func noteAuthFailure(p config.Profile, started time.Time) bool {
	backend, name := p.BackendName(), p.AccountID()
	if name == "" {
		return false
	}
	release, err := config.LockAccount(backend, name, true)
	if err != nil {
		return false
	}
	defer release()
	state := config.ReadAccount(backend, name)
	if checked, parseErr := time.Parse(time.RFC3339, state.CheckedAt); parseErr == nil && checked.After(started) {
		return false
	}
	if state.Status == "linked" || state.Status == "broken" || state.Disabled {
		return false
	}
	state.Checked("login_required")
	return config.WriteAccount(backend, name, state) == nil
}
