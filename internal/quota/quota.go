// Package quota reads Antigravity's native account usage without sending a prompt.
// A single native login is shared by all AGY profiles, including aliases.
package quota

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/slots"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

const MaxAge = 5 * time.Minute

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

func query(ctx context.Context) (Snapshot, error) {
	var reply struct {
		Status  string
		Command struct {
			Name string
			Data struct{ Groups []nativeGroup }
		}
	}
	cmd := exec.CommandContext(ctx, "agy", "usage", "--json")
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	if err != nil || json.Unmarshal(raw, &reply) != nil || reply.Status != "SUCCESS" || reply.Command.Name != "usage" || len(reply.Command.Data.Groups) == 0 {
		return Snapshot{}, errors.New("AGY usage unavailable")
	}
	dir, err := os.Getwd()
	if err != nil {
		return Snapshot{}, err
	}
	choices, current, _, err := worker.DiscoverModels(ctx, config.Profile{Backend: "agy"}, dir)
	if err != nil {
		return Snapshot{}, err
	}
	return match(reply.Command.Data.Groups, choices, current), nil
}

func cachePath() string { return filepath.Join(config.Dir(), "agy-quota.json") }

func Cached() Snapshot {
	var s Snapshot
	raw, err := os.ReadFile(cachePath())
	if err != nil || json.Unmarshal(raw, &s) != nil {
		return Snapshot{}
	}
	return s
}

func save(s Snapshot) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(config.Dir(), ".quota-*")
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
	return os.Rename(f.Name(), cachePath())
}

// Refresh coalesces concurrent app and CLI refreshes. Keep the previous
// snapshot on failure for display only. Never exclude profiles on stale data.
func Refresh(ctx context.Context, force bool) Snapshot {
	s := Cached()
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
		lock, busy, err := slots.LockFile(cachePath() + ".lock")
		if err != nil {
			return s
		}
		if !busy {
			defer lock.Release()
			s = Cached()
			if !due() {
				return s
			}
			break
		}
		select {
		case <-ctx.Done():
			return Cached()
		case <-time.After(150 * time.Millisecond):
		}
	}
	next, err := query(ctx)
	now := time.Now().UTC().Truncate(time.Second)
	if err == nil {
		s = next
		s.Updated = now
	}
	s.Failed = err != nil
	s.Attempt = time.Now().UTC()
	if save(s) != nil {
		s.Failed = true
	}
	return s
}
