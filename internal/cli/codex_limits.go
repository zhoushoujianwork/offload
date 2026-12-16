package cli

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/quota"
	"github.com/zhoushoujianwork/offload/internal/worker"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func checkCodex(ctx context.Context, name, home string) error {
	windows, err := worker.ReadCodexLimits(ctx, name)
	if errors.Is(err, worker.ErrSignIn) {
		return errLogin
	}
	if err != nil {
		return errCheck
	}
	group := quota.Group{Name: "Codex"}
	for i, w := range windows {
		if w.Used == nil || *w.Used < 0 || *w.Used > 100 || w.Minutes <= 0 || w.Reset <= 0 {
			continue
		}
		remaining := 1 - *w.Used/100
		label := strconv.Itoa(w.Minutes) + "m"
		if w.Minutes%60 == 0 {
			label = strconv.Itoa(w.Minutes/60) + "h"
		}
		if w.Minutes%1440 == 0 {
			label = strconv.Itoa(w.Minutes/1440) + "d"
		}
		group.Buckets = append(group.Buckets, quota.Bucket{ID: "codex-" + strconv.Itoa(i), Window: label, Remaining: &remaining, Reset: time.Unix(w.Reset, 0).UTC()})
	}
	if len(group.Buckets) == 0 {
		// A reply without a valid window carries no balance. Keep the previous one.
		return errCheck
	}
	snapshot := quota.Snapshot{Updated: time.Now().UTC(), Groups: []quota.Group{group}, Models: map[string]int{"codex": 0}}
	f, err := os.CreateTemp(home, ".limits-")
	if err != nil {
		return errCheck
	}
	defer os.Remove(f.Name())
	encErr := json.NewEncoder(f).Encode(snapshot)
	if f.Close() != nil || encErr != nil || os.Rename(f.Name(), filepath.Join(home, ".offload-quota.json")) != nil {
		return errCheck
	}
	return nil
}
func codexQuota(name string) *quota.Info {
	home, err := config.AccountHome("codex", name, false)
	if err != nil {
		return nil
	}
	path := filepath.Join(home, ".offload-quota.json")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 16384 {
		return nil
	}
	var s quota.Snapshot
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &s) != nil {
		return nil
	}
	q := s.For("codex", time.Now())
	return &q
}

// Transient check failures keep the last windows for display only.
func displayedCodexQuota(name, status string) *quota.Info {
	if status != "ready" && status != "unchecked" {
		return nil
	}
	q := codexQuota(name)
	if q != nil && status == "unchecked" {
		q.Status = "stale"
		q.Remaining = nil
		q.RetryAt = nil
	}
	return q
}
