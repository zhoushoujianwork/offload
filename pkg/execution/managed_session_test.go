//go:build darwin || linux

package execution

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedSessionContinuationAndUncertainTurn(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	pool, err := NewManagedModelPool(ManagedModelClient{}, ManagedPoolConfig{
		DefaultModel: "claude-example",
		Accounts:     []ManagedAccount{{ID: "selected", Models: []string{"claude-example"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := OpenManagedSession(dir, pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	calls := 0
	invoke := func(_ context.Context, account string, request json.RawMessage) (json.RawMessage, error) {
		calls++
		if account != "selected" || !strings.Contains(string(request), "first question") {
			t.Fatal("session did not pin the account and history")
		}
		if calls > 1 {
			if !strings.Contains(string(request), "first answer") {
				t.Fatal("successful assistant reply is missing from continuation")
			}
			return nil, errors.New("simulated provider failure")
		}
		return json.RawMessage(`{"model":"claude-observed","stop_reason":"end_turn","content":[{"type":"text","text":"first answer"}]}`), nil
	}
	got, err := session.run(ctx, "first question", ManagedTurn{MaxTokens: 100}, invoke)
	if err != nil || got.ObservedModel != "claude-observed" {
		t.Fatalf("first turn failed: %v", err)
	}
	session, err = OpenManagedSession(dir, pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.run(ctx, "second question", ManagedTurn{MaxTokens: 100}, invoke); err == nil {
		t.Fatal("provider failure was hidden")
	}
	if _, err := session.run(ctx, "retry", ManagedTurn{MaxTokens: 100}, invoke); err == nil || calls != 2 {
		t.Fatal("an uncertain turn was replayed")
	}
}
