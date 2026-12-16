package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/quota"
)

// Each attempt owns its run ID, transcript and admission slot. Retain only
// untried names, never credentials or an implicit cross-provider fallback.
type candidateRoute struct {
	from, reason       string
	switches           []history.ProfileSwitch
	initialized, retry bool
	task               string
	remaining          []string
	deadline           time.Time
	exhausted          bool
	earliest           *time.Time
}

func (r *candidateRoute) next(ctx context.Context, cfg *config.Config, caller, prefer string) (string, error) {
	names := cfg.Candidates(caller)
	reserves := managedReserves(cfg, caller)
	if !r.initialized {
		// A discovered reserve is only eligible after the configured pool.
		// Keep the original primary in the notice even if the agent already
		// chose a reserve from the refreshed candidate list.
		if slices.Contains(reserves, prefer) {
			prefer = ""
		}
		r.from = firstNonEmpty(prefer, names[0])
		matched := false
		for _, ref := range names {
			name, p, err := cfg.ResolveForRun(ref)
			if ref == r.from || name == r.from {
				matched = true
				r.from = name
				switch {
				case p.Disabled:
					r.reason = "profile disabled"
				case !p.AccountAvailable():
					r.reason = "account unavailable"
				case !p.Available():
					r.reason = "profile unavailable"
				}
			}
			if err != nil {
				if (len(names) > 1 || len(reserves) > 0) && (p.Disabled || p.AccountDisabled()) {
					continue
				}
				return "", fmt.Errorf("default profile for --caller %s: %w", caller, err)
			}
			if p.Available() && !slices.Contains(r.remaining, name) {
				r.remaining = append(r.remaining, name)
			}
		}
		if prefer != "" && !matched {
			return "", errors.New("--prefer must name a configured caller candidate")
		}
		if i := slices.Index(r.remaining, r.from); prefer != "" && i >= 0 {
			r.remaining = append([]string{r.from}, slices.Delete(r.remaining, i, i+1)...)
		} else {
			r.prioritizeVerified(cfg)
		}
		r.initialized = true
		r.filter(cfg, r.refresh(ctx, cfg, nil))
		r.remaining = append(r.remaining, reserves...)
	}
	names = append(names, reserves...)
	if len(r.remaining) == 0 && r.exhausted {
		return "", r.quotaError()
	}
	if len(r.remaining) == 0 {
		return "", fmt.Errorf("no available caller candidates for --caller %s (requested %s)", caller, r.from)
	}
	name := r.remaining[0]
	r.remaining = r.remaining[1:]
	p, exists := cfg.Profiles[name]
	if !exists || !p.Available() || !slices.ContainsFunc(names, func(ref string) bool { return ref == name || slices.Contains(p.Aliases, ref) }) {
		return "", errors.New("caller candidates changed during selection")
	}
	if r.from != "" && r.from != name {
		r.switches = append(r.switches, history.ProfileSwitch{From: r.from, To: name, Reason: firstNonEmpty(r.reason, "verified candidate preferred")})
	}
	r.from, r.reason = "", ""
	return name, nil
}

var errExhausted = errors.New("all available caller candidates have exhausted their quota")

func (r *candidateRoute) quotaError() error {
	if r.earliest != nil {
		return fmt.Errorf("%w; earliest known reset %s", errExhausted, r.earliest.Local().Format(time.RFC3339))
	}
	return errExhausted
}

func (r *candidateRoute) prioritizeVerified(cfg *config.Config) {
	if len(r.remaining) < 2 {
		return
	}
	var preferred, unverified []string
	for _, name := range r.remaining {
		if isUnverifiedThirdPartyGateway(name, cfg.Profiles[name]) {
			unverified = append(unverified, name)
		} else {
			preferred = append(preferred, name)
		}
	}
	if len(preferred) == 0 || len(unverified) == 0 {
		return
	}
	r.remaining = append(preferred, unverified...)
}

func (r *candidateRoute) refresh(ctx context.Context, cfg *config.Config, snaps map[string]quota.Snapshot) map[string]quota.Snapshot {
	if snaps == nil {
		snaps = map[string]quota.Snapshot{}
	}
	for _, name := range r.remaining {
		p := cfg.Profiles[name]
		if p.BackendName() != "agy" {
			continue
		}
		if _, seen := snaps[p.Account]; seen {
			continue
		}
		if p.Account != "" && !config.AccountUsable("agy", p.Account) {
			continue
		}
		snaps[p.Account] = quota.RefreshFor(ctx, p.Account, false)
	}
	return snaps
}

func (r *candidateRoute) filter(cfg *config.Config, snaps map[string]quota.Snapshot) {
	now := time.Now()
	r.remaining = slices.DeleteFunc(r.remaining, func(name string) bool {
		p := cfg.Profiles[name]
		var q quota.Info
		if p.CodexAccount != "" && config.ReadAccount("codex", p.CodexAccount).Status == "ready" {
			info := codexQuota(p.CodexAccount)
			if info == nil {
				return false
			}
			q = *info
		} else if p.BackendName() == "agy" {
			data, ok := snaps[p.Account]
			if !ok {
				return false
			}
			q = data.For(p.Model, now)
		} else {
			return false
		}
		if q.Status != "exhausted" {
			return false
		}
		if name == r.from {
			r.reason = "quota exhausted"
		}
		r.exhausted = true
		if q.RetryAt != nil && (r.earliest == nil || q.RetryAt.Before(*r.earliest)) {
			r.earliest = q.RetryAt
		}
		return true
	})
}

func printCandidates(cfg *config.Config, caller string, out, stderr io.Writer) int {
	snap, err := buildProfileSnapshot(config.Path())
	if err != nil {
		return fail(stderr, err)
	}
	primary, mapped := snap.CallerDefaults[caller]
	if !mapped {
		primary = snap.Active
	}
	entries := []profileEntry{}
	for _, name := range append([]string{primary}, snap.CallerFallbacks[caller]...) {
		for _, entry := range snap.Profiles {
			if entry.Name == name {
				entries = append(entries, entry)
				break
			}
		}
	}
	subset := profileSnapshot{Profiles: entries}
	subset.refreshQuota(false)
	for i, p := range entries {
		if p.Quota != nil && p.Quota.Status == "exhausted" {
			entries[i].Available = false
		}
	}
	if mapped && !slices.ContainsFunc(entries, func(e profileEntry) bool { return e.Available }) {
		for _, name := range managedReserves(cfg, caller) {
			for _, entry := range snap.Profiles {
				if entry.Name == name && entry.Available && entry.Quota != nil && entry.Quota.Status == "available" {
					entries = append(entries, entry)
					break
				}
			}
		}
	}
	err = json.NewEncoder(out).Encode(struct {
		ManagedCodexFallback bool           `json:"managed_codex_fallback,omitempty"`
		Caller               string         `json:"caller"`
		Mapped               bool           `json:"mapped"`
		Candidates           []profileEntry `json:"candidates"`
	}{cfg.CallerCodexFallback[caller], caller, mapped, entries})
	if err != nil {
		return fail(stderr, err)
	}
	return 0
}

// Only trusted, fresh account balances qualify. A second profile using
// the same login cannot provide a second quota pool.
func managedReserves(cfg *config.Config, caller string) []string {
	if !cfg.CallerCodexFallback[caller] || cfg.CallerDefaults[caller] == "" {
		return nil
	}
	seen := map[string]bool{}
	for _, ref := range cfg.Candidates(caller) {
		_, p, _ := cfg.Resolve(ref)
		if p.BackendName() == "codex" {
			seen[p.CodexAccount] = true
		}
	}
	balances := map[string]float64{}
	var names []string
	for name, p := range cfg.Profiles {
		if p.BackendName() != "codex" || p.CodexAccount == "" || seen[p.CodexAccount] || !p.Available() {
			continue
		}
		if _, _, err := cfg.ResolveForRun(name); err != nil {
			continue
		}
		if config.ReadAccount("codex", p.CodexAccount).Status != "ready" {
			continue
		}
		q := codexQuota(p.CodexAccount)
		if q == nil || q.Status != "available" || q.Remaining == nil || *q.Remaining <= 0 {
			continue
		}
		balances[name] = *q.Remaining
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		if order := cmp.Compare(balances[b], balances[a]); order != 0 {
			return order
		}
		return cmp.Compare(a, b)
	})
	return slices.DeleteFunc(names, func(name string) bool {
		account := cfg.Profiles[name].CodexAccount
		if seen[account] {
			return true
		}
		seen[account] = true
		return false
	})
}
