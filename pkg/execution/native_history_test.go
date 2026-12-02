package execution

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const historySession = "f72b85cc-d77e-4c90-a03e-a9a86a628c44"
const historyAt = "2026-12-02T09:00:00Z"

func historyEnvironment(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env, err := NewEnvironmentAt(filepath.Join(dir, "environment"))
	if err != nil {
		t.Fatal(err)
	}
	return env.Root
}

func writeHistory(t *testing.T, root, path, data string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNativeHistoryClaude(t *testing.T) {
	root := historyEnvironment(t)
	path := "claude/projects/work/" + historySession + ".jsonl"
	prefix := `,"sessionId":"` + historySession + `","timestamp":"` + historyAt + `","message":`
	raw := strings.Join([]string{
		`{"type":"user"` + prefix + `{"role":"user","content":"question one"}}`,
		`{"type":"user"` + prefix + `{"role":"user","content":[{"type":"tool_result","content":"secret output"}]}}`,
		`{"type":"assistant"` + prefix + `{"role":"assistant","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"private reasoning"},{"type":"text","text":"visible answer"}]}}`,
		`{"type":"user","sessionId":"` + historySession + `","timestamp":"2026-12-02T09:01:00Z","message":{"role":"user","content":"question two"}}`,
		`{"type":`,
	}, "\n")
	writeHistory(t, root, path, raw)
	opts := NativeHistoryOptions{EnvironmentDirectory: root, Backend: "claude"}
	items, err := ReadNativeHistory(t.Context(), opts)
	if err != nil || len(items) != 2 || items[0].Request != "question two" || items[0].Status != "pending" ||
		items[1].Request != "question one" || items[1].Response != "visible answer" || items[1].Status != "completed" {
		t.Fatalf("unexpected Claude turns: %+v, %v", items, err)
	}
	opts.Since, _ = time.Parse(time.RFC3339, "2026-12-02T09:00:30Z")
	opts.Limit = 1
	items, err = ReadNativeHistory(t.Context(), opts)
	if err != nil || len(items) != 1 || items[0].Request != "question two" {
		t.Fatalf("unexpected scoped Claude turns: %+v, %v", items, err)
	}
}

func TestNativeHistoryCodex(t *testing.T) {
	root := historyEnvironment(t)
	path := "codex/sessions/2026/12/02/rollout-2026-12-02T09-00-00-" + historySession + ".jsonl"
	prefix := `{"type":"event_msg","timestamp":"` + historyAt + `","payload":`
	raw := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"` + historySession + `"}}`,
		prefix + `{"type":"task_started","turn_id":"turn-1"}}`,
		prefix + `{"type":"user_message","message":"question"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"internal instructions"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}}`,
		prefix + `{"type":"task_complete","turn_id":"turn-1"}}`,
		"",
	}, "\n")
	writeHistory(t, root, path, raw)
	items, err := ReadNativeHistory(t.Context(), NativeHistoryOptions{EnvironmentDirectory: root, Backend: "codex"})
	if err != nil || len(items) != 1 || items[0].Request != "question" || items[0].Response != "answer" || items[0].Status != "completed" {
		t.Fatalf("unexpected Codex turn: %+v, %v", items, err)
	}
}

func TestNativeHistoryRejectsUnsafeLocationAndHonorsCancellation(t *testing.T) {
	root := historyEnvironment(t)
	dir := filepath.Join(root, "claude", "projects", "sandbox")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("not a native session"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, historySession+".jsonl")); err != nil {
		t.Fatal(err)
	}
	opts := NativeHistoryOptions{EnvironmentDirectory: root, Backend: "claude"}
	if result, err := ReadNativeHistory(t.Context(), opts); err == nil || result != nil {
		t.Fatalf("unsafe history was accepted: %+v, %v", result, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ReadNativeHistory(ctx, opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
