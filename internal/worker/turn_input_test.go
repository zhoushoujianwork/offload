package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// turnInputClaude stands in for `claude --input-format stream-json`: one
// result for each input line, until the end of input.
func turnInputClaude(t *testing.T) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "input")
	bin = filepath.Join(dir, "claude")
	script := fmt.Sprintf(`#!/bin/sh
log=%q
printf '%%s\n' "$*" > "$log.args"
printf '%%s\n' '{"type":"system","subtype":"init","session_id":"s-input"}'
IFS= read -r line; printf '%%s\n' "$line" >> "$log"
sleep 0.3
printf '%%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"ONE","session_id":"s-input","num_turns":2,"total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3}}'
while IFS= read -r line; do
  printf '%%s\n' "$line" >> "$log"
  printf '%%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"LATE","session_id":"s-input","num_turns":1,"total_cost_usd":0.03,"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":30}}'
done
`, log)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func TestClaudeTurnInputIsAnsweredInAFurtherTurnOfTheSameRun(t *testing.T) {
	bin, log := turnInputClaude(t)
	o := testOpts(t)
	o.Native = &NativeControls{CallerContext: true, PermissionMode: "bypassPermissions"}
	added := make(chan [2]error, 1)
	var add func(string) error
	o.OnTurnInput = func(f func(string) error) {
		add = f
		added <- [2]error{f("second"), f("third")} // Both arrive while the first turn runs.
	}
	a := runAttempt(context.Background(), bin, o, "", fakeToken, o.Timeout, nil, hooks{})
	if a.runErr != nil || a.cause != nil || a.s.Result == nil {
		t.Fatalf("%+v", a)
	}
	if errs := <-added; errs[0] != nil || errs[1] != nil {
		t.Fatalf("input was refused: %v", errs)
	}
	r := a.s.Result
	if r.Result != "ONE\n\nLATE" || r.IsError || r.NumTurns != 3 || r.CostUSD == nil || *r.CostUSD != 0.03 {
		t.Fatalf("results were not joined: %+v", r)
	}
	if u, reason := decodeClaudeUsage(r.RawUsage); u == nil || u.Input != 11+33 || u.Output != 22 || u.Cached != 33 {
		t.Fatalf("usage was not summed: %+v %s", u, reason)
	}
	if err := add("after the run"); !errors.Is(err, ErrTurnClosed) {
		t.Fatalf("input after the run returned %v", err)
	}
	args, _ := os.ReadFile(log + ".args")
	if !strings.Contains(string(args), "--input-format stream-json") {
		t.Fatalf("stream input was not requested: %s", args)
	}
	// Nothing is written while a turn runs: the two messages wait for the
	// first result and then form one user message.
	lines := strings.Split(strings.TrimSpace(string(mustRead(t, log))), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"text":"inspect"`) {
		t.Fatalf("got input %q", lines)
	}
	if !strings.Contains(lines[1], `"role":"user"`) || !strings.Contains(lines[1], `[{"text":"second","type":"text"},{"text":"third","type":"text"}]`) {
		t.Fatalf("held messages were written as %s", lines[1])
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestClaudeWithoutTurnInputKeepsPlainInput(t *testing.T) {
	o := testOpts(t)
	o.Native = &NativeControls{CallerContext: true}
	if args := strings.Join(hostClaudeArgs(o, ""), " "); strings.Contains(args, "--input-format") {
		t.Fatalf("stream input was requested: %s", args)
	}
	if got := string(hostClaudeInput(o)); got != "inspect" {
		t.Fatalf("input is %q", got)
	}
}

func TestMergeClaudeResultsKeepsAnEarlierFailure(t *testing.T) {
	s := parseStream([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"boom","errors":["first failed"],"usage":{"input_tokens":1,"output_tokens":1}}
{"type":"result","subtype":"success","is_error":false,"result":"fine","usage":null}`))
	if s.Result == nil || !s.Result.IsError || s.Result.Subtype != "error_during_execution" || s.Result.Result != "boom\n\nfine" || len(s.Result.Errors) != 1 {
		t.Fatalf("%+v", s.Result)
	}
	if u, _ := decodeClaudeUsage(s.Result.RawUsage); u != nil {
		t.Fatalf("usage with an unreadable part was reported: %+v", u)
	}
}

func TestTurnInputRejectsEmptyAndOversizedText(t *testing.T) {
	c := &claudeTurnInput{w: nopWriteCloser{}}
	for _, text := range []string{"", "  \n", strings.Repeat("x", MaxTurnInput+1)} {
		if err := c.add(text); err == nil || errors.Is(err, ErrTurnClosed) {
			t.Fatalf("add(%d bytes) returned %v", len(text), err)
		}
	}
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

func TestCodexAppServerTurnInputSteersTheRunningTurn(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		refused        bool
	}{
		{name: "accepted", response: `{\"id\":$id,\"result\":{\"turnId\":\"turn-native\"}}`},
		{name: "refused", response: `{\"id\":$id,\"error\":{\"code\":-32600,\"message\":\"no active turn to steer\"}}`, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			skillRoot := t.TempDir()
			skill := filepath.Join(skillRoot, "SKILL.md")
			if err := os.WriteFile(skill, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			tail := `printf '%s\n' '{"method":"turn/started","params":{"threadId":"thread-native","turn":{"id":"turn-native"}}}'
read_frame
id=$(printf '%s' "$frame" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
printf '%s\n' "` + tc.response + `"
printf '%s\n' '{"method":"turn/completed","params":{"threadId":"thread-native","turn":{"id":"turn-native","status":"completed","items":[{"id":"item","type":"agentMessage","text":"done"}],"error":null}}}'`
			bin, log := appServerFixture(t, skill, tail)
			o := appServerOpts(t, skillRoot)
			o.Native.JSONSchema = ""
			added := make(chan error, 1)
			var add func(string) error
			o.OnTurnInput = func(f func(string) error) { add = f; added <- f("also this") }
			a := runAttempt(context.Background(), bin, o, "", "", o.Timeout, nil, hooks{})
			if a.runErr != nil || a.s.Result == nil || a.s.Result.Result != "done" {
				t.Fatalf("%+v", a)
			}
			select {
			case err := <-added:
				if tc.refused != errors.Is(err, ErrTurnClosed) || !tc.refused && err != nil {
					t.Fatalf("add returned %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("add did not return")
			}
			if err := add("after the turn"); !errors.Is(err, ErrTurnClosed) {
				t.Fatalf("input after the turn returned %v", err)
			}
			requests := string(mustRead(t, log))
			for _, want := range []string{`"method":"turn/steer"`, `"expectedTurnId":"turn-native"`, `"threadId":"thread-native"`, `"text":"also this"`} {
				if !strings.Contains(requests, want) {
					t.Fatalf("missing %s in %s", want, requests)
				}
			}
			if strings.Contains(requests, "after the turn") {
				t.Fatal("input was written after the turn ended")
			}
		})
	}
}
