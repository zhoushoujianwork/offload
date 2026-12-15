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

func TestQuotaCandidates(t *testing.T) {
	work, _ := setup(t, okReply)
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("OFFLOAD_PROFILE", "")
	const script = `#!/bin/sh
if [ "$1" = usage ]; then
 if [ "$HAS_QUOTA" = 1 ]; then
 echo '{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"G","model_ids":["a","b"],"buckets":[{"id":"c","window":"day","remaining_fraction":0,"reset_time":"2099-01-01T12:02:03Z"}]},{"name":"H","model_ids":["free"],"buckets":[{"id":"d","window":"rolling","remaining_fraction":0.4,"reset_time":"2099-01-01T12:02:03Z"}]}]}}}'
 fi
 exit 0
fi
read -r frame
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
read -r frame
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"s","configOptions":[{"id":"model","currentValue":"x"}]}}'
read -r frame
case "$frame" in
 *'"value":"free"'*) report="complete";;
 *'"value":"third"'*) report="⚠ 5-hour third-party usage limit reached. Switch to Gemini models or wait for your limit to reset. Resets in 4h46m49s.";;
 *'"value":"rpc"'*) rpc=1;;
 *'"value":"tool"'*) tool=1;;
 *'"value":"ordinary"'*) report="Docs mention Individual quota reached.";;
 *'"value":"bad"'*) bad=1;;
esac
echo '{"jsonrpc":"2.0","id":3,"result":{}}'
read -r frame
if [ "$rpc" = 1 ]; then echo '{"jsonrpc":"2.0","id":4,"error":{"code":-32011,"message":"Quota exceeded."}}'; exit 0; fi
if [ "$bad" = 1 ]; then echo '{"jsonrpc":"2.0","id":4,"error":{"code":-32011,"message":"Invalid request"}}'; exit 0; fi
if [ "$tool" = 1 ]; then echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"id","kind":"execute"}}}'; fi
printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"%s"}}}}\n' "${report:-⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h49m45s.}"
echo '{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}'
`
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	profiles := map[string]config.Profile{}
	for _, name := range []string{"a", "b", "free", "rpc", "tool", "ordinary", "bad", "third"} {
		profiles[name] = config.Profile{Backend: "agy", Model: name}
	}
	data, _ := json.Marshal(config.Config{Profiles: profiles, Default: "a"})
	if err := os.WriteFile(config.Path(), data, 0600); err != nil {
		t.Fatal(err)
	}
	set := func(names ...string) {
		t.Helper()
		if code, _, e := runCLI(append([]string{"default", "--caller", "codex", "--pool"}, names...)...); code != 0 {
			t.Fatal(e)
		}
	}
	set("a", "b", "free")
	if code, out, e := runCLI("default", "--caller", "codex", "--json"); code != 0 || strings.Count(out, `"backend":"agy"`) != 3 {
		t.Fatal(out, e)
	}
	if code, _, _ := runCLI("default", "--caller", "codex", "--pool", "a", "a"); code == 0 {
		t.Fatal("duplicate")
	}
	check := func(want string, success bool, flags ...string) {
		t.Helper()
		args := append([]string{"--caller", "codex", "-json", "-d", work}, flags...)
		code, out, e := runCLI(append(args, "task")...)
		var rec history.Record
		if json.Unmarshal([]byte(out), &rec) != nil || rec.Profile != want || (code == 0) != success || (rec.Status == "ok") != success || rec.ExitCode == nil || *rec.ExitCode != code {
			t.Fatalf("code %d %s %s", code, out, e)
		}
		if !success && want != "bad" && rec.ErrorKind != "quota_exhausted" {
			t.Fatal(out)
		}
	}
	check("free", true)
	rows, err := history.Read(history.Path())
	if err != nil || len(rows) != 3 || rows[0].Profile != "a" || rows[1].Profile != "b" {
		t.Fatalf("attempts %d %v", len(rows), err)
	}
	check("free", true, "--prefer", "free")
	check("a", false, "-p", "a")
	check("a", false, "-m", "a")
	set("a", "b")
	check("b", false)
	set("third", "free")
	check("third", false, "-p", "third")
	check("free", true)
	set("rpc", "free")
	check("free", true)
	set("bad", "free")
	check("bad", false)
	set("ordinary", "free")
	check("ordinary", true)
	set("tool", "free")
	check("tool", false, "-w")
	t.Setenv("HAS_QUOTA", "1")
	set("a", "b", "free")
	if code, out, e := runCLI("profiles", "--json", "--refresh-quota"); code != 0 || !strings.Contains(out, `"status":"exhausted"`) {
		t.Fatal(code, out, e)
	}
	if code, out, e := runCLI("default", "--caller", "codex", "--json"); code != 0 || strings.Count(out, `"available":false`) != 2 || !strings.Contains(out, `"remaining_fraction":0.4`) {
		t.Fatal(code, out, e)
	}
	before, _ := history.Read(history.Path())
	check("free", true, "--prefer", "a")
	after, _ := history.Read(history.Path())
	if len(after) != len(before)+1 {
		t.Fatal("launched exhausted candidates")
	}
	set("a", "b")
	code, out, e := runCLI("--caller", "codex", "-json", "-d", work, "task")
	var blocked history.Record
	if code != 1 || json.Unmarshal([]byte(out), &blocked) != nil || blocked.ErrorKind != "quota_exhausted" || blocked.Session != "" || !strings.Contains(blocked.Error, "earliest known reset 2099-") {
		t.Fatal(code, out, e)
	}
	if code, _, _ := runCLI("default", "--caller", "codex", "--clear"); code != 0 {
		t.Fatal("clear")
	}
	cfg, err := config.Load(config.Path())
	if err != nil || len(cfg.CallerFallbacks) != 0 {
		t.Fatal(err)
	}
}
