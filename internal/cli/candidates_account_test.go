package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
)

func TestMultiAccountAgyQuotaSnapshotsAndRouting(t *testing.T) {
	work, _ := setup(t, okReply)
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("OFFLOAD_PROFILE", "")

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
	acctDisabled, err := config.AccountHome("agy", "acct-disabled", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteAccount("agy", "acct-disabled", config.AccountState{Status: "ready", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	acctBroken, err := config.AccountHome("agy", "acct-broken", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteAccount("agy", "acct-broken", config.AccountState{Status: "sign_in_required"}); err != nil {
		t.Fatal(err)
	}

	mark := filepath.Join(dir, "usage-calls")
	exhaustAFlag := filepath.Join(dir, "exhaust-a")
	exhaustBFlag := filepath.Join(dir, "exhaust-b")
	t.Setenv("MARK", mark)
	t.Setenv("EXHAUST_A_FLAG", exhaustAFlag)
	t.Setenv("EXHAUST_B_FLAG", exhaustBFlag)
	t.Setenv("ACCT_A_HOME", acctA)
	t.Setenv("ACCT_B_HOME", acctB)
	t.Setenv("ACCT_DISABLED_HOME", acctDisabled)
	t.Setenv("ACCT_BROKEN_HOME", acctBroken)

	const script = `#!/bin/sh
if [ "$1" = usage ]; then
 echo "$HOME" >> "$MARK"
 if [ "$HOME" = "$ACCT_A_HOME" ]; then
  if [ -f "$EXHAUST_A_FLAG" ]; then
   echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"GA","model_ids":["same","other"],"buckets":[{"id":"a","window":"day","remaining_fraction":0,"reset_time":"2099-02-01T12:00:00Z"}]}]}}}'
  else
   echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"GA","model_ids":["same","other"],"buckets":[{"id":"a","window":"day","remaining_fraction":0.2,"reset_time":"2099-02-01T12:00:00Z"}]}]}}}'
  fi
 elif [ "$HOME" = "$ACCT_B_HOME" ]; then
  if [ -f "$EXHAUST_B_FLAG" ]; then
   echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"GB","model_ids":["same"],"buckets":[{"id":"b","window":"day","remaining_fraction":0,"reset_time":"2099-03-01T12:00:00Z"}]}]}}}'
  else
   echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"GB","model_ids":["same"],"buckets":[{"id":"b","window":"day","remaining_fraction":0.75,"reset_time":"2099-03-01T12:00:00Z"}]}]}}}'
  fi
 else
  echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"GL","model_ids":["same"],"buckets":[{"id":"l","window":"day","remaining_fraction":0.4,"reset_time":"2099-04-01T12:00:00Z"}]}]}}}'
 fi
 exit 0
fi
read -r frame
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
read -r frame
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s","configOptions":[{"id":"model","currentValue":"same"}]}}'
read -r frame
echo '{"jsonrpc":"2.0","id":3,"result":{}}'
read -r frame
if [ "$HOME" = "$ACCT_A_HOME" ]; then
 touch "$EXHAUST_A_FLAG"
 echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h."}}}}'
elif [ "$HOME" = "$ACCT_B_HOME" ] && [ "$FAIL_B_PROMPT" = 1 ]; then
 touch "$EXHAUST_B_FLAG"
 echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 2h."}}}}'
else
 echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"complete"}}}}'
fi
echo '{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}'
`
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}

	profiles := map[string]config.Profile{
		"a1":            {Backend: "agy", Account: "acct-a", Model: "same"},
		"a2":            {Backend: "agy", Account: "acct-a", Model: "other"},
		"b1":            {Backend: "agy", Account: "acct-b", Model: "same"},
		"legacy1":       {Backend: "agy", Model: "same"},
		"disabled-prof": {Backend: "agy", Account: "acct-b", Model: "same", Disabled: true},
		"disabled-acct": {Backend: "agy", Account: "acct-disabled", Model: "same"},
		"broken-acct":   {Backend: "agy", Account: "acct-broken", Model: "same"},
	}
	data, _ := json.Marshal(config.Config{Profiles: profiles, Default: "a1"})
	if err := os.WriteFile(config.Path(), data, 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Mark acct-a exhausted and verify `profiles --json --refresh-quota` refreshes
	// once per relevant usable account, never invokes disabled/unusable accounts, and
	// attaches per-account quota to each profile.
	if err := os.WriteFile(exhaustAFlag, []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI("profiles", "--json", "--refresh-quota")
	if code != 0 {
		t.Fatalf("profiles refresh failed: %d %s %s", code, out, errOut)
	}
	var snap profileSnapshot
	if err := json.Unmarshal([]byte(out), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v\n%s", err, out)
	}
	byName := map[string]profileEntry{}
	for _, p := range snap.Profiles {
		byName[p.Name] = p
	}
	if byName["a1"].Quota == nil || byName["a1"].Quota.Status != "exhausted" {
		t.Fatalf("a1 quota: %+v", byName["a1"].Quota)
	}
	if byName["b1"].Quota == nil || byName["b1"].Quota.Status != "available" || byName["b1"].Quota.Remaining == nil || *byName["b1"].Quota.Remaining != 0.75 {
		t.Fatalf("b1 quota: %+v", byName["b1"].Quota)
	}
	if byName["legacy1"].Quota == nil || byName["legacy1"].Quota.Status != "available" || byName["legacy1"].Quota.Remaining == nil || *byName["legacy1"].Quota.Remaining != 0.4 {
		t.Fatalf("legacy1 quota: %+v", byName["legacy1"].Quota)
	}
	if byName["disabled-acct"].Quota == nil || byName["disabled-acct"].Quota.Status != "unknown" {
		t.Fatalf("disabled-acct quota: %+v", byName["disabled-acct"].Quota)
	}
	if byName["broken-acct"].Quota == nil || byName["broken-acct"].Quota.Status != "unknown" {
		t.Fatalf("broken-acct quota: %+v", byName["broken-acct"].Quota)
	}

	rawCalls, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawCalls)), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected exactly 3 usage refreshes (acct-a, acct-b, legacy), got %d:\n%s", len(lines), string(rawCalls))
	}
	if strings.Contains(string(rawCalls), acctDisabled) || strings.Contains(string(rawCalls), acctBroken) {
		t.Fatalf("disabled or broken account invoked:\n%s", string(rawCalls))
	}

	// 2. Pool with same model on different accounts: `default --caller codex --json`
	// marks a1 unavailable (exhausted) and keeps b1 available.
	if code, _, e := runCLI("default", "--caller", "codex", "--pool", "a1", "b1"); code != 0 {
		t.Fatal(e)
	}
	code, out, errOut = runCLI("default", "--caller", "codex", "--json")
	if code != 0 {
		t.Fatalf("default json: %d %s %s", code, out, errOut)
	}
	var candDoc struct {
		Candidates []profileEntry `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(out), &candDoc); err != nil || len(candDoc.Candidates) != 2 {
		t.Fatalf("candidates doc: %v %s", err, out)
	}
	if candDoc.Candidates[0].Name != "a1" || candDoc.Candidates[0].Available || candDoc.Candidates[0].Quota.Status != "exhausted" {
		t.Fatalf("expected a1 exhausted/unavailable: %+v", candDoc.Candidates[0])
	}
	if candDoc.Candidates[1].Name != "b1" || !candDoc.Candidates[1].Available || candDoc.Candidates[1].Quota.Status != "available" {
		t.Fatalf("expected b1 available: %+v", candDoc.Candidates[1])
	}

	// 3. First-call routing filters a1 using acct-a's quota and routes directly to b1
	// (same model, different account) without launching a1.
	beforeRows, _ := history.Read(history.Path())
	code, out, errOut = runCLI("--caller", "codex", "-json", "-d", work, "task")
	var rec history.Record
	if code != 0 || json.Unmarshal([]byte(out), &rec) != nil || rec.Profile != "b1" || rec.Status != "ok" {
		t.Fatalf("first-call routing: code=%d out=%s err=%s", code, out, errOut)
	}
	afterRows, _ := history.Read(history.Path())
	if len(afterRows) != len(beforeRows)+1 {
		t.Fatalf("expected 1 attempt (skipping exhausted a1), got %d new rows", len(afterRows)-len(beforeRows))
	}

	// 4. Fallback routing after mid-run quota_exhausted:
	// Reset acct-a to available, refresh cache, put [a1, a2, b1] in pool.
	// a1 runs, hits quota_exhausted and flips acct-a exhausted -> forced refresh of acct-a
	// filters out a2 (same account acct-a) while keeping b1 (same model, different account acct-b).
	if err := os.Remove(exhaustAFlag); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runCLI("profiles", "--json", "--refresh-quota"); code != 0 {
		t.Fatal(e)
	}
	if code, _, e := runCLI("default", "--caller", "codex", "--pool", "a1", "a2", "b1"); code != 0 {
		t.Fatal(e)
	}
	beforeRows, _ = history.Read(history.Path())
	code, out, errOut = runCLI("--caller", "codex", "-json", "-d", work, "task")
	rec = history.Record{}
	if code != 0 || json.Unmarshal([]byte(out), &rec) != nil || rec.Profile != "b1" || rec.Status != "ok" {
		t.Fatalf("fallback routing: code=%d out=%s err=%s", code, out, errOut)
	}
	afterRows, _ = history.Read(history.Path())
	newRows := afterRows[len(beforeRows):]
	if len(newRows) != 2 || newRows[0].Profile != "a1" || newRows[1].Profile != "b1" {
		t.Fatalf("expected attempts [a1, b1] skipping a2 on exhausted acct-a, got %+v", newRows)
	}

	// 5. All accounts failing mid-run reports the earliest reset across accounts (2099-02 from acct-a).
	if err := os.Remove(exhaustAFlag); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runCLI("profiles", "--json", "--refresh-quota"); code != 0 {
		t.Fatal(e)
	}
	if code, _, e := runCLI("default", "--caller", "codex", "--pool", "a1", "b1"); code != 0 {
		t.Fatal(e)
	}
	t.Setenv("FAIL_B_PROMPT", "1")
	code, out, errOut = runCLI("--caller", "codex", "-json", "-d", work, "task")
	rec = history.Record{}
	if code != 1 || json.Unmarshal([]byte(out), &rec) != nil || rec.ErrorKind != "quota_exhausted" || !strings.Contains(rec.Error, "earliest known reset 2099-02-") {
		t.Fatalf("all exhausted earliest reset: code=%d out=%s err=%s", code, out, errOut)
	}
}
