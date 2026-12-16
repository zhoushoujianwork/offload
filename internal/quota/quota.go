// Package quota reads Antigravity's native account usage without sending a prompt.
// Legacy profiles (empty account) share the original cache; managed accounts are isolated per account.
package quota

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/slots"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

// MaxAge is how long a balance may influence routing. Older data is "stale" and never excludes a profile.
const MaxAge = 5 * time.Minute

// RefreshAhead is the age at which background readers renew a balance. It is one
// minute shorter than MaxAge, so a poll replaces the balance before routing
// treats it as stale. It never changes what counts as fresh.
const RefreshAhead = MaxAge - time.Minute

var safeAccountName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

type Bucket struct {
	ID        string    `json:"id"`
	Window    string    `json:"window"`
	Remaining *float64  `json:"remaining_fraction"`
	Reset     time.Time `json:"reset_time"`
}

type Group struct {
	Name    string   `json:"name"`
	Buckets []Bucket `json:"buckets"`
}

type Info struct {
	Group     string     `json:"group,omitempty"`
	Buckets   []Bucket   `json:"buckets,omitempty"`
	Status    string     `json:"status"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	RetryAt   *time.Time `json:"retry_at,omitempty"`
	Remaining *float64   `json:"remaining_fraction,omitempty"`
}

type Snapshot struct {
	Updated time.Time
	Attempt time.Time
	Default string
	Groups  []Group
	Models  map[string]int
	Failed  bool
}

func (s Snapshot) fresh(now time.Time) bool {
	return !s.Failed && !s.Updated.After(now) && now.Sub(s.Updated) < MaxAge
}

// refreshAgeDue reports whether a balance read at updated should be renewed.
// A missing or future timestamp is renewed too.
func refreshAgeDue(updated, now time.Time) bool {
	return updated.IsZero() || updated.After(now) || now.Sub(updated) >= RefreshAhead
}

// refreshDue is the early-renewal test for a snapshot that did not fail.
func (s Snapshot) refreshDue(now time.Time) bool {
	if refreshAgeDue(s.Updated, now) {
		return true
	}
	for _, g := range s.Groups {
		if g.resetDue(now) {
			return true
		}
	}
	return false
}

// RefreshDue reports whether a displayed balance should be renewed: it is
// missing, has no usable value, is stale, is older than RefreshAhead, or a window
// has passed its reset time. A nil Info means no balance has been read yet.
func (i *Info) RefreshDue(now time.Time) bool {
	if i == nil || i.UpdatedAt == nil || i.Status == "unknown" || i.Status == "stale" || refreshAgeDue(*i.UpdatedAt, now) {
		return true
	}
	for _, b := range i.Buckets {
		if !b.Reset.IsZero() && !b.Reset.After(now) {
			return true
		}
	}
	return false
}

func (g Group) resetDue(now time.Time) bool {
	for _, b := range g.Buckets {
		if !b.Reset.IsZero() && !b.Reset.After(now) {
			return true
		}
	}
	return false
}

// All windows must have capacity. A group becomes usable at the latest reset
// among its exhausted windows. Other groups may recover sooner.
func (s Snapshot) For(model string, now time.Time) Info {
	q := Info{Status: "unknown"}
	if !s.Updated.IsZero() {
		q.UpdatedAt = &s.Updated
	}
	if model == "" {
		model = s.Default
	}
	idx, ok := s.Models[model]
	if !ok || idx < 0 || idx >= len(s.Groups) {
		return q
	}
	g := s.Groups[idx]
	q.Group, q.Buckets = g.Name, g.Buckets
	if !s.fresh(now) || g.resetDue(now) {
		q.Status = "stale"
		return q
	}
	if len(g.Buckets) == 0 {
		return q
	}
	missing := false
	for _, b := range g.Buckets {
		if b.Remaining == nil || *b.Remaining < 0 || *b.Remaining > 1 {
			return Info{Status: "unknown", UpdatedAt: q.UpdatedAt}
		}
		if q.Remaining == nil || *b.Remaining < *q.Remaining {
			q.Remaining = b.Remaining
		}
		if *b.Remaining == 0 {
			if b.Reset.IsZero() {
				missing = true
			}
			if q.RetryAt == nil || b.Reset.After(*q.RetryAt) {
				q.RetryAt = &b.Reset
			}
		}
	}
	q.Status = "available"
	if *q.Remaining == 0 {
		q.Status = "exhausted"
	}
	if missing {
		q.RetryAt = nil
	}
	return q
}

type nativeGroup struct {
	Group
	Description string   `json:"description"`
	ModelIDs    []string `json:"model_ids"`
}

// AGY currently lists display names in a comma-separated group description.
// Use exact catalog matches only. Ambiguous membership stays unknown.
func match(groups []nativeGroup, choices []worker.ModelChoice, current string) Snapshot {
	s := Snapshot{Default: current, Models: map[string]int{}}
	for i, g := range groups {
		s.Groups = append(s.Groups, g.Group)
		names := map[string]bool{}
		_, list, ok := strings.Cut(g.Description, ":")
		if ok {
			for _, v := range strings.Split(list, ",") {
				names[strings.TrimSpace(v)] = true
			}
		}
		add := func(id string) {
			if id == "" {
				return
			}
			if prev, found := s.Models[id]; found && prev != i {
				s.Models[id] = -1
			} else {
				s.Models[id] = i
			}
		}
		for _, id := range g.ModelIDs {
			add(id)
		}
		for _, choice := range choices {
			if names[choice.Name] || names[choice.ID] {
				add(choice.ID)
			}
		}
	}
	return s
}

// A reply without one valid remaining fraction carries no balance. Treat it as a
// failed read so it cannot replace the last known balance.
func hasQuota(groups []nativeGroup) bool {
	for _, g := range groups {
		for _, b := range g.Buckets {
			if b.Remaining != nil && *b.Remaining >= 0 && *b.Remaining <= 1 {
				return true
			}
		}
	}
	return false
}

func query(ctx context.Context, account string) (Snapshot, error) {
	var reply struct {
		Status  string
		Command struct {
			Name string
			Data struct{ Groups []nativeGroup }
		}
	}
	cmd := exec.CommandContext(ctx, "agy", "usage", "--json")
	cmd.WaitDelay = time.Second
	if account != "" {
		if !safeAccountName.MatchString(account) || !config.AccountUsable("agy", account) {
			return Snapshot{}, config.ErrAccount
		}
		env, err := config.AccountEnv(os.Environ(), "agy", account)
		if err != nil {
			return Snapshot{}, err
		}
		cmd.Env = env
	}
	raw, err := cmd.Output()
	if err != nil || json.Unmarshal(raw, &reply) != nil || reply.Status != "SUCCESS" || reply.Command.Name != "usage" || len(reply.Command.Data.Groups) == 0 {
		return Snapshot{}, errors.New("AGY usage unavailable")
	}
	if !hasQuota(reply.Command.Data.Groups) {
		return Snapshot{}, errors.New("AGY usage has no valid quota")
	}
	dir, err := os.Getwd()
	if err != nil {
		return Snapshot{}, err
	}
	choices, current, _, err := worker.DiscoverModels(ctx, config.Profile{Backend: "agy", Account: account}, dir)
	if err != nil {
		return Snapshot{}, err
	}
	return match(reply.Command.Data.Groups, choices, current), nil
}

func cachePath() string { return filepath.Join(config.Dir(), "agy-quota.json") }

func cachePathFor(account string) (string, error) {
	if account == "" {
		return cachePath(), nil
	}
	if !safeAccountName.MatchString(account) {
		return "", errors.New("invalid AGY account name")
	}
	return filepath.Join(config.Dir(), "agy-quota-"+account+".json"), nil
}

func Cached() Snapshot { return CachedFor("") }

func CachedFor(account string) Snapshot {
	path, err := cachePathFor(account)
	if err != nil {
		return Snapshot{}
	}
	return readCache(path)
}

func readCache(path string) Snapshot {
	var s Snapshot
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &s) != nil {
		return Snapshot{}
	}
	return s
}

func saveTo(path string, s Snapshot) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".quota-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Refresh coalesces concurrent app and CLI refreshes for the legacy AGY account.
func Refresh(ctx context.Context, force bool) Snapshot {
	return RefreshFor(ctx, "", force)
}

// RefreshFor coalesces concurrent refreshes per AGY account. Empty account uses the
// legacy cache path and inherited environment. Disabled or unusable managed accounts
// are never invoked. Refresh once a balance expires or a window resets. Keep the previous snapshot on
// failure, on a reply without a valid balance, and while an account action holds the
// account lock, for display only. Never exclude profiles on stale data.
func RefreshFor(ctx context.Context, account string, force bool) Snapshot {
	return refreshFor(ctx, account, force, false)
}

// SyncFor renews before the routing deadline without slowing down normal caller selection.
func SyncFor(ctx context.Context, account string) Snapshot {
	return refreshFor(ctx, account, false, true)
}

func refreshFor(ctx context.Context, account string, force, background bool) Snapshot {
	path, err := cachePathFor(account)
	if err != nil {
		return Snapshot{}
	}
	if account != "" && !config.AccountUsable("agy", account) {
		return Snapshot{}
	}
	s := readCache(path)
	start := time.Now()
	due := func() bool {
		if s.Attempt.After(start) && s.Attempt.Before(time.Now()) {
			return false
		}
		if force {
			return true
		}
		if s.Failed {
			return start.Sub(s.Attempt) >= 30*time.Second
		}
		if background {
			return s.refreshDue(start)
		}
		if !s.fresh(start) {
			return true
		}
		for _, g := range s.Groups {
			if g.resetDue(start) {
				return true
			}
		}
		return false
	}
	if !due() || config.CheckEnabled() != nil {
		return s
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		lock, busy, err := slots.LockFile(path + ".lock")
		if err != nil {
			return s
		}
		if !busy {
			defer lock.Release()
			if account != "" {
				release, lockErr := config.LockAccount("agy", account, false)
				if lockErr != nil {
					s.Failed = true
					return s
				}
				defer release()
			}
			if account != "" && !config.AccountUsable("agy", account) {
				return Snapshot{}
			}
			s = readCache(path)
			if !due() {
				return s
			}
			break
		}
		select {
		case <-ctx.Done():
			return readCache(path)
		case <-time.After(150 * time.Millisecond):
		}
	}
	next, err := query(ctx, account)
	now := time.Now().UTC().Truncate(time.Second)
	if err == nil {
		s = next
		s.Updated = now
	}
	s.Failed = err != nil
	s.Attempt = time.Now().UTC()
	if saveTo(path, s) != nil {
		s.Failed = true
	}
	return s
}
