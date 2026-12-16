package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/quota"
)

// Each attempt owns its run ID, transcript and admission slot. Retain only
// untried names, never credentials or an implicit cross-provider fallback.
type candidateRoute struct {
	initialized, retry bool
	task               string
	remaining          []string
	deadline           time.Time
	exhausted          bool
	earliest           *time.Time
}

func (r *candidateRoute) next(ctx context.Context, cfg *config.Config, caller, prefer string) (string, error) {
	names := cfg.Candidates(caller)
	if !r.initialized {
		if len(names) == 1 && prefer == "" && cfg.Profiles[names[0]].BackendName() != "agy" && cfg.Profiles[names[0]].AccountID() == "" {
			return names[0], nil
		}
		for _, ref := range names {
			name, p, err := cfg.ResolveForRun(ref)
			if err != nil && p.AccountDisabled() {
				continue
			}
			if err != nil {
				return "", fmt.Errorf("default profile for --caller %s: %w", caller, err)
			}
			if p.Available() && !slices.Contains(r.remaining, name) {
				r.remaining = append(r.remaining, name)
			}
		}
		if prefer != "" {
			i := slices.Index(r.remaining, prefer)
			if i < 0 {
				return "", errors.New("--prefer must name an available caller candidate")
			}
			r.remaining = append([]string{prefer}, slices.Delete(r.remaining, i, i+1)...)
		} else {
			r.prioritizeVerified(cfg)
		}
		r.initialized = true
		r.filter(cfg, r.refresh(ctx, cfg, nil))
	}
	if len(r.remaining) == 0 && r.exhausted {
		return "", r.quotaError()
	}
	if len(r.remaining) == 0 {
		return "", errors.New("no available caller candidates")
	}
	name := r.remaining[0]
	r.remaining = r.remaining[1:]
	p, exists := cfg.Profiles[name]
	if !exists || !p.Available() || !slices.ContainsFunc(names, func(ref string) bool { return ref == name || slices.Contains(p.Aliases, ref) }) {
		return "", errors.New("caller candidates changed during selection")
	}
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
		r.exhausted = true
		if q.RetryAt != nil && (r.earliest == nil || q.RetryAt.Before(*r.earliest)) {
			r.earliest = q.RetryAt
		}
		return true
	})
}

func printCandidates(caller string, out, stderr io.Writer) int {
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
	err = json.NewEncoder(out).Encode(struct {
		Caller     string         `json:"caller"`
		Mapped     bool           `json:"mapped"`
		Candidates []profileEntry `json:"candidates"`
	}{caller, mapped, entries})
	if err != nil {
		return fail(stderr, err)
	}
	return 0
}
