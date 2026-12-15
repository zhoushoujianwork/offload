package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
)

// Each attempt owns its run ID, transcript and admission slot. Retain only
// untried names, never credentials or an implicit cross-provider fallback.
type candidateRoute struct {
	initialized, retry bool
	task               string
	remaining          []string
	deadline           time.Time
}

func (r *candidateRoute) next(cfg *config.Config, caller, prefer string) (string, error) {
	names := cfg.Candidates(caller)
	if !r.initialized {
		if len(names) == 1 && prefer == "" {
			return names[0], nil
		}
		for _, ref := range names {
			name, p, err := cfg.ResolveForRun(ref)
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
		}
		r.initialized = true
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
