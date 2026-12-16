package quota

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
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

func TestAccountQuotaIsolationAndValidation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	mark := filepath.Join(dir, "calls")
	t.Setenv("MARK", mark)

	acctA, err := config.AccountHome("agy", "acct-a", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteAccount("agy", "acct-a", config.AccountState{Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	acctB, err := config.AccountHome("agy", "acct-b", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteAccount("agy", "acct-b", config.AccountState{Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if _, err := config.AccountHome("agy", "disabled-acct", true); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteAccount("agy", "disabled-acct", config.AccountState{Status: "ready", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := config.AccountHome("agy", "broken-acct", true); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteAccount("agy", "broken-acct", config.AccountState{Status: "sign_in_required"}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ACCT_A_HOME", acctA)
	t.Setenv("ACCT_B_HOME", acctB)

	const script = `#!/bin/sh
case "$1" in
usage)
 echo "usage:$HOME" >> "$MARK"
 if [ "$HOME" = "$ACCT_A_HOME" ]; then
  echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"GroupA","description":"Included: Shared","buckets":[{"id":"a","window":"day","remaining_fraction":0,"reset_time":"2099-02-01T00:00:00Z"}]}]}}}'
 elif [ "$HOME" = "$ACCT_B_HOME" ]; then
  echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"GroupB","description":"Included: Shared","buckets":[{"id":"b","window":"day","remaining_fraction":0.75,"reset_time":"2099-03-01T00:00:00Z"}]}]}}}'
 else
  echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Legacy","description":"Included: Shared","buckets":[{"id":"l","window":"day","remaining_fraction":0.5,"reset_time":"2099-04-01T00:00:00Z"}]}]}}}'
 fi
 ;;
acp)
 echo "acp:$HOME" >> "$MARK"
 read -r frame
 echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
 read -r frame
 echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s","configOptions":[{"id":"model","currentValue":"shared","options":[{"value":"shared","name":"Shared"}]}]}}'
 ;;
esac`
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	// Refresh legacy, acct-a, acct-b independently and verify isolation.
	sLegacy := RefreshFor(ctx, "", false)
	sA := RefreshFor(ctx, "acct-a", false)
	sB := RefreshFor(ctx, "acct-b", false)
	now := time.Now()

	if q := sLegacy.For("shared", now); q.Status != "available" || q.Group != "Legacy" || q.Remaining == nil || *q.Remaining != 0.5 {
		t.Fatalf("legacy quota: %+v", q)
	}
	if q := sA.For("shared", now); q.Status != "exhausted" || q.Group != "GroupA" || q.Remaining == nil || *q.Remaining != 0 {
		t.Fatalf("acct-a quota: %+v", q)
	}
	if q := sB.For("shared", now); q.Status != "available" || q.Group != "GroupB" || q.Remaining == nil || *q.Remaining != 0.75 {
		t.Fatalf("acct-b quota: %+v", q)
	}

	// Second non-forced refreshes must hit each account's own cache without invoking agy.
	if q := RefreshFor(ctx, "acct-a", false).For("shared", now); q.Status != "exhausted" {
		t.Fatalf("cached acct-a: %+v", q)
	}
	if q := RefreshFor(ctx, "acct-b", false).For("shared", now); q.Status != "available" || *q.Remaining != 0.75 {
		t.Fatalf("cached acct-b: %+v", q)
	}
	if q := CachedFor("").For("shared", now); q.Group != "Legacy" {
		t.Fatalf("legacy cache overwritten: %+v", q)
	}
	if q := CachedFor("acct-a").For("shared", now); q.Group != "GroupA" {
		t.Fatalf("acct-a cache mismatch: %+v", q)
	}
	if q := CachedFor("acct-b").For("shared", now); q.Group != "GroupB" {
		t.Fatalf("acct-b cache mismatch: %+v", q)
	}

	// Verify distinct cache files and 0600 permissions, plus legacy path preserved.
	for _, acct := range []string{"", "acct-a", "acct-b"} {
		p, err := cachePathFor(acct)
		if err != nil {
			t.Fatalf("cachePathFor(%q): %v", acct, err)
		}
		if acct == "" && p != cachePath() {
			t.Fatalf("legacy path changed: %q vs %q", p, cachePath())
		}
		if acct != "" && p == cachePath() {
			t.Fatalf("managed account collided with legacy path: %q", p)
		}
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("cache %q perms: err=%v mode=%v", p, err, info)
		}
		if _, err := os.Stat(p + ".lock"); err != nil {
			t.Fatalf("expected per-account lock %q: %v", p+".lock", err)
		}
	}

	// Verify both usage and acp ran with each managed account's isolated HOME.
	callsBytes, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	calls := string(callsBytes)
	for _, want := range []string{"usage:" + acctA, "acp:" + acctA, "usage:" + acctB, "acp:" + acctB} {
		if strings.Count(calls, want) != 1 {
			t.Fatalf("expected exactly 1 %q in calls:\n%s", want, calls)
		}
	}

	// Disabled, unusable, unregistered, and invalid account names must never invoke agy.
	beforeCalls := calls
	for _, bad := range []string{
		"disabled-acct",
		"broken-acct",
		"missing-acct",
		"../escape",
		"a/b",
		"UPPER",
		"-bad",
		"a.b",
		"a_b",
		strings.Repeat("a", 33),
	} {
		if got := RefreshFor(ctx, bad, true); got.For("shared", now).Status != "unknown" {
			t.Fatalf("RefreshFor(%q) = %+v, want empty", bad, got)
		}
		if got := CachedFor(bad); got.For("shared", now).Status != "unknown" {
			t.Fatalf("CachedFor(%q) = %+v, want empty", bad, got)
		}
	}
	afterCallsBytes, _ := os.ReadFile(mark)
	if string(afterCallsBytes) != beforeCalls {
		t.Fatalf("disabled/unusable/invalid accounts invoked agy:\n%s", string(afterCallsBytes))
	}
}

const agyScript = `#!/bin/sh
case "$1" in
usage)
 echo usage >> "$MARK"
 if [ -n "$USAGE_JSON" ]; then echo "$USAGE_JSON"; exit 0; fi
 echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Example","description":"x: M","buckets":[{"id":"x","window":"quarter","remaining_fraction":0.25,"reset_time":"2099-12-01T00:00:00Z"}]}]}}}'
 ;;
acp)
 read -r frame
 echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
 read -r frame
 echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s","configOptions":[{"id":"model","currentValue":"m","options":[{"value":"m","name":"M"}]}]}}'
 ;;
esac`

func agyFixture(t *testing.T) (mark string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	mark = filepath.Join(dir, "calls")
	t.Setenv("MARK", mark)
	t.Setenv("USAGE_JSON", "")
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(agyScript), 0700); err != nil {
		t.Fatal(err)
	}
	return mark
}

func oldBalance(updated time.Time) Snapshot {
	half := 0.5
	return Snapshot{Updated: updated, Default: "m", Models: map[string]int{"m": 0},
		Groups: []Group{{Name: "Old", Buckets: []Bucket{{ID: "x", Window: "quarter", Remaining: &half, Reset: time.Now().Add(24 * time.Hour).UTC()}}}}}
}

func usageCalls(mark string) int {
	raw, _ := os.ReadFile(mark)
	return strings.Count(string(raw), "usage\n")
}

func TestRefreshAheadKeepsRoutingStrict(t *testing.T) {
	if RefreshAhead != MaxAge-time.Minute {
		t.Fatal("refresh gate must be one minute before MaxAge", RefreshAhead)
	}
	now := time.Now().UTC().Truncate(time.Second)
	zero := 0.0
	snap := func(age time.Duration) Snapshot {
		return Snapshot{Updated: now.Add(-age), Models: map[string]int{"m": 0},
			Groups: []Group{{Name: "G", Buckets: []Bucket{{ID: "x", Window: "day", Remaining: &zero, Reset: now.Add(time.Hour)}}}}}
	}
	for _, c := range []struct {
		age    time.Duration
		due    bool
		status string
	}{
		{0, false, "exhausted"},
		{RefreshAhead - time.Second, false, "exhausted"},
		{RefreshAhead, true, "exhausted"},
		{MaxAge - time.Second, true, "exhausted"},
		{MaxAge, true, "stale"},
	} {
		s := snap(c.age)
		if got := s.refreshDue(now); got != c.due {
			t.Fatalf("age %v: due %v, want %v", c.age, got, c.due)
		}
		if got := s.For("m", now).Status; got != c.status {
			t.Fatalf("age %v: routing status %q, want %q", c.age, got, c.status)
		}
		info := s.For("m", now)
		if got := info.RefreshDue(now); got != c.due {
			t.Fatalf("age %v: info due %v, want %v", c.age, got, c.due)
		}
	}
	failed := snap(time.Second)
	failed.Failed = true
	if failed.For("m", now).Status != "stale" {
		t.Fatal("failed read must stay stale")
	}
	future := snap(-time.Minute)
	if !future.refreshDue(now) || future.For("m", now).Status != "stale" {
		t.Fatal("future timestamp must be renewed and never trusted")
	}
	reset := snap(time.Second)
	reset.Groups[0].Buckets[0].Reset = now
	if !reset.refreshDue(now) || reset.For("m", now).Status != "stale" {
		t.Fatal("passed reset must renew and never exclude")
	}
	var missing *Info
	if !missing.RefreshDue(now) || !(&Info{Status: "unknown"}).RefreshDue(now) {
		t.Fatal("missing or unknown balance must renew")
	}
	half := 0.5
	fresh := Snapshot{Updated: now, Models: map[string]int{"m": 0}, Groups: []Group{{Buckets: []Bucket{{Remaining: &half, Reset: now.Add(time.Hour)}}}}}
	if info := fresh.For("m", now); info.RefreshDue(now) {
		t.Fatal("fresh balance renewed")
	}
}

func TestRefreshForRenewsBeforeRoutingGoesStale(t *testing.T) {
	mark := agyFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	if err := saveTo(cachePath(), oldBalance(now.Add(-RefreshAhead+30*time.Second))); err != nil {
		t.Fatal(err)
	}
	s := RefreshFor(ctx, "", false)
	if usageCalls(mark) != 0 || s.Groups[0].Name != "Old" {
		t.Fatalf("young balance renewed: %d %+v", usageCalls(mark), s)
	}

	if err := saveTo(cachePath(), oldBalance(now.Add(-RefreshAhead-30*time.Second))); err != nil {
		t.Fatal(err)
	}
	if !CachedFor("").fresh(time.Now()) {
		t.Fatal("routing must still trust this balance")
	}
	RefreshFor(ctx, "", false)
	if usageCalls(mark) != 0 {
		t.Fatal("foreground selection queried before expiry")
	}
	s = SyncFor(ctx, "")
	if usageCalls(mark) != 1 || s.Groups[0].Name != "Example" || s.Failed || time.Since(s.Updated) > time.Minute {
		t.Fatalf("balance not renewed ahead of MaxAge: %d %+v", usageCalls(mark), s)
	}
	RefreshFor(ctx, "", false)
	if usageCalls(mark) != 1 {
		t.Fatal("renewed balance read again")
	}
}

func TestRefreshKeepsBalanceWithoutValidReply(t *testing.T) {
	mark := agyFixture(t)
	ctx := context.Background()
	old := oldBalance(time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute))
	for i, reply := range []string{
		`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"New","description":"x: M","buckets":[{"id":"x","window":"quarter","reset_time":"2099-12-01T00:00:00Z"}]}]}}}`,
		`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"New","description":"x: M","buckets":[{"id":"x","window":"quarter","remaining_fraction":2,"reset_time":"2099-12-01T00:00:00Z"}]}]}}}`,
		`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"New","description":"x: M","buckets":[]}]}}}`,
		`{"status":"ERROR","command":{"name":"usage","data":{"groups":[]}}}`,
	} {
		if err := saveTo(cachePath(), old); err != nil {
			t.Fatal(err)
		}
		t.Setenv("USAGE_JSON", reply)
		s := RefreshFor(ctx, "", false)
		if usageCalls(mark) != i+1 {
			t.Fatalf("reply %d was not read", i)
		}
		if !s.Failed || s.Groups[0].Name != "Old" || !s.Updated.Equal(old.Updated) {
			t.Fatalf("reply %d replaced the balance: %+v", i, s)
		}
		kept := CachedFor("")
		if kept.Groups[0].Name != "Old" || !kept.Updated.Equal(old.Updated) || kept.Groups[0].Buckets[0].Remaining == nil {
			t.Fatalf("reply %d lost the cached balance: %+v", i, kept)
		}
		if q := kept.For("m", time.Now()); q.Status != "stale" || q.Remaining != nil || len(q.Buckets) != 1 {
			t.Fatalf("stale semantics changed: %+v", q)
		}
	}
	t.Setenv("USAGE_JSON", "")
	failed := CachedFor("")
	failed.Attempt = time.Now().Add(-time.Minute)
	if err := saveTo(cachePath(), failed); err != nil {
		t.Fatal(err)
	}
	if s := RefreshFor(ctx, "", false); s.Failed || s.Groups[0].Name != "Example" {
		t.Fatalf("no retry after the failure gap: %+v", s)
	}
}

func TestRefreshKeepsBalanceWhileAccountBusy(t *testing.T) {
	mark := agyFixture(t)
	if _, err := config.AccountHome("agy", "busy", true); err != nil {
		t.Fatal(err)
	}
	if err := config.WriteAccount("agy", "busy", config.AccountState{Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	path, err := cachePathFor("busy")
	if err != nil {
		t.Fatal(err)
	}
	old := oldBalance(time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute))
	if err := saveTo(path, old); err != nil {
		t.Fatal(err)
	}
	release, err := config.LockAccount("agy", "busy", true)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s := RefreshFor(ctx, "busy", true)
	if usageCalls(mark) != 0 || len(s.Groups) != 1 || s.Groups[0].Name != "Old" {
		t.Fatalf("busy account lost its balance or bypassed the lock: %d %+v", usageCalls(mark), s)
	}
	if q := s.For("m", time.Now()); q.Status != "stale" || len(q.Buckets) != 1 {
		t.Fatalf("busy balance: %+v", q)
	}
	release()
	s = RefreshFor(ctx, "busy", false)
	if usageCalls(mark) != 1 || s.Groups[0].Name != "Example" {
		t.Fatalf("no retry after the account was released: %d %+v", usageCalls(mark), s)
	}
}
