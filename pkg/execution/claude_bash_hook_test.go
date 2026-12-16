package execution

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClaudeNativeProjectBashHook(t *testing.T) {
	t.Run("protocol", func(t *testing.T) {
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(t.TempDir(), "claude-fixture")
		writeHookFixture(t, exe, "#!/bin/sh\nexec "+quoteHookFixture(binary)+" -test.run=^TestClaudeHookHelperProcess$ -- \"$@\"\n", 0700)
		t.Setenv("OFFLOAD_TEST_CLAUDE_HOOK_HELPER", "1")
		runClaudeHookFixture(t, exe, false)
	})
	t.Run("installed Claude", func(t *testing.T) {
		exe := os.Getenv("OFFLOAD_TEST_CLAUDE_HOOK_CLI")
		if exe == "" {
			t.Skip("set OFFLOAD_TEST_CLAUDE_HOOK_CLI to an absolute Claude Code executable")
		}
		runClaudeHookFixture(t, exe, true)
	})
}

const callerHookScript = `set -eu
input=$(cat)
test "$HOOK_FIXTURE_TOKEN" = synthetic-only
printf 'token-ok\n' >> caller-marker
case "$input" in
  *denied-marker*)
    printf '%s\n' '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny"}}'
    ;;
esac
`

func writeHookFixture(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func quoteHookFixture(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

type hookFixtureObject = map[string]any

func runClaudeHookFixture(t *testing.T, exe string, realCLI bool) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, "claude-config"))
	t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	dir := filepath.Join(root, "project")
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0700); err != nil {
		t.Fatal(err)
	}
	settings := `{"env":{"HOOK_PROJECT_VALUE":"project-settings"},
		"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"touch project-marker"}]}],
		"SessionStart":[{"hooks":[{"type":"command","command":"touch project-start-marker"}]}]}}`
	writeHookFixture(t, filepath.Join(dir, ".claude/settings.json"), settings, 0600)
	script := filepath.Join(root, "hook.sh")
	writeHookFixture(t, script, callerHookScript, 0600)
	server := httptest.NewServer(http.HandlerFunc(claudeHookModel))
	t.Cleanup(server.Close)
	client, err := New(Config{ProfileName: "claude-bash-hook", Profile: Profile{
		Backend: "claude", BaseURL: server.URL, Token: "mock-credential", Model: "claude-sonnet-4-6",
	}})
	if err != nil {
		t.Fatal(err)
	}
	timeout := 25 * time.Second
	var controlFrameObserved bool
	result, err := client.Run(context.Background(), Request{
		Directory: dir, Task: "Execute the two fixture tool calls.", Timeout: &timeout,
		ProcessEnvironment: &ProcessEnvironment{Set: map[string]string{"HOOK_FIXTURE_TOKEN": "synthetic-only"}},
		Native: &NativeControls{
			Executable: exe, CallerContext: true, NativeProject: true, PermissionMode: "bypassPermissions",
			PreToolUseBashHook: &BashPreToolUseHook{Command: "/bin/sh", Args: []string{script}},
		},
		OnEvent: func(event RawEvent) error {
			var head struct{ Type string }
			if json.Unmarshal(event.Data, &head) == nil && strings.HasPrefix(head.Type, "control_") {
				controlFrameObserved = true
			}
			return nil
		},
	})
	if err != nil || result.ExitCode != 0 || result.Report != "fixture complete" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if controlFrameObserved {
		t.Fatal("private Claude control traffic reached the event observer")
	}
	calls, err := os.ReadFile(filepath.Join(dir, "caller-marker"))
	if err != nil || string(calls) != "token-ok\ntoken-ok\n" {
		t.Fatalf("hook did not see the process environment for both calls: %q, %v", calls, err)
	}
	allowed, err := os.ReadFile(filepath.Join(dir, "allowed-marker"))
	if err != nil || string(allowed) != "project-settings" {
		t.Fatalf("allowed Bash did not see project settings: %q, %v", allowed, err)
	}
	for _, marker := range []string{"denied-marker", "project-marker", "project-start-marker"} {
		if _, err := os.Stat(filepath.Join(dir, marker)); !os.IsNotExist(err) {
			t.Errorf("unexpected marker %s (%v), realCLI=%t", marker, err, realCLI)
		}
	}
}

// The mock backend deterministically requests a permitted Bash call, a denied
// Bash call, and then a final response. No model service or credential is used.
func claudeHookModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/messages") {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"input_tokens":50}`)
		return
	}
	var req struct {
		Messages []struct{ Content json.RawMessage }
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	var results []hookFixtureObject
	for _, message := range req.Messages {
		var blocks []hookFixtureObject
		if json.Unmarshal(message.Content, &blocks) == nil {
			for _, block := range blocks {
				if block["type"] == "tool_result" {
					results = append(results, block)
				}
			}
		}
	}
	block := hookFixtureObject{"type": "text", "text": ""}
	delta := hookFixtureObject{"type": "text_delta", "text": "fixture complete"}
	stop := "end_turn"
	switch len(results) {
	case 0, 1:
		command := `printf '%s' "$HOOK_PROJECT_VALUE" > allowed-marker`
		id := "toolu_allow"
		if len(results) == 1 {
			if results[0]["is_error"] == true {
				http.Error(w, "allowed command failed", http.StatusBadRequest)
				return
			}
			command, id = "touch denied-marker", "toolu_deny"
		}
		input, _ := json.Marshal(hookFixtureObject{"command": command, "description": "Check Bash hook"})
		block = hookFixtureObject{"type": "tool_use", "id": id, "name": "Bash", "input": hookFixtureObject{}}
		delta = hookFixtureObject{"type": "input_json_delta", "partial_json": string(input)}
		stop = "tool_use"
	default:
		denied := results[len(results)-1]
		if denied["is_error"] != true || !strings.Contains(fmt.Sprint(denied["content"]), "caller Bash hook denied this command") {
			http.Error(w, "Bash denial was not enforced", http.StatusBadRequest)
			return
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []hookFixtureObject{
		{"type": "message_start", "message": hookFixtureObject{
			"id": "msg_hook_fixture", "type": "message", "role": "assistant", "model": "claude-sonnet-4-6",
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": hookFixtureObject{"input_tokens": 50, "output_tokens": 0},
		}},
		{"type": "content_block_start", "index": 0, "content_block": block},
		{"type": "content_block_delta", "index": 0, "delta": delta},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": hookFixtureObject{"stop_reason": stop, "stop_sequence": nil}, "usage": hookFixtureObject{"output_tokens": 30}},
		{"type": "message_stop"},
	} {
		data, _ := json.Marshal(event)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
	}
}

func TestClaudeHookHelperProcess(t *testing.T) {
	if os.Getenv("OFFLOAD_TEST_CLAUDE_HOOK_HELPER") != "1" {
		return
	}
	// Exit directly: the fixture protocol reserves stdout for Claude frames.
	os.Exit(runClaudeHookHelper(os.Args, os.Stdin, os.Stdout))
}

func runClaudeHookHelper(args []string, input io.Reader, output io.Writer) int {
	if len(args) == 2 && args[1] == "--version" {
		return 0
	}
	values := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		values[args[i]] = args[i+1]
	}
	var settings hookFixtureObject
	if values["--setting-sources"] != "project" || values["--input-format"] != "stream-json" ||
		json.Unmarshal([]byte(values["--settings"]), &settings) != nil || settings["disableAllHooks"] != true ||
		settings["hooks"] != nil {
		return 10
	}

	decoder, encoder := json.NewDecoder(input), json.NewEncoder(output)
	var init struct {
		Type      string
		RequestID string `json:"request_id"`
		Request   struct {
			Subtype string
			Hooks   struct {
				PreToolUse []struct {
					Matcher         string
					HookCallbackIDs []string `json:"hookCallbackIds"`
				}
			}
		}
	}
	if decoder.Decode(&init) != nil || init.Type != "control_request" || init.Request.Subtype != "initialize" ||
		len(init.Request.Hooks.PreToolUse) != 1 || init.Request.Hooks.PreToolUse[0].Matcher != "Bash" ||
		len(init.Request.Hooks.PreToolUse[0].HookCallbackIDs) != 1 {
		return 11
	}
	if encoder.Encode(hookFixtureObject{"type": "control_response", "response": hookFixtureObject{
		"subtype": "success", "request_id": init.RequestID, "response": hookFixtureObject{"hooks_applied": true},
	}}) != nil {
		return 12
	}
	var prompt struct{ Type string }
	if decoder.Decode(&prompt) != nil || prompt.Type != "user" {
		return 13
	}
	for _, name := range []string{"allowed-marker", "denied-marker"} {
		if encoder.Encode(hookFixtureObject{"type": "control_request", "request_id": name, "request": hookFixtureObject{
			"subtype": "hook_callback", "callback_id": init.Request.Hooks.PreToolUse[0].HookCallbackIDs[0],
			"input": hookFixtureObject{"hook_event_name": "PreToolUse", "tool_name": "Bash",
				"tool_input": hookFixtureObject{"command": "touch " + name}},
		}}) != nil {
			return 14
		}
		var reply struct {
			Type     string
			Response struct {
				Subtype   string
				RequestID string `json:"request_id"`
				Result    struct {
					Hook struct{ PermissionDecision string } `json:"hookSpecificOutput"`
				} `json:"response"`
			}
		}
		if decoder.Decode(&reply) != nil || reply.Type != "control_response" || reply.Response.RequestID != name ||
			reply.Response.Subtype != "success" || (reply.Response.Result.Hook.PermissionDecision == "deny") != (name == "denied-marker") {
			return 15
		}
		if name == "allowed-marker" {
			if err := os.WriteFile(name, []byte("project-settings"), 0600); err != nil {
				return 16
			}
		}
	}
	if encoder.Encode(hookFixtureObject{"type": "result", "subtype": "success", "result": "fixture complete"}) != nil {
		return 17
	}
	// Output closes only after Offload consumes the result and closes stdin.
	if err := decoder.Decode(new(any)); err != io.EOF {
		return 18
	}
	return 0
}
