package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/runevents"
	"github.com/zhoushoujianwork/offload/pkg/execution"
)

func TestModelFirstGatewayLifecycleAndDefault(t *testing.T) {
	work, native := setup(t, okReply)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/legacy/v1/models":
			_, _ = fmt.Fprint(w, `{"data":[{"id":"other-model","display_name":"Other Model"}]}`)
		case "/east/v1/models":
			_, _ = fmt.Fprint(w, `{"data":[{"id":"claude-opus-5.5","display_name":"Claude Opus 5.5"}]}`)
		case "/west/v1/models":
			_, _ = fmt.Fprint(w, `{"data":[{"id":"claude-opus-5-5","display_name":"Claude Opus 5.5"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gateway.Close()
	legacy := `{"default":"old","caller_models":{"codex":"claude:other-model"},"profiles":{"old":{"base_url":%q,"token":"legacy-private","model":"other-model"}}}`
	if err := os.WriteFile(config.Path(), []byte(fmt.Sprintf(legacy, gateway.URL+"/legacy")), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"east", "west"} {
		request := fmt.Sprintf(`{"name":%q,"create":true,"base_url":%q,"auth_mode":"token","secret":%q}`,
			name, gateway.URL+"/"+name, name+"-private")
		code, out, errText := runProfileCLI([]string{"models", "gateway", "save", "--json"}, request)
		if code != 0 || strings.Contains(out+errText, name+"-private") {
			t.Fatalf("save %s: status=%d, output was not a redacted success", name, code)
		}
	}
	checkAvailability := func(want int) {
		t.Helper()
		code, out, errText := runCLI("models", "--json")
		var catalog struct {
			Models []struct {
				ID          string
				LegacyAlias string `json:"legacy_alias"`
				Available   int
				Providers   int
			}
		}
		err := json.Unmarshal([]byte(out), &catalog)
		if code != 0 || err != nil {
			t.Fatalf("model catalog: status=%d decode=%v stderr=%s", code, err, errText)
		}
		if strings.Contains(out+errText, "-private") {
			t.Fatal("model catalog disclosed a configured secret")
		}
		for _, model := range catalog.Models {
			if model.ID == "claude:claude-opus-5.5" {
				t.Fatalf("duplicate Claude Opus 5.5 option: %+v", model)
			}
		}
		for _, model := range catalog.Models {
			if model.ID == "claude:claude-opus-5-5" && model.Available == want && model.Providers == want {
				if model.LegacyAlias != "claude-opus-5.5" {
					t.Fatalf("picker cannot resolve the previous Claude Opus 5.5 ID: %+v", model)
				}
				return
			}
		}
		if want != 0 {
			t.Fatalf("expected %d available providers, got %+v", want, catalog.Models)
		}
		for _, model := range catalog.Models {
			if model.ID == "claude:claude-opus-5-5" && model.Available != 0 {
				t.Fatalf("disabled providers are still eligible: %+v", model)
			}
		}
	}
	cliOK := func(args ...string) string {
		t.Helper()
		code, out, errText := runCLI(args...)
		if code != 0 {
			t.Fatalf("%v: status=%d stderr=%s", args, code, errText)
		}
		return out
	}
	checkAvailability(0)
	var accountCatalog struct {
		Models          []struct{ ID string }
		AllowedModelIDs []string `json:"allowed_model_ids"`
	}
	if err := json.Unmarshal([]byte(cliOK("models", "account", "catalog", "gateway:east", "--json", "--refresh")),
		&accountCatalog); err != nil || len(accountCatalog.Models) != 1 ||
		accountCatalog.Models[0].ID != "claude:claude-opus-5-5" || len(accountCatalog.AllowedModelIDs) != 0 {
		t.Fatalf("new account did not expose its unchecked catalog: %+v, %v", accountCatalog, err)
	}
	setTestAccountModels(t, "gateway:east", "East gateway", "claude:claude-opus-5-5")
	setTestAccountModels(t, "gateway:west", "", "claude:claude-opus-5-5")
	setTestAccountModels(t, "gateway:old", "", "claude:other-model")
	checkAvailability(2)
	setTestAccountModels(t, "gateway:east", "East gateway")
	checkAvailability(1)
	setTestAccountModels(t, "gateway:east", "Renamed east gateway", "claude:claude-opus-5-5")
	checkAvailability(2)
	cliOK("models", "default", "claude:claude-opus-5.5", "--json")
	if code, _, _ := runCLI("models", "default", "--caller", "codex", "claude:other-model"); code == 0 {
		t.Fatal("per-caller default update was accepted")
	}
	var run history.Record
	if err := json.Unmarshal([]byte(cliOK("--caller", "codex", "-json", "-d", work, "run with the model default")), &run); err != nil {
		t.Fatal(err)
	}
	if run.RequestedModel != "claude-opus-5.5" || run.ModelRouteID != "claude:claude-opus-5-5" || run.ModelProviderID == "" {
		t.Fatalf("routing metadata missing: requested=%q route=%q provider=%q", run.RequestedModel, run.ModelRouteID, run.ModelProviderID)
	}
	cliOK("models", "gateway", "disable", "east", "--json")
	checkAvailability(1)
	cliOK("-json", "-d", work, "run with one account paused")
	payload, err := os.ReadFile(native)
	if err != nil || !strings.Contains(string(payload), "token=west-private") || !strings.Contains(string(payload), "model=claude-opus-5-5") {
		t.Fatal("new task did not use the remaining account")
	}
	cliOK("models", "gateway", "disable", "west", "--json")
	checkAvailability(0)
	if err := os.Remove(native); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runCLI("-json", "-d", work, "do not change to another model"); code == 0 {
		t.Fatal("exhausted model accepted the task")
	}
	if _, err := os.Stat(native); !os.IsNotExist(err) {
		t.Fatal("worker launched despite an empty selected model pool")
	}
	cliOK("models", "gateway", "enable", "east", "--json")
	checkAvailability(1)
	cliOK("-json", "-d", work, "run with the account enabled again")
	ctx := context.Background()
	result, err := execution.RunModel(ctx, config.Path(), execution.Request{Task: "SDK model run", Directory: work, Caller: "codex"})
	if err != nil || result.ModelBinding == nil || result.ModelBinding.ProviderID != "gateway:east" || result.ModelBinding.RawModelID != "claude-opus-5.5" {
		t.Fatalf("SDK did not select the enabled gateway: binding=%+v err=%v", result.ModelBinding, err)
	}
	cliOK("models", "gateway", "enable", "west", "--json")
	cliOK("models", "gateway", "disable", "east", "--json")
	if _, err := execution.RunModel(ctx, config.Path(), execution.Request{
		Task: "SDK continuation", Directory: work, ModelBinding: result.ModelBinding,
	}); err == nil {
		t.Fatal("SDK continuation changed accounts when its bound account was paused")
	}
	cliOK("models", "gateway", "enable", "east", "--json")
	resumed, err := execution.RunModel(ctx, config.Path(), execution.Request{
		Task: "SDK continuation", Directory: work, ModelBinding: result.ModelBinding,
	})
	if err != nil || resumed.ModelBinding == nil || resumed.ModelBinding.ProviderID != "gateway:east" || resumed.ModelBinding.RawModelID != "claude-opus-5.5" {
		t.Fatalf("SDK did not continue on the original account: binding=%+v err=%v", resumed.ModelBinding, err)
	}
	var explicit history.Record
	if err := json.Unmarshal([]byte(cliOK("--caller", "claude", "--model", "claude:other-model",
		"-json", "-d", work, "use a model chosen for this task")), &explicit); err != nil {
		t.Fatal(err)
	}
	if explicit.ModelRouteID != "claude:other-model" || explicit.ModelProviderID != "gateway:old" {
		t.Fatal("explicit model selection did not override the global default")
	}
	cliOK("-p", "old", "-json", "-d", work, "invoke an old pinned profile")
	payload, err = os.ReadFile(native)
	if err != nil || !strings.Contains(string(payload), "model=other-model") {
		t.Fatal("explicit legacy Profile no longer overrides the model default")
	}
}

func setTestAccountModels(t *testing.T, id, displayName string, models ...string) {
	t.Helper()
	if models == nil {
		models = []string{}
	}
	payload, err := json.Marshal(map[string]any{
		"id": id, "display_name": displayName, "allowed_model_ids": models,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runProfileCLI([]string{"models", "account", "save", "--json"}, string(payload))
	var saved struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	}
	if err := json.Unmarshal([]byte(out), &saved); code != 0 || err != nil {
		t.Fatalf("save account %q: status=%d decode=%v stderr=%s", id, code, err, stderr)
	}
	if saved.ID != id || saved.DisplayName != displayName {
		t.Fatalf("setting the account display name changed the session identity: %+v", saved)
	}
}

func TestModelFirstRetryKeepsModelAndEventEnvelope(t *testing.T) {
	work, _ := setup(t, okReply)
	if err := os.WriteFile(config.Path(), []byte(`{"profiles":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"same-model"}]}`)
	}))
	defer gateway.Close()
	for _, name := range []string{"a", "b"} {
		request := fmt.Sprintf(`{"name":%q,"create":true,"base_url":%q,"auth_mode":"token","secret":%q}`,
			name, gateway.URL+"/"+name, "token-"+name)
		if code, _, errText := runProfileCLI([]string{"models", "gateway", "save", "--json"}, request); code != 0 {
			t.Fatalf("could not register mock gateway: %s", errText)
		}
		setTestAccountModels(t, "gateway:"+name, "", "claude:same-model")
	}
	script := `#!/bin/sh
cat >/dev/null
printf '%s\n' "$ANTHROPIC_AUTH_TOKEN" >> "$MODEL_TEST_LOG"
if [ "$ANTHROPIC_AUTH_TOKEN" = token-a ]; then
  if [ -n "$MODEL_TEST_TOOL" ]; then
    printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool-1","name":"Bash","input":{}}]}}'
  fi
  printf '%s\n' '{"type":"result","is_error":true,"error_code":"insufficient_quota","num_turns":0,"result":"Quota exceeded."}'
else
  printf '%s\n' '{"type":"result","is_error":false,"num_turns":1,"session_id":"fallback-session","result":"ok"}'
fi
`
	if err := os.WriteFile(os.Getenv("OFFLOAD_CLAUDE"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	invocations := filepath.Join(t.TempDir(), "attempts")
	t.Setenv("MODEL_TEST_LOG", invocations)
	events := filepath.Join(t.TempDir(), "events.jsonl")
	code, out, stderr := runCLI("--model", "same-model", "-d", work, "-json", "--events-file", events, "test fallback")
	var result history.Record
	if err := json.Unmarshal([]byte(out), &result); code != 0 || err != nil {
		t.Fatalf("routed run: code=%d decode=%v stderr=%s", code, err, stderr)
	}
	if result.ModelProviderID != "gateway:b" || result.RequestedModel != "same-model" || len(result.ProfileSwitches) != 1 {
		t.Fatalf("missing same-model switch: %+v", result.ProfileSwitches)
	}
	eventLines, err := os.ReadFile(events)
	if err != nil {
		t.Fatal(err)
	}
	var starts, finals int
	for _, line := range strings.Split(strings.TrimSpace(string(eventLines)), "\n") {
		var event runevents.Event
		if err := json.Unmarshal([]byte(line), &event); err != nil || event.RunID != result.RunID {
			t.Fatalf("unexpected event envelope: %s", line)
		}
		switch event.Type {
		case "start":
			starts++
		case "final":
			finals++
		}
	}
	if starts != 1 || finals != 1 {
		t.Fatalf("expected one logical start/final, got %d/%d", starts, finals)
	}
	code, out, stderr = runCLI("resume", "--id", result.RunID, "--json")
	var resumed history.Record
	if err := json.Unmarshal([]byte(out), &resumed); code != 0 || err != nil || resumed.ModelProviderID != "gateway:b" {
		t.Fatalf("CLI continuation did not keep the original account: code=%d decode=%v stderr=%s", code, err, stderr)
	}
	if code, _, errText := runCLI("models", "gateway", "disable", "b"); code != 0 {
		t.Fatalf("pause gateway: %s", errText)
	}
	if code, _, _ := runCLI("-r", result.Session, "-json", "try paused account"); code == 0 {
		t.Fatal("CLI continuation failed over to a different account")
	}
	if code, _, errText := runCLI("models", "gateway", "enable", "b"); code != 0 {
		t.Fatalf("activate gateway: %s", errText)
	}
	if err := os.Remove(invocations); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("MODEL_TEST_TOOL", "1")
	if code, _, _ := runCLI("-m", "claude:same-model", "-d", work, "-json", "record tool activity"); code == 0 {
		t.Fatal("task succeeded unexpectedly after tool activity and quota failure")
	}
	got, err := os.ReadFile(invocations)
	if err != nil || string(got) != "token-a\n" {
		t.Fatalf("task with observed work was replayed: attempts=%q err=%v", got, err)
	}
}

func TestSDKPinsModelProviderWithoutFallback(t *testing.T) {
	work, record := setup(t, okReply)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"data":[{"id":"same-model"}]}`)
	}))
	defer gateway.Close()
	configure := func(disabled bool) {
		t.Helper()
		cfg := fmt.Sprintf(`{"profiles":{"east":{"base_url":%q,"token":"east-test-secret","disabled":%t},"west":{"base_url":%q,"token":"west-test-secret"}}}`, gateway.URL+"/east", disabled, gateway.URL+"/west")
		if err := os.WriteFile(config.Path(), []byte(cfg), 0600); err != nil {
			t.Fatal(err)
		}
	}
	configure(false)
	setTestAccountModels(t, "gateway:east", "", "claude:same-model")
	setTestAccountModels(t, "gateway:west", "West gateway", "claude:same-model")
	req := execution.Request{Task: "isolated SDK task", Directory: work, Model: "claude:same-model",
		ToolsDisabled: true, Native: &execution.NativeControls{CallerContext: true, Extraction: true}}
	pairs, err := execution.ListModelProviders(t.Context(), config.Path(), req, false)
	raw, _ := json.Marshal(pairs)
	if err != nil || len(pairs) != 2 || strings.Contains(string(raw), "test-secret") || strings.Contains(string(raw), gateway.URL) {
		t.Fatalf("unexpected redacted catalog: pair count %d, error %v", len(pairs), err)
	}
	for _, pair := range pairs {
		if pair.ProviderID == "gateway:west" && pair.ProviderName != "West gateway" {
			t.Fatalf("SDK did not report the edited provider display name: %+v", pair)
		}
	}
	req.ProviderID = "gateway:west"
	res, err := execution.RunModel(t.Context(), config.Path(), req)
	if err != nil || res.ModelBinding == nil || res.ModelBinding.ProviderID != req.ProviderID {
		t.Fatalf("pinned run: binding=%+v error=%v", res.ModelBinding, err)
	}
	data, _ := os.ReadFile(record)
	if !strings.Contains(string(data), "token=west-test-secret") || !strings.Contains(string(data), "--safe-mode") {
		t.Fatal("pinned run did not use west in extraction mode")
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	req.ModelBinding = res.ModelBinding
	req.ProviderID = "gateway:east"
	if _, err := execution.RunModel(t.Context(), config.Path(), req); err == nil {
		t.Fatal("continuation accepted a conflicting provider")
	}
	req.ModelBinding = nil
	setTestAccountModels(t, "gateway:east", "")
	if _, err := execution.RunModel(t.Context(), config.Path(), req); !errors.Is(err, execution.ErrModelProviderUnavailable) {
		t.Fatalf("provider with the selected model unchecked: %v", err)
	}
	setTestAccountModels(t, "gateway:east", "", "claude:same-model")
	configure(true)
	if _, err := execution.RunModel(t.Context(), config.Path(), req); !errors.Is(err, execution.ErrModelProviderUnavailable) {
		t.Fatalf("disabled provider: %v", err)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("a worker was launched with a conflicting or disabled provider")
	}
	req.ProviderID = ""
	res, err = execution.RunModel(t.Context(), config.Path(), req)
	if err != nil || res.ModelBinding == nil || res.ModelBinding.ProviderID != "gateway:west" {
		t.Fatalf("automatic routing did not use west: binding=%+v error=%v", res.ModelBinding, err)
	}
}
