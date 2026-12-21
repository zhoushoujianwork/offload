package execution

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestManagedAccountDefaultsAndOverrides(t *testing.T) {
	pool, err := NewManagedModelPool(ManagedModelClient{}, ManagedPoolConfig{
		DefaultModel: "model-a", DefaultAccount: "first",
		Accounts: []ManagedAccount{
			{ID: "first", Models: []string{"model-a"}},
			{ID: "second", Models: []string{"model-a", "model-b"}},
			{ID: "third", Models: []string{"model-b"}},
			{ID: "disabled", Models: []string{"model-a"}, Disabled: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct {
		in, want ManagedModelSelection
	}{
		{ManagedModelSelection{}, ManagedModelSelection{Account: "first", Model: "model-a"}},
		{ManagedModelSelection{Account: "second"}, ManagedModelSelection{Account: "second", Model: "model-a"}},
		{ManagedModelSelection{Model: "model-b"}, ManagedModelSelection{Account: "second", Model: "model-b"}},
		{ManagedModelSelection{Model: "model-b"}, ManagedModelSelection{Account: "third", Model: "model-b"}},
	} {
		got, err := pool.Select(pair.in)
		if err != nil || got != pair.want {
			t.Fatalf("select %+v = %+v, %v, want %+v", pair.in, got, err, pair.want)
		}
	}
	if _, err := pool.Select(ManagedModelSelection{Account: "disabled"}); !errors.Is(err, ErrModelProviderUnavailable) {
		t.Fatalf("disabled explicit account must fail closed: %v", err)
	}
}

func TestManagedTurnToolRunsLocallyAndPinsAccount(t *testing.T) {
	calls := 0
	tools := 0
	turn := ManagedTurn{
		MaxTokens: 80,
		Messages:  []ManagedMessage{{Role: "user", Content: json.RawMessage(`"check"`)}},
		Tools:     []ManagedTool{{Name: "local_lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		CallTool: func(_ context.Context, name string, input json.RawMessage) (string, error) {
			tools++
			if name != "local_lookup" || string(input) != `{"id":1}` {
				t.Fatal("unexpected local tool arguments")
			}
			return "local evidence", nil
		},
	}
	invoke := func(_ context.Context, account string, raw json.RawMessage) (json.RawMessage, error) {
		calls++
		if account != "bound-account" {
			t.Fatal("account changed mid-turn")
		}
		if calls == 1 {
			return json.RawMessage(`{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"tool-1","name":"local_lookup","input":{"id":1}}]}`), nil
		}
		if !strings.Contains(string(raw), "local evidence") {
			t.Fatal("tool result not sent back")
		}
		return json.RawMessage(`{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}`), nil
	}
	got, err := runManagedTurn(context.Background(), ManagedModelSelection{Account: "bound-account", Model: "claude-example"}, turn, invoke)
	if err != nil || got.Text != "done" || len(got.Messages) != 4 || calls != 2 || tools != 1 {
		t.Fatalf("managed turn failed: %v, %+v, calls=%d, tools=%d", err, got, calls, tools)
	}
}
