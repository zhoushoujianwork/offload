package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/quota"
)

func accountFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("OFFLOAD_PROFILE", "")
	t.Setenv("OFFLOAD_CLAUDE", filepath.Join(dir, "claude"))
	t.Setenv("OFFLOAD_CODEX", filepath.Join(dir, "codex"))
	return dir
}
func installHarness(t *testing.T, dir, bin, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, bin), []byte("#!/bin/sh\nset -eu\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestAccountCenterIsolationAndRecovery(t *testing.T) {
	dir := accountFixture(t)
	t.Setenv("ANTHROPIC_API_KEY", "not-inherited")
	t.Setenv("GOOGLE_API_KEY", "not-inherited")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "not-inherited")
	installHarness(t, dir, "claude", `
case "$CLAUDE_CONFIG_DIR" in */claude-accounts/work) ;; *) exit 2;; esac
test "$1" = auth
if test "$2" = login; then touch "$CLAUDE_CONFIG_DIR/session"; echo mock-secret; exit 0; fi
if test -e "$CLAUDE_CONFIG_DIR/session";then echo '{"loggedIn":true,"email":"mock-secret"}';else echo '{"loggedIn":false}';exit 1;fi
`)
	installHarness(t, dir, "agy", `
case "$HOME" in */agy-accounts/work|*/agy-accounts/personal) ;; *) exit 2;; esac
test "$XDG_CONFIG_HOME" = "$HOME/.config"
test "$1" = login
if test "$#" = 1; then touch "$HOME/session";else test -e "$HOME/session";fi
`)
	run := func(args ...string) {
		t.Helper()
		code, out, stderr := runProfileCLI(append([]string{"accounts"}, args...), "")
		if code != 0 || strings.Contains(out+stderr, "mock-secret") {
			t.Fatalf("account action %v: %d %s", args, code, stderr)
		}
	}
	run("login", "claude", "work")
	run("login", "agy", "work")
	run("login", "agy", "personal")
	p := config.Profile{Backend: "claude", AuthMode: "native", Account: "work", Model: "opus"}
	if err := config.SaveProfile(config.Path(), "first", p, true); err != nil {
		t.Fatal(err)
	}
	if err := config.SaveProfile(config.Path(), "second", p, true); err != nil {
		t.Fatal(err)
	}
	run("list", "--json")
	rows, err := accountRows()
	if err != nil || len(rows) != 3 || len(rows[2].Profiles) != 2 {
		t.Fatal(rows, err)
	}
	run("disable", "claude", "work")
	if p.Available() || !config.AccountUsable("agy", "work") {
		t.Fatal("wrong account disabled")
	}
	cfg, err := config.Load(config.Path())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = cfg.ResolveForRun("first"); err == nil {
		t.Fatal("disabled account resolved")
	}
	if config.SetDefault(config.Path(), "first") == nil || config.SetCandidates(config.Path(), "codex", []string{"first"}) == nil {
		t.Fatal("disabled account accepted as default")
	}
	snap, err := buildProfileSnapshot(config.Path())
	if err != nil || !snap.Profiles[0].AccountDisabled || snap.Profiles[0].Disabled || snap.Profiles[0].Available {
		t.Fatal("wrong profile switches", err)
	}
	run("enable", "claude", "work")
	if _, _, err = cfg.ResolveForRun("first"); err != nil {
		t.Fatal(err)
	}
	home, _ := config.AccountHome("claude", "work", false)
	if err := os.Remove(filepath.Join(home, "session")); err != nil {
		t.Fatal(err)
	}
	if err := accountAction(context.Background(), "check", "claude", "work"); err != errLogin || p.Available() {
		t.Fatal("lost login not detected", err)
	}
	run("login", "claude", "work")
	if !p.Available() {
		t.Fatal("login did not restore account")
	}
	release, err := config.LockAccount("claude", "work", false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := accountAction(context.Background(), "login", "claude", "work"); err == nil {
		t.Fatal("replacing a busy account")
	}
	for _, id := range []string{"../bad", "/tmp", "."} {
		if _, err := config.AccountHome("agy", id, true); err == nil {
			t.Fatal(id)
		}
	}
	if err := os.Symlink(dir, filepath.Join(filepath.Dir(home), "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := config.AccountEnv(nil, "claude", "escape"); err == nil {
		t.Fatal("symlink followed")
	}
	env, err := config.AccountEnv(os.Environ(), "claude", "work")
	if err != nil || strings.Contains(strings.Join(env, "\n"), "not-inherited") {
		t.Fatal("ambient credentials retained")
	}
}

func TestAccountCenterMigrateCodex(t *testing.T) {
	dir := accountFixture(t)
	const auth = `{"tokens":{"access_token":"access","refresh_token":"refresh","account_id":"work"}}`
	external := filepath.Join(dir, "external")
	if err := os.WriteFile(external, []byte(auth), 0600); err != nil {
		t.Fatal(err)
	}
	home, err := config.LinkManagedAccount("linked", external)
	if err != nil {
		t.Fatal(err)
	}
	installHarness(t, dir, "codex", `
if test "$1" = login; then echo '`+strings.Replace(auth, "work", "other", 1)+`' > "$CODEX_HOME/auth.json";exit 0;fi
exit 2`)
	ctx := context.Background()
	if err := accountAction(ctx, "login", "codex", "linked"); err == nil {
		t.Fatal("accepted different identity")
	}
	if config.ReadAccount("codex", "linked").Status != "linked" {
		t.Fatal("lost original link")
	}
	installHarness(t, dir, "codex", `
if test "$1" = login;then echo '`+auth+`' > "$CODEX_HOME/auth.json";exit 0;fi
while read -r line;do
case "$line" in
 *'"method":"initialized"'*) continue;;
 *'"method":"initialize"'*) echo '{"id":1,"result":{}}';;
 *'"method":"account/read"'*'true'*) echo '{"id":4,"result":{"account":{"type":"chatgpt"}}}';;
 *'"method":"account/read"'*) echo '{"id":2,"result":{"account":{"type":"chatgpt"}}}';;
 *'"method":"account/rateLimits/read"'*)
 if test -e "$CODEX_HOME/retry";then
 echo '{"id":5,"result":{"rateLimits":{"primary":{"usedPercent":30,"windowDurationMins":300,"resetsAt":4102444800}}}}'
 else touch "$CODEX_HOME/retry";echo '{"id":3,"error":{"message":"401 unauthorized"}}';fi;;
esac
done
`)
	if err := accountAction(ctx, "login", "codex", "linked"); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(filepath.Join(home, "auth.json")); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		t.Fatal("not private")
	}
	if b, _ := os.ReadFile(external); string(b) != auth {
		t.Fatal("changed external credentials")
	}
	q := codexQuota("linked")
	if q == nil || q.Remaining == nil || *q.Remaining != 0.7 {
		t.Fatal(q)
	}
	if err := os.Remove(external); err != nil {
		t.Fatal(err)
	}
	if !config.AccountUsable("codex", "linked") {
		t.Fatal("still depends on external auth")
	}
}

func TestAccountCenterBindingsAndRouting(t *testing.T) {
	dir := accountFixture(t)
	installHarness(t, dir, "agy", `
if test "$1" = login && test "$2" = --status;then echo checked >> "$HOME/checks";exit 0;fi
exit 1`)
	for _, name := range []string{"one", "two"} {
		if _, err := config.AccountHome("agy", name, true); err != nil {
			t.Fatal(err)
		}
		if err := config.WriteAccount("agy", name, config.AccountState{Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		code, out, stderr := runProfileCLI([]string{"profile", "save", "--json"}, `{"name":"`+name+`","backend":"agy","model":"same","create":true,"account":"`+name+`"}`)
		if code != 0 || !strings.Contains(out, `"account":"`+name+`"`) {
			t.Fatal(code, out, stderr)
		}
	}
	cfg, err := config.Load(config.Path())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Profiles["one"].Account != "one" || cfg.Profiles["two"].Account != "two" {
		t.Fatal("lost binding")
	}
	if !noteAuthFailure(cfg.Profiles["one"], time.Now()) || cfg.Profiles["one"].Available() || !cfg.Profiles["two"].Available() {
		t.Fatal("auth failure crossed accounts")
	}
	ctx := context.Background()
	for range 2 {
		rows, err := accountRows()
		if err != nil {
			t.Fatal(err)
		}
		syncAccounts(ctx, rows)
	}
	for _, name := range []string{"one", "two"} {
		home, _ := config.AccountHome("agy", name, false)
		b, _ := os.ReadFile(filepath.Join(home, "checks"))
		if (name == "one" && len(b) > 0) || (name == "two" && string(b) != "checked\n") {
			t.Fatal("incorrect sync", name, string(b))
		}
	}
	if err := accountAction(ctx, "check", "agy", "one"); err != nil || !cfg.Profiles["one"].Available() {
		t.Fatal("check did not restore", err)
	}
	if code, _, _ := runProfileCLI([]string{"profile", "save", "--json"}, `{"name":"one","account":""}`); code != 0 {
		t.Fatal("clear failed")
	}
	cfg, err = config.Load(config.Path())
	if err != nil || cfg.Profiles["one"].Account != "" {
		t.Fatal("clear lost")
	}
	for _, p := range []config.Profile{{Backend: "codex", Account: "one"}, {Backend: "claude", Account: "one", Token: "example"}, {Backend: "agy", Account: "../one"}} {
		if p.ValidateAuthMode() == nil {
			t.Fatal("accepted incompatible binding")
		}
	}
}

func TestAccountCenterClaudeResumeAndFallback(t *testing.T) {
	work, record := setup(t, okReply)
	writeCallerDefaultsCfg(t, nil)
	for _, name := range []string{"first", "second"} {
		_, err := config.AccountHome("claude", name, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := config.WriteAccount("claude", name, config.AccountState{Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		p := config.Profile{Backend: "claude", Model: "sonnet", AuthMode: "native", Account: name}
		if err := config.SaveProfile(config.Path(), "managed-"+name, p, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.SetCandidates(config.Path(), "codex", []string{"managed-first", "managed-second"}); err != nil {
		t.Fatal(err)
	}
	fake := os.Getenv("OFFLOAD_CLAUDE")
	script := `#!/bin/sh
echo "$CLAUDE_CONFIG_DIR" >> '` + record + `.homes'
case "$CLAUDE_CONFIG_DIR" in
 */claude-accounts/first) echo '{"type":"result","result":"401 Unauthorized","is_error":true,"num_turns":0}';exit 1;;
 */claude-accounts/second) echo '` + okReply + `';;
 *) exit 2;;
esac`
	if err := os.WriteFile(fake, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCLI("-d", work, "--caller", "codex", "task")
	if code != 0 {
		t.Fatalf("%d %s", code, stderr)
	}
	if rec := lastRecord(t); rec.Account != "second" || rec.Status != "ok" {
		t.Fatalf("wrong account %q %s", rec.Account, rec.Status)
	}
	if config.ReadAccount("claude", "first").Status != "login_required" {
		t.Fatal("no auth issue")
	}
	cfg, err := config.Load(config.Path())
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Profiles["managed-second"]
	p.Account = ""
	if err := config.SaveProfile(config.Path(), "managed-second", p, false); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runCLI("-r", "s-1", "continue"); code == 0 {
		t.Fatal("resumed on system login")
	}
	calls, _ := os.ReadFile(record + ".homes")
	if strings.Count(string(calls), "\n") != 2 {
		t.Fatal("unexpected attempts", string(calls))
	}
}

func codexBalance(t *testing.T, updated time.Time, remaining float64, reset time.Time) quota.Snapshot {
	t.Helper()
	return quota.Snapshot{Updated: updated, Models: map[string]int{"codex": 0}, Groups: []quota.Group{{Name: "Codex",
		Buckets: []quota.Bucket{{ID: "codex-0", Window: "5h", Remaining: &remaining, Reset: reset}}}}}
}

func codexRow(t *testing.T, updated time.Time, remaining float64, reset time.Time, status string, checked time.Time) accountRow {
	t.Helper()
	snapshot := codexBalance(t, updated, remaining, reset)
	info := snapshot.For("codex", time.Now())
	row := accountRow{Backend: "codex", Name: "main", Status: status, Quota: &info}
	if !checked.IsZero() {
		row.CheckedAt = checked.UTC().Format(time.RFC3339Nano)
	}
	return row
}

func TestSyncDueUsesRefreshAheadOnlyForCodex(t *testing.T) {
	now := time.Now()
	far := now.Add(24 * time.Hour)
	longAgo := now.Add(-time.Hour)
	if quota.RefreshAhead != quota.MaxAge-time.Minute {
		t.Fatal("refresh gate moved", quota.RefreshAhead)
	}
	for _, c := range []struct {
		name string
		row  accountRow
		due  bool
	}{
		{"young balance", codexRow(t, now, 0.5, far, "ready", longAgo), false},
		{"just under the gate", codexRow(t, now.Add(-quota.RefreshAhead+2*time.Second), 0.5, far, "ready", longAgo), false},
		{"at the gate", codexRow(t, now.Add(-quota.RefreshAhead-time.Second), 0.5, far, "ready", longAgo), true},
		{"gate also covers an exhausted balance", codexRow(t, now.Add(-quota.RefreshAhead-time.Second), 0, far, "ready", longAgo), true},
		{"stale balance", codexRow(t, now.Add(-quota.MaxAge-time.Second), 0.5, far, "ready", longAgo), true},
		{"reset time passed", codexRow(t, now, 0, now.Add(-time.Second), "ready", longAgo), true},
		{"no balance", accountRow{Backend: "codex", Name: "main", Status: "ready", CheckedAt: longAgo.Format(time.RFC3339Nano)}, true},
		{"no balance, never checked", accountRow{Backend: "codex", Name: "main", Status: "unchecked"}, true},
		{"unknown balance", accountRow{Backend: "codex", Name: "main", Status: "ready", CheckedAt: longAgo.Format(time.RFC3339Nano), Quota: &quota.Info{Status: "unknown"}}, true},
		{"failed check retries with a fresh balance", codexRow(t, now, 0.5, far, "unchecked", longAgo), true},
		{"failed check waits for the retry gap", codexRow(t, now, 0.5, far, "unchecked", now.Add(-5*time.Second)), false},
		{"missing balance waits for the retry gap", codexRow(t, now.Add(-time.Hour), 0.5, far, "ready", now.Add(-5*time.Second)), false},
		{"future check time is not trusted", codexRow(t, now.Add(-time.Hour), 0.5, far, "ready", now.Add(time.Hour)), true},
		{"other backend keeps the MaxAge interval", accountRow{Backend: "agy", Name: "a", Status: "ready", CheckedAt: now.Add(-quota.MaxAge + 5*time.Second).Format(time.RFC3339Nano)}, false},
		{"other backend at the MaxAge interval", accountRow{Backend: "claude", Name: "a", Status: "ready", CheckedAt: now.Add(-quota.MaxAge - time.Second).Format(time.RFC3339Nano)}, true},
		{"other backend never checked", accountRow{Backend: "agy", Name: "a", Status: "unchecked"}, true},
		{"other backend future check time", accountRow{Backend: "agy", Name: "a", Status: "ready", CheckedAt: now.Add(time.Hour).Format(time.RFC3339Nano)}, true},
	} {
		if got := syncDue(c.row, now); got != c.due {
			t.Errorf("%s: due %v, want %v", c.name, got, c.due)
		}
	}
}

const codexLimitsHarness = `
mode=$(cat "$CODEX_MODE")
p='{"id":'
while read -r line;do
 id=${line#"$p"}; id=${id%%,*}
 case "$line" in
 *'"method":"initialized"'*) continue;;
 *'"method":"initialize"'*) echo run >> "$CODEX_CALLS"; echo '{"id":'$id',"result":{}}';;
 *'"method":"account/read"'*)
  if test "$mode" = signin; then echo '{"id":'$id',"result":{"account":null}}'; else echo '{"id":'$id',"result":{"account":{"type":"chatgpt"}}}'; fi;;
 *'"method":"account/rateLimits/read"'*)
  case "$mode" in
  ok) echo '{"id":'$id',"result":{"rateLimits":{"primary":{"usedPercent":40,"windowDurationMins":300,"resetsAt":4102444800}}}}';;
  empty) echo '{"id":'$id',"result":{"rateLimits":{}}}';;
  *) echo '{"id":'$id',"error":{"message":"network unreachable"}}';;
  esac;;
 esac
done
`

func TestSyncCodexRenewsAheadAndKeepsLastBalance(t *testing.T) {
	dir := accountFixture(t)
	home, err := config.CreateManagedAccount("main")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	calls, modeFile := filepath.Join(dir, "calls"), filepath.Join(dir, "mode")
	t.Setenv("CODEX_CALLS", calls)
	t.Setenv("CODEX_MODE", modeFile)
	installHarness(t, dir, "codex", codexLimitsHarness)
	mode := func(m string) {
		t.Helper()
		if err := os.WriteFile(modeFile, []byte(m), 0600); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		raw, _ := os.ReadFile(calls)
		return strings.Count(string(raw), "run\n")
	}
	quotaPath := filepath.Join(home, ".offload-quota.json")
	seed := func(age time.Duration, remaining float64) []byte {
		t.Helper()
		data, err := json.Marshal(codexBalance(t, time.Now().Add(-age).UTC(), remaining, time.Now().Add(24*time.Hour).UTC()))
		if err != nil || os.WriteFile(quotaPath, data, 0600) != nil {
			t.Fatal(err)
		}
		return data
	}
	state := func(status string, checked time.Duration) {
		t.Helper()
		s := config.AccountState{Status: status, CheckedAt: time.Now().Add(-checked).UTC().Format(time.RFC3339Nano)}
		if err := config.WriteAccount("codex", "main", s); err != nil {
			t.Fatal(err)
		}
	}
	sync := func() accountRow {
		t.Helper()
		rows, err := accountRows()
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		syncAccounts(context.Background(), rows)
		rows, err = accountRows()
		if err != nil || len(rows) != 1 {
			t.Fatal(rows, err)
		}
		return rows[0]
	}

	// A balance younger than the gate is not read again.
	mode("ok")
	seed(quota.RefreshAhead-30*time.Second, 0.9)
	state("ready", time.Hour)
	if row := sync(); count() != 0 || row.Status != "ready" || *row.Quota.Remaining != 0.9 {
		t.Fatal("young balance renewed", count(), row)
	}

	// Past the gate but still trusted by routing: renewed before it can go stale.
	seed(quota.RefreshAhead+30*time.Second, 0)
	if q := codexQuota("main"); q == nil || q.Status != "exhausted" {
		t.Fatal("routing must still trust the balance until MaxAge", q)
	}
	row := sync()
	if count() != 1 || row.Status != "ready" || row.Quota.Status != "available" || row.Quota.Remaining == nil || *row.Quota.Remaining < 0.599 || *row.Quota.Remaining > 0.601 {
		t.Fatal("balance not renewed ahead of MaxAge", count(), row.Status, row.Quota)
	}

	// A failed read keeps the last balance and the account, and routing treats it as stale.
	mode("error")
	old := seed(quota.MaxAge+time.Minute, 0)
	state("ready", time.Hour)
	row = sync()
	if got, _ := os.ReadFile(quotaPath); count() != 2 || string(got) != string(old) {
		t.Fatal("failed read changed the saved balance", count())
	}
	if row.Status != "unchecked" || row.Quota == nil || row.Quota.Status != "stale" || row.Quota.UpdatedAt == nil || len(row.Quota.Buckets) != 1 {
		t.Fatal("failed read lost the last balance", row.Status, row.Quota)
	}
	if q := codexQuota("main"); q == nil || q.Status != "stale" || q.RetryAt != nil {
		t.Fatal("stale balance must not exclude a profile", q)
	}
	// The retry gap holds back an immediate repeat, then the failure is retried.
	if sync(); count() != 2 {
		t.Fatal("retried inside the gap", count())
	}
	state("unchecked", codexRetryGap+time.Second)
	if sync(); count() != 3 {
		t.Fatal("failed check not retried", count())
	}

	// A reply without a valid window cannot replace a balance.
	mode("empty")
	state("unchecked", time.Minute)
	row = sync()
	if got, _ := os.ReadFile(quotaPath); count() != 4 || string(got) != string(old) || row.Quota == nil || row.Quota.Status != "stale" {
		t.Fatal("empty reply replaced the balance", count(), row)
	}

	// While another operation holds the account, nothing is probed and nothing is lost.
	release, err := config.LockAccount("codex", "main", false)
	if err != nil {
		t.Fatal(err)
	}
	mode("ok")
	state("ready", time.Hour)
	row = sync()
	if got, _ := os.ReadFile(quotaPath); count() != 4 || string(got) != string(old) || row.Status != "ready" || row.Quota == nil || row.Quota.UpdatedAt == nil {
		t.Fatal("busy account lost its balance", count(), row)
	}
	release()
	row = sync()
	if count() != 5 || row.Status != "ready" || row.Quota.Status != "available" {
		t.Fatal("not retried after the account was released", count(), row)
	}

	// A real sign-in failure is recorded once, shows no balance, and is not probed again.
	mode("signin")
	seed(quota.MaxAge+time.Minute, 0.5)
	state("ready", time.Hour)
	row = sync()
	if count() != 6 || row.Status != "login_required" || row.Quota != nil {
		t.Fatal("sign-in failure not distinguished", count(), row)
	}
	if sync(); count() != 6 {
		t.Fatal("login_required account probed again", count())
	}
	mode("error")
	state("ready", time.Hour)
	if row = sync(); row.Status != "unchecked" {
		t.Fatal("transient failure recorded as a sign-in failure", row.Status)
	}
}
