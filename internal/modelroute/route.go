// Package modelroute applies the same eligibility and retry rules to model
// selections made through the CLI and SDK.
package modelroute

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/modelpool"
	"github.com/zhoushoujianwork/offload/internal/quota"
)

var ErrExhausted = errors.New("all eligible accounts for the selected model have exhausted their quota")

type Requirements struct {
	ForceBackend     string
	ToolRestrictions bool
	CodexSandbox     bool
	Supports         func(config.Profile) bool
}

// Select excludes paused, unhealthy, incompatible and exhausted accounts. It
// ranks observed quota first, using the catalog order on ties and unknowns.
func Select(offers []modelpool.Offer, need Requirements, now time.Time) ([]modelpool.Offer, error) {
	type candidate struct {
		offer     modelpool.Offer
		remaining *float64
	}
	var candidates []candidate
	var earliest *time.Time
	exhausted := false
	for _, offer := range offers {
		p := offer.Provider.Profile
		if !p.ValidBackend() || offer.Provider.Disabled || !p.Available() ||
			need.ForceBackend != "" && p.BackendName() != need.ForceBackend ||
			need.CodexSandbox && p.BackendName() != "codex" ||
			need.ToolRestrictions && !p.SupportsToolRestrictions() ||
			need.Supports != nil && !need.Supports(p) {
			continue
		}
		q := quota.ForProfile(p, offer.RawModelID, now)
		holdUntil := quota.ModelRetryAt(offer.Provider.ID, offer.RawModelID, p, now)
		if q.Status == "exhausted" || !holdUntil.IsZero() {
			exhausted = true
			retryAt := holdUntil
			if q.RetryAt != nil && q.RetryAt.After(retryAt) {
				retryAt = *q.RetryAt
			}
			if !retryAt.IsZero() && (earliest == nil || retryAt.Before(*earliest)) {
				earliest = &retryAt
			}
			continue
		}
		if q.Status != "available" {
			q.Remaining = nil
		}
		candidates = append(candidates, candidate{offer: offer, remaining: q.Remaining})
	}
	if len(candidates) == 0 {
		if earliest != nil {
			return nil, fmt.Errorf("%w; earliest retry %s", ErrExhausted, earliest.Format(time.RFC3339))
		}
		if exhausted {
			return nil, ErrExhausted
		}
		return nil, errors.New("no available account for the selected model meets the execution requirements")
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i].remaining, candidates[j].remaining
		return left != nil && (right == nil || *left > *right)
	})
	out := make([]modelpool.Offer, 0, len(candidates))
	for _, item := range candidates {
		out = append(out, item.offer)
	}
	return out, nil
}

func NoteResult(offer modelpool.Offer, rec history.Record, now time.Time) {
	if rec.ErrorKind == "quota_exhausted" {
		quota.NoteModelQuota(offer.Provider.ID, offer.RawModelID, offer.Provider.Profile, now)
	}
}

// RetryReason reports a safe startup rejection. The caller must also exclude
// continuations, observer failures and any independently observed tool calls.
func RetryReason(rec history.Record) (string, bool) {
	if rec.Status != "error" || rec.Cleanup != "" || rec.StopReason != "" || rec.Turns != 0 || rec.Salvaged {
		return "", false
	}
	switch rec.ErrorKind {
	case "launch":
		if rec.Session == "" {
			return "account startup failed", true
		}
	case "quota_exhausted":
		return "account quota exhausted", true
	}
	return "", false
}
