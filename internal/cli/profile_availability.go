package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/slots"
	"github.com/zhoushoujianwork/offload/pkg/execution"
)

const profileTestTask = "Reply with the single word OK."

var errProfileTestBusy = errors.New("a test for this profile is already running")

// probeOutcome is the result of one minimal real model call.
type probeOutcome struct {
	ObservedModel string
	OK            bool
	ErrorKind     string
	Message       string
}

// probeProfile is replaced in tests. The default makes one real, minimal model call.
var probeProfile = func(ctx context.Context, path, name string) probeOutcome {
	saved, err := config.Load(path)
	if err != nil {
		return probeOutcome{ErrorKind: "configuration", Message: err.Error()}
	}
	canonical, p, err := saved.Resolve(name)
	if err != nil {
		return probeOutcome{ErrorKind: "configuration", Message: err.Error()}
	}
	return probeSelected(ctx, saved, canonical, p)
}

func probeSelected(ctx context.Context, saved *config.Config, canonical string, p config.Profile) probeOutcome {
	// A diagnostic probe deliberately ignores Disabled in memory. The saved switch is untouched.
	cfg := execution.Config{ProfileName: canonical, Profile: execution.Profile{
		Backend: p.Backend, BaseURL: p.BaseURL, Model: p.Model, ReasoningEffort: p.ReasoningEffort,
		ServiceTier: p.ServiceTier, Account: p.Account, CodexAccount: p.CodexAccount, IdleTimeout: p.IdleTimeout,
		Endpoint: p.Endpoint, AuthMode: p.AuthMode, TokenCmd: p.TokenCmd, Token: p.Token}, Limits: execution.Limits{
		MaxWorkers: saved.Limits.MaxWorkers, GoMaxProcs: saved.Limits.GoMaxProcs, GoParallelism: saved.Limits.GoParallelism}}
	client, err := execution.New(cfg)
	if err != nil {
		return probeOutcome{ErrorKind: "configuration", Message: err.Error()}
	}
	dir, err := os.MkdirTemp("", "offload-profile-test-")
	if err != nil {
		return probeOutcome{ErrorKind: "configuration", Message: err.Error()}
	}
	defer os.RemoveAll(dir)
	timeout := 2 * time.Minute
	res, err := client.Run(ctx, execution.Request{Task: profileTestTask, Directory: dir, Timeout: &timeout})
	if err != nil && res.Status == "" {
		return probeOutcome{ErrorKind: res.ErrorKind, Message: err.Error()}
	}
	if res.Status == "ok" {
		return probeOutcome{OK: true, ObservedModel: res.ObservedModel}
	}
	return probeOutcome{ErrorKind: res.ErrorKind, Message: res.Error}
}

// recordRunFailure marks a profile unavailable after a run failed for a reason that does not
// recover by itself. Transient failures and successful runs leave the state unchanged.
func recordRunFailure(path, profile, errorKind, message string) {
	if profile == "" {
		return
	}
	if errorKind == "quota_exhausted" {
		// Only AGY has native subscription windows. Gateway recovery uses the normal recheck.
		if cfg, err := config.Load(path); err == nil {
			if p, ok := cfg.Profiles[profile]; ok && isThirdPartyClaudeGateway(p) {
				_ = config.SetUnavailable(path, profile, "quota exhausted", time.Now())
			}
		}
		return
	}
	if permanent, category := config.ClassifyFailure(errorKind, message); permanent {
		_ = config.SetUnavailable(path, profile, config.FailureReason(category, message), time.Now())
	}
}

// retestProfile runs one probe and updates the stored state. Success restores the profile; a
// failure keeps an unavailable profile unavailable with the new reason and time, and marks an
// available one unavailable only for unrecoverable errors.
func retestProfile(ctx context.Context, path, name string) (probeOutcome, error) {
	// The probe is a real model call. Refuse before any lock, probe or availability write.
	if err := config.CheckEnabledAt(path); err != nil {
		return probeOutcome{}, err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return probeOutcome{}, errConfigUnreadable
	}
	canonical, p, err := cfg.Resolve(name)
	if err != nil {
		return probeOutcome{}, errors.New("unknown profile")
	}
	lock, err := lockProfileTest(path, canonical)
	if err != nil {
		return probeOutcome{}, err
	}
	defer lock.Release()
	// The switch may have been turned off while waiting for the lock.
	if err := config.CheckEnabledAt(path); err != nil {
		return probeOutcome{}, err
	}
	// Reload after acquiring the lock so the recorded fingerprint matches the probed config.
	cfg, err = config.Load(path)
	if err != nil {
		return probeOutcome{}, errConfigUnreadable
	}
	canonical, p, err = cfg.Resolve(canonical)
	if err != nil {
		return probeOutcome{}, errors.New("unknown profile")
	}
	if !p.AccountAvailable() {
		return probeOutcome{}, config.ErrAccount
	}
	probeStarted := time.Now()
	beforeFP := profileFingerprint(canonical, p)
	out := probeProfile(ctx, path, canonical)
	// A refusal by the worker is not a probe result: keep the stored availability and reason as they are.
	if out.ErrorKind == config.DisabledErrorKind {
		return probeOutcome{}, config.ErrDisabled
	}
	switch {
	case out.ErrorKind == "canceled" || ctx.Err() != nil:
		return probeOutcome{ErrorKind: "canceled", Message: "profile test canceled"}, nil
	case out.ErrorKind == "quota_exhausted" && isThirdPartyClaudeGateway(p):
		return out, config.SetUnavailable(path, canonical, "quota exhausted", time.Now())
	case out.OK:
		return out, recordRetestSuccess(path, canonical, p, beforeFP, time.Now())
	}
	permanent, category := config.ClassifyFailure(out.ErrorKind, out.Message)
	if category == "authentication failed" && noteAuthFailure(p, probeStarted) {
		return out, nil
	}
	if permanent || p.Unavailable != nil {
		if category == "" {
			category = "test failed"
		}
		return out, config.SetUnavailable(path, canonical, config.FailureReason(category, out.Message), time.Now())
	}
	return out, nil
}

func lockProfileTest(path, name string) (*slots.SessionLock, error) {
	sum := sha256.Sum256([]byte(path + "\x00" + name))
	dir := filepath.Join(slots.Dir(), "profile-tests")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock, busy, err := slots.LockFile(filepath.Join(dir, hex.EncodeToString(sum[:8])+".lock"))
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, errProfileTestBusy
	}
	return lock, nil
}

// cmdProfileTest handles `offload profile test <name>`.
func cmdProfileTest(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		return fail(stderr, errors.New("usage: offload profile test <profile>"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	out, err := retestProfile(ctx, config.Path(), args[0])
	if err != nil {
		if errors.Is(err, config.ErrDisabled) {
			fmt.Fprintf(stdout, "profile test not run: error_kind=%s\n", config.DisabledErrorKind)
		}
		return fail(stderr, err)
	}
	if out.OK {
		fmt.Fprintf(stdout, "profile %s is available\n", args[0])
		return 0
	}
	fmt.Fprintf(stdout, "profile test failed: %s\n", config.SanitizeReason(out.Message))
	return 1
}
