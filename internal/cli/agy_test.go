package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/transcript"
)

const fakeAgyACPScript = `#!/bin/sh
set -eu
[ "$#" = 4 ] && [ "$1" = acp ] && [ "$2" = --dangerously-skip-permissions ] &&
  [ "$3" = --add-dir ] && [ "$4" = "$AGY_TEST_MOUNT" ] || exit 10
read_frame() { IFS= read -r frame; }
read_frame
case "$frame" in *'"method":"initialize"'*'"protocolVersion":1'*) ;; *) exit 11 ;; esac
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"resume":{}}}}}'
read_frame
case "$frame" in
  *'"method":"session/new"'*) report="new" ;;
  *'"method":"session/resume"'*'"sessionId":"agy-session"'*) report="resumed" ;;
  *) exit 12 ;;
esac
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"agy-session","configOptions":[{"id":"model","currentValue":"default-model"}]}}'
read_frame
case "$frame" in *'"method":"session/set_config_option"'*'"configId":"model"'*'"value":"chosen-model"'*) ;; *) exit 13 ;; esac
echo '{"jsonrpc":"2.0","id":3,"result":{"configOptions":[{"id":"model","currentValue":"chosen-model"}]}}'
read_frame
case "$frame" in *'"method":"session/set_config_option"'*'"configId":"thought_level"'*'"value":"low"'*) ;; *) exit 14 ;; esac
echo '{"jsonrpc":"2.0","id":4,"result":{"configOptions":[{"id":"model","currentValue":"chosen-model"}]}}'
read_frame
case "$frame" in *'"method":"session/prompt"'*'"type":"text"'*'"sessionId":"agy-session"'*) ;; *) exit 15 ;; esac
if [ "${AGY_TEST_HANG:-}" = 1 ]; then exec sleep 60; fi
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"agy-session","update":{"sessionUpdate":"tool_call","toolCallId":"tool","title":"Test","kind":"execute"}}}'
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"agy-session","update":{"sessionUpdate":"usage_update","size":1000000,"used":999999}}}'
want_edit="deny"
if [ "${AGY_TEST_WRITE:-}" = 1 ]; then want_edit="allow"; fi
echo '{"jsonrpc":"2.0","id":"edit-once","method":"session/request_permission","params":{"sessionId":"agy-session","toolCall":{"toolCallId":"edit-1","kind":"edit"},"options":[{"kind":"allow_always","optionId":"always"},{"kind":"allow_once","optionId":"allow"},{"kind":"reject_once","optionId":"deny"}]}}'
read_frame
case "$frame" in *'"id":"edit-once"'*'"optionId":"'"$want_edit"'"'*'"outcome":"selected"'*) ;; *) exit 16 ;; esac
echo '{"jsonrpc":"2.0","id":"edit-always","method":"session/request_permission","params":{"sessionId":"agy-session","toolCall":{"toolCallId":"edit-2","kind":"edit"},"options":[{"kind":"allow_always","optionId":"always"},{"kind":"reject_once","optionId":"deny"}]}}'
read_frame
case "$frame" in *'"id":"edit-always"'*'"optionId":"deny"'*'"outcome":"selected"'*) ;; *) exit 17 ;; esac
echo '{"jsonrpc":"2.0","id":"permission","method":"session/request_permission","params":{"sessionId":"agy-session","toolCall":{"toolCallId":"tool","kind":"execute"},"options":[{"kind":"allow_once","optionId":"allow"},{"kind":"reject_once","optionId":"deny"}]}}'
read_frame
case "$frame" in *'"id":"permission"'*'"optionId":"deny"'*'"outcome":"selected"'*) ;; *) exit 18 ;; esac
echo '{"jsonrpc":"2.0","id":"foreign","method":"session/request_permission","params":{"sessionId":"foreign","toolCall":{"toolCallId":"edit-3","kind":"edit"},"options":[{"kind":"allow_once","optionId":"allow"}]}}'
read_frame
case "$frame" in *'"id":"foreign"'*'"outcome":"cancelled"'*) ;; *) exit 19 ;; esac
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"agy-session","update":{"sessionUpdate":"tool_call_update","toolCallId":"tool","status":"failed"}}}'
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"foreign","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ignored"}}}}'
printf '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"agy-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"%s "}}}}\n' "$report"
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"agy-session","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"report"}}}}'
stop_reason="${AGY_TEST_STOP_REASON:-end_turn}"
if [ -n "${AGY_TEST_USAGE_JSON:-}" ]; then
  printf '{"jsonrpc":"2.0","id":5,"result":{"stopReason":"%s","usage":%s}}\n' "$stop_reason" "$AGY_TEST_USAGE_JSON"
else
  printf '{"jsonrpc":"2.0","id":5,"result":{"stopReason":"%s"}}\n' "$stop_reason"
fi
if [ -n "${AGY_TEST_EXIT_CODE:-}" ]; then
  exit "$AGY_TEST_EXIT_CODE"
fi
# Some servers exit immediately instead of waiting for the client to close stdin.
`

func setupFakeAgy(t *testing.T) (work, mount string) {
	t.Helper()
	work, _ = setup(t, okReply)
	dir := t.TempDir()
	agy := filepath.Join(dir, "agy")
	if err := os.WriteFile(agy, []byte(fakeAgyACPScript), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mount = t.TempDir()
	t.Setenv("AGY_TEST_MOUNT", mount)
	input := strings.NewReader(`{"name":"agy","create":true,"backend":"agy","model":"chosen-model","reasoning_effort":"low"}`)
	var output, stderr strings.Builder
	if code := cmdProfile([]string{"save", "--json"}, input, &output, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	return work, mount
}

func assertAgyAccounting(t *testing.T, label string, rec history.Record, wantUsage *history.TokenUsage) {
	t.Helper()
	if rec.CumulativeUsage != nil {
		t.Fatalf("%s: expected nil CumulativeUsage, got %+v", label, rec.CumulativeUsage)
	}
	if rec.CostUSD != nil || rec.CumulativeCostUSD != nil || rec.CostIsEstimate || rec.Pricing != nil || rec.CostBasis != "" {
		t.Fatalf("%s: expected null USD cost without estimate/pricing, got cost=%v cum=%v est=%v pricing=%v basis=%q",
			label, rec.CostUSD, rec.CumulativeCostUSD, rec.CostIsEstimate, rec.Pricing, rec.CostBasis)
	}
	if rec.CostUnavailable == "" {
		t.Fatalf("%s: expected explicit USD cost provenance reason, got %q", label, rec.CostUnavailable)
	}
	if wantUsage == nil {
		if rec.Usage != nil || rec.UsageSource != "" || rec.UsageScope != "" || rec.UsageUnavailable == "" {
			t.Fatalf("%s: expected unavailable usage, got usage=%+v source=%q scope=%q unavailable=%q",
				label, rec.Usage, rec.UsageSource, rec.UsageScope, rec.UsageUnavailable)
		}
		return
	}
	if rec.Usage == nil || *rec.Usage != *wantUsage {
		t.Fatalf("%s: usage=%+v want=%+v", label, rec.Usage, wantUsage)
	}
	if rec.UsageScope != "run" || rec.UsageSource != "agy_acp_prompt" || rec.UsageUnavailable != "" {
		t.Fatalf("%s: unexpected usage metadata scope=%q source=%q unavailable=%q",
			label, rec.UsageScope, rec.UsageSource, rec.UsageUnavailable)
	}
}

func TestAgyACPProfileRunAndResume(t *testing.T) {
	work, mount := setupFakeAgy(t)
	const (
		freshUsageJSON   = `{"inputTokens":16879,"outputTokens":102,"cachedReadTokens":0,"cachedWriteTokens":0,"thoughtTokens":100,"totalTokens":16981}`
		writeUsageJSON   = `{"inputTokens":100,"outputTokens":25,"cachedReadTokens":40,"cachedWriteTokens":10,"thoughtTokens":5,"totalTokens":175}`
		resumedUsageJSON = `{"inputTokens":2388,"outputTokens":31,"cachedReadTokens":14676,"cachedWriteTokens":0,"thoughtTokens":29,"totalTokens":17095}`
		noThoughtJSON    = `{"inputTokens":10,"outputTokens":5,"cachedReadTokens":20,"cachedWriteTokens":3,"totalTokens":38}`
	)
	runs := []struct {
		name       string
		args       []string
		jsonOut    bool
		write      bool
		stopReason string
		usageJSON  string
		exitCode   string
		wantCode   int
		wantStatus string
		report     string
		denials    int
		wantUsage  *history.TokenUsage
	}{
		{
			name:       "fresh_live_shape",
			args:       []string{"-p", "agy", "-json", "-d", work, "--add-dir", mount, "first task"},
			jsonOut:    true,
			usageJSON:  freshUsageJSON,
			wantCode:   0,
			wantStatus: "ok",
			report:     "new report",
			denials:    4,
			wantUsage:  &history.TokenUsage{Input: 16879, Cached: 0, CacheWrite: 0, Output: 102},
		},
		{
			name:       "fresh_write_cache_write",
			args:       []string{"-p", "agy", "-w", "-d", work, "--add-dir", mount, "write task"},
			write:      true,
			usageJSON:  writeUsageJSON,
			wantCode:   0,
			wantStatus: "ok",
			report:     "new report",
			denials:    3,
			wantUsage:  &history.TokenUsage{Input: 150, Cached: 40, CacheWrite: 10, Output: 25},
		},
		{
			name:       "resume_live_shape",
			args:       []string{"-r", "agy-session", "-json", "next task"},
			jsonOut:    true,
			usageJSON:  resumedUsageJSON,
			wantCode:   0,
			wantStatus: "ok",
			report:     "resumed report",
			denials:    4,
			wantUsage:  &history.TokenUsage{Input: 17064, Cached: 14676, CacheWrite: 0, Output: 31},
		},
		{
			name:       "resume_write_optional_thought_omitted",
			args:       []string{"-r", "agy-session", "-w", "resume write task"},
			write:      true,
			usageJSON:  noThoughtJSON,
			wantCode:   0,
			wantStatus: "ok",
			report:     "resumed report",
			denials:    3,
			wantUsage:  &history.TokenUsage{Input: 33, Cached: 20, CacheWrite: 3, Output: 5},
		},
		{
			name:       "missing_usage_preserves_report",
			args:       []string{"-p", "agy", "-json", "-d", work, "--add-dir", mount, "missing usage task"},
			jsonOut:    true,
			usageJSON:  "",
			wantCode:   0,
			wantStatus: "ok",
			report:     "new report",
			denials:    4,
			wantUsage:  nil,
		},
		{
			name:       "malformed_usage_preserves_report",
			args:       []string{"-r", "agy-session", "-json", "malformed usage task"},
			jsonOut:    true,
			usageJSON:  `"not-an-object"`,
			wantCode:   0,
			wantStatus: "ok",
			report:     "resumed report",
			denials:    4,
			wantUsage:  nil,
		},
		{
			name:       "non_end_turn_rejects_usage",
			args:       []string{"-p", "agy", "-json", "-d", work, "--add-dir", mount, "max tokens task"},
			jsonOut:    true,
			stopReason: "max_tokens",
			usageJSON:  freshUsageJSON,
			wantCode:   1,
			wantStatus: "error",
			report:     "new report",
			denials:    4,
			wantUsage:  nil,
		},
		{
			name:       "nonzero_exit_after_end_turn_rejects_usage",
			args:       []string{"-p", "agy", "-json", "-d", work, "--add-dir", mount, "nonzero exit task"},
			jsonOut:    true,
			usageJSON:  freshUsageJSON,
			exitCode:   "7",
			wantCode:   1,
			wantStatus: "error",
			report:     "new report",
			denials:    4,
			wantUsage:  nil,
		},
	}
	for i, run := range runs {
		if run.write {
			t.Setenv("AGY_TEST_WRITE", "1")
		} else {
			t.Setenv("AGY_TEST_WRITE", "")
		}
		t.Setenv("AGY_TEST_STOP_REASON", run.stopReason)
		t.Setenv("AGY_TEST_USAGE_JSON", run.usageJSON)
		t.Setenv("AGY_TEST_EXIT_CODE", run.exitCode)
		code, out, errOut := runCLI(run.args...)
		if code != run.wantCode {
			t.Fatalf("run %d (%s) code=%d want=%d stdout=%q stderr=%q", i, run.name, code, run.wantCode, out, errOut)
		}
		if run.jsonOut {
			if !strings.Contains(out, `"cost_usd":null`) || strings.Contains(out, `"cumulative_usage"`) {
				t.Fatalf("run %d (%s) unexpected raw JSON accounting: %s", i, run.name, out)
			}
			var got history.Record
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("run %d (%s) decode JSON: %v\n%s", i, run.name, err, out)
			}
			if got.Status != run.wantStatus || got.Result != run.report {
				t.Fatalf("run %d (%s) json status=%q result=%q", i, run.name, got.Status, got.Result)
			}
			assertAgyAccounting(t, run.name+" (json)", got, run.wantUsage)
		} else if !strings.Contains(out, run.report) {
			t.Fatalf("run %d (%s) stdout=%q want %q stderr=%q", i, run.name, out, run.report, errOut)
		}
	}
	records, err := history.Read(history.Path())
	if err != nil || len(records) != len(runs) {
		t.Fatalf("history: %v %v", records, err)
	}
	for i, record := range records {
		if record.Backend != "agy" || record.NativeProtocol != "acp" || record.ObservedModel != "chosen-model" ||
			record.Session != "agy-session" || record.Turns != 1 || record.Denials != runs[i].denials ||
			record.Status != runs[i].wantStatus || record.Result != runs[i].report {
			t.Fatalf("unexpected ACP history[%d] (%s): %+v", i, runs[i].name, record)
		}
		assertAgyAccounting(t, runs[i].name+" (stored)", record, runs[i].wantUsage)
		capture := transcript.Read(transcript.ReadOptions{RunID: record.RunID})
		found := false
		for _, raw := range capture.Events {
			var event transcript.Event
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type == transcript.TypeMessage && event.Role == "assistant" && event.Text == record.Result {
				found = true
			}
		}
		if capture.Availability != transcript.Available || !found {
			t.Fatalf("missing ACP report in transcript: %+v", capture)
		}
	}

	t.Setenv("AGY_TEST_WRITE", "")
	t.Setenv("AGY_TEST_STOP_REASON", "")
	t.Setenv("AGY_TEST_USAGE_JSON", freshUsageJSON)
	t.Setenv("AGY_TEST_EXIT_CODE", "")
	t.Setenv("AGY_TEST_HANG", "1")
	if code, _, err := runCLI("-r", "agy-session", "-t", "2s", "time out"); code != 124 {
		t.Fatalf("timeout code=%d stderr=%q", code, err)
	}
	records, err = history.Read(history.Path())
	if err != nil || len(records) != len(runs)+1 {
		t.Fatalf("history after timeout: %v %v", records, err)
	}
	last := records[len(runs)]
	if last.Status != "timeout" || last.Session != "agy-session" || last.Cleanup != "" {
		t.Fatalf("ACP timeout lost its session or left an owned process: %+v", last)
	}
	assertAgyAccounting(t, "timeout (stored)", last, nil)
}

func TestAgyACPUsageValidationAndOverflow(t *testing.T) {
	work, mount := setupFakeAgy(t)
	cases := []struct {
		name      string
		usageJSON string
		wantUsage *history.TokenUsage
	}{
		{
			name:      "zero_usage_is_valid",
			usageJSON: `{"inputTokens":0,"outputTokens":0,"cachedReadTokens":0,"cachedWriteTokens":0,"thoughtTokens":0,"totalTokens":0}`,
			wantUsage: &history.TokenUsage{Input: 0, Cached: 0, CacheWrite: 0, Output: 0},
		},
		{
			name:      "null_usage",
			usageJSON: `null`,
		},
		{
			name:      "missing_cached_write",
			usageJSON: `{"inputTokens":10,"outputTokens":5,"cachedReadTokens":2,"totalTokens":17}`,
		},
		{
			name:      "null_required_counter",
			usageJSON: `{"inputTokens":10,"outputTokens":5,"cachedReadTokens":null,"cachedWriteTokens":0,"totalTokens":15}`,
		},
		{
			name:      "missing_total",
			usageJSON: `{"inputTokens":10,"outputTokens":5,"cachedReadTokens":0,"cachedWriteTokens":0}`,
		},
		{
			name:      "negative_counter",
			usageJSON: `{"inputTokens":-1,"outputTokens":5,"cachedReadTokens":0,"cachedWriteTokens":0,"totalTokens":4}`,
		},
		{
			name:      "total_mismatch",
			usageJSON: `{"inputTokens":10,"outputTokens":5,"cachedReadTokens":2,"cachedWriteTokens":1,"totalTokens":19}`,
		},
		{
			name:      "negative_thought",
			usageJSON: `{"inputTokens":10,"outputTokens":5,"cachedReadTokens":0,"cachedWriteTokens":0,"thoughtTokens":-1,"totalTokens":15}`,
		},
		{
			name:      "thought_exceeds_output",
			usageJSON: `{"inputTokens":10,"outputTokens":5,"cachedReadTokens":0,"cachedWriteTokens":0,"thoughtTokens":6,"totalTokens":15}`,
		},
		{
			name:      "overflow_input_plus_cached_read",
			usageJSON: `{"inputTokens":9223372036854775807,"outputTokens":0,"cachedReadTokens":1,"cachedWriteTokens":0,"totalTokens":9223372036854775807}`,
		},
		{
			name:      "overflow_input_plus_cached_write",
			usageJSON: `{"inputTokens":9223372036854775806,"outputTokens":0,"cachedReadTokens":1,"cachedWriteTokens":1,"totalTokens":9223372036854775807}`,
		},
		{
			name:      "overflow_input_plus_output",
			usageJSON: `{"inputTokens":9223372036854775807,"outputTokens":1,"cachedReadTokens":0,"cachedWriteTokens":0,"totalTokens":9223372036854775807}`,
		},
		{
			name:      "exceeds_int64",
			usageJSON: `{"inputTokens":9223372036854775808,"outputTokens":0,"cachedReadTokens":0,"cachedWriteTokens":0,"totalTokens":9223372036854775808}`,
		},
		{
			name:      "wrong_field_type",
			usageJSON: `{"inputTokens":"10","outputTokens":5,"cachedReadTokens":0,"cachedWriteTokens":0,"totalTokens":15}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGY_TEST_USAGE_JSON", tc.usageJSON)
			code, out, errOut := runCLI("-p", "agy", "-json", "-d", work, "--add-dir", mount, "task "+tc.name)
			if code != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, out, errOut)
			}
			var got history.Record
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("decode JSON: %v\n%s", err, out)
			}
			if got.Status != "ok" || got.Result != "new report" {
				t.Fatalf("unexpected status=%q result=%q", got.Status, got.Result)
			}
			assertAgyAccounting(t, tc.name+" (json)", got, tc.wantUsage)
		})
	}

	records, err := history.Read(history.Path())
	if err != nil || len(records) != len(cases) {
		t.Fatalf("history len=%d want=%d err=%v", len(records), len(cases), err)
	}
	for i, tc := range cases {
		assertAgyAccounting(t, tc.name+" (stored)", records[i], tc.wantUsage)
	}
}
