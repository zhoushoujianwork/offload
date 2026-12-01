package execution

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// OFFLOAD_TURN_INPUT_LIVE names a configured Claude or Codex profile. The run
// calls its model: a message added while a command runs must reach the turn.
func TestTurnInputLive(t *testing.T) {
	name := os.Getenv("OFFLOAD_TURN_INPUT_LIVE")
	if name == "" {
		t.Skip("explicit native acceptance only")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(filepath.Join(home, ".config/offload/config.json"), name)
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	environment, err := NewEnvironmentAt(filepath.Join(parent, "owned"))
	if err != nil {
		t.Fatal(err)
	}
	timeout := 3 * time.Minute
	added := make(chan error, 1)
	var add func(string) error
	request := Request{
		EnvironmentDirectory: environment.Root, Directory: environment.Workspace,
		Task:    "Run the shell command `sleep 12`. When it has finished, answer the question I ask while it runs. If I asked none, reply NO QUESTION.",
		Native:  &NativeControls{CallerContext: true, CodexAppServer: cfg.Profile.Backend == "codex", PermissionMode: "bypassPermissions"},
		Timeout: &timeout,
		OnEvent: func(e RawEvent) error {
			if line := string(e.Data); os.Getenv("OFFLOAD_TURN_INPUT_LIVE_EVENTS") == "1" && !strings.Contains(line, `"stream_event"`) {
				t.Logf("%s %.600s", time.Now().Format("15:04:05.0"), line)
			}
			return nil
		},
		OnTurnInput: func(f func(string) error) {
			add = f
			time.Sleep(6 * time.Second) // The command is running by now.
			added <- f("Question: what is 17+25? Give the number.")
		},
	}
	result, err := client.Run(context.Background(), request)
	if err != nil || result.Status != "ok" {
		t.Fatalf("status=%s report=%q error=%v detail=%s stderr=%s", result.Status, result.Report, err, result.Error, result.NativeStderr)
	}
	if err := <-added; err != nil {
		t.Fatalf("the added message was refused: %v", err)
	}
	if !strings.Contains(result.Report, "42") {
		t.Fatalf("the added message did not reach the turn: %q", result.Report)
	}
	if err := add("too late"); err == nil {
		t.Fatal("input was accepted after the run")
	}
	t.Logf("profile=%s backend=%s model=%s report=%q", result.Profile, result.Backend, result.ObservedModel, result.Report)
}
