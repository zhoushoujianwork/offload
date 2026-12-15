package quota

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhoushoujianwork/offload/internal/worker"
)

func TestDynamicMembershipAndReset(t *testing.T) {
	now := time.Now().UTC()
	zero, half := 0.0, 0.5
	early, late := now.Add(time.Hour), now.Add(8*time.Hour)
	groups := []nativeGroup{
		{Group: Group{"First", []Bucket{{"x", "short", &zero, early}, {"y", "season", &zero, late}}}, Description: "Included: Alpha One, Alpha Two"},
		{Group: Group{"Second", []Bucket{{"z", "odd", &half, early}}}, Description: "Included: Alpha Two, Alpha Three"},
		{Group: Group{"New", []Bucket{{"four", "custom", &half, late}}}, ModelIDs: []string{"new-model"}},
	}
	s := match(groups, []worker.ModelChoice{{ID: "1", Name: "Alpha One"}, {ID: "2", Name: "Alpha Two"}, {ID: "3", Name: "Alpha Three"}}, "3")
	s.Updated = now
	q := s.For("1", now)
	if q.Status != "exhausted" || q.RetryAt == nil || !q.RetryAt.Equal(late) {
		t.Fatal(q)
	}
	for _, id := range []string{"2", "unknown"} {
		if q := s.For(id, now); q.Status != "unknown" {
			t.Fatal(q)
		}
	}
	for _, id := range []string{"", "new-model"} {
		if q := s.For(id, now); q.Status != "available" || *q.Remaining != half {
			t.Fatal(q)
		}
	}
	if s.For("1", now.Add(MaxAge)).Status != "stale" {
		t.Fatal("stale zero blocked a model")
	}
	s.Groups[0].Buckets[0].Reset = now
	if s.For("1", now).Status != "stale" {
		t.Fatal("reset boundary")
	}
	if s.For("3", now).Status != "available" {
		t.Fatal("unrelated group expired")
	}
	s.Groups[0].Buckets[0].Reset = late
	s.Groups[0].Buckets[0].Remaining = nil
	if s.For("1", now).Status != "unknown" {
		t.Fatal("missing fraction treated as zero")
	}
}

func TestNativeRefresh(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("MARK", filepath.Join(dir, "calls"))
	const script = `#!/bin/sh
case "$1" in
usage)
 echo usage >> "$MARK"
 if [ "$FAIL" = yes ]; then exit 1; fi
 echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Example","description":"private: M","buckets":[{"id":"x","window":"quarter","remaining_fraction":0.25,"reset_time":"2099-12-01T00:00:00Z"}]}]}}}'
 ;;
acp)
 read -r frame
 echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
 read -r frame
 echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s","configOptions":[{"id":"model","currentValue":"m","options":[{"value":"m","name":"M"}]}]}}'
 ;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		s := Refresh(ctx, false)
		if q := s.For("", time.Now()); q.Status != "available" || q.Group != "Example" {
			t.Fatalf("%+v", s)
		}
	}
	calls, _ := os.ReadFile(os.Getenv("MARK"))
	if string(calls) != "usage\n" {
		t.Fatalf("redundant usage: %s", calls)
	}
	info, err := os.Stat(cachePath())
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("cache permissions", err)
	}
	raw, _ := os.ReadFile(cachePath())
	if strings.Contains(string(raw), "private") {
		t.Fatal("raw description persisted")
	}
	t.Setenv("FAIL", "yes")
	s := Refresh(ctx, true)
	if q := s.For("m", time.Now()); q.Status != "stale" || q.UpdatedAt == nil || q.Remaining != nil {
		t.Fatal(q)
	}
}
