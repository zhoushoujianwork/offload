package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/pkg/execution"
)

func TestProfileModelsAgyAndPerRunOverride(t *testing.T) {
	work, _ := setup(t, okReply)
	dir := t.TempDir()
	const script = `#!/bin/sh
set -eu
IFS= read -r frame
case "$frame" in *'"method":"initialize"'*) ;; *) exit 10 ;; esac
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
IFS= read -r frame
case "$frame" in *'"method":"session/new"'*) ;; *) exit 11 ;; esac
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"test","configOptions":[{"id":"model","currentValue":"default","options":[{"name":"Group","options":[{"value":"selected","name":"Selected Model"}]}]}],"models":{"availableModels":[{"modelId":"selected-low"}]}}}'
IFS= read -r frame || exit 0
case "$frame" in *'"method":"session/set_config_option"'*'"value":"selected"'*) ;; *) exit 12 ;; esac
echo '{"jsonrpc":"2.0","id":3,"result":{"configOptions":[{"id":"model","currentValue":"selected"}]}}'
IFS= read -r frame
case "$frame" in *'"method":"session/prompt"'*) ;; *) exit 13 ;; esac
echo '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"test","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"done"}}}}'
echo '{"jsonrpc":"2.0","id":4,"result":{"stopReason":"end_turn"}}'
`
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := config.SaveProfile(config.Path(), "agy", config.Profile{Backend: "agy", Model: "saved-model", Aliases: []string{"ag"}}, true); err != nil {
		t.Fatal(err)
	}
	list := queryModels(t, "ag")
	if list.Profile != "agy" || list.Source != "antigravity-acp" || list.Status != "ok" ||
		list.ConfiguredModel != "saved-model" || list.BackendDefault != "default" ||
		len(list.Models) != 1 || list.Models[0].ID != "selected" || list.Models[0].Name != "Selected Model" {
		t.Fatalf("unexpected catalog: %+v", list)
	}
	code, out, stderr := runCLI("-p", "ag", "-d", work, "-m", list.Models[0].ID, "-json", "test task")
	if code != 0 || !strings.Contains(out, `"observed_model":"selected"`) {
		t.Fatalf("override exit=%d stdout=%s stderr=%s", code, out, stderr)
	}
	if after := queryModels(t, "agy"); after.ConfiguredModel != "saved-model" || after.BackendDefault != "default" {
		t.Fatalf("run changed the profile or harness default: %+v", after)
	}
}

func TestProfileModelsGatewayPaginationAndUnavailable(t *testing.T) {
	setup(t, okReply)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodGet || r.URL.Path != "/gateway/v1/models" || r.Header.Get("Authorization") != "Bearer test-secret":
			http.Error(w, "wrong request", http.StatusBadRequest)
		case r.URL.Query().Get("after_id") == "":
			_, _ = w.Write([]byte(`{"data":[{"id":"first","display_name":"First Model"}],"has_more":true,"last_id":"first"}`))
		case r.URL.Query().Get("after_id") == "first":
			_, _ = w.Write([]byte(`{"data":[{"id":"second"}],"has_more":false}`))
		default:
			http.Error(w, "wrong cursor", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	saveModelsProfile(t, `{"name":"gateway","create":true,"backend":"claude","base_url":"`+server.URL+`/gateway/v1","model":"saved","auth_mode":"token","secret":"test-secret"}`)
	list := queryModels(t, "gateway")
	if list.Status != "ok" || len(list.Models) != 2 || list.Models[0].Name != "First Model" || list.Models[1].ID != "second" {
		t.Fatalf("unexpected gateway catalog: %+v", list)
	}
	server.Close()
	list = queryModels(t, "gateway")
	if list.Status != "unavailable" || list.ConfiguredModel != "saved" || list.Models == nil || len(list.Models) != 0 ||
		list.Reason == "" || strings.Contains(list.Reason, "test-secret") {
		t.Fatalf("unexpected unavailable catalog: %+v", list)
	}
}

func saveModelsProfile(t *testing.T, request string) {
	t.Helper()
	var stdout, stderr strings.Builder
	if status := cmdProfile([]string{"save", "--json"}, strings.NewReader(request), &stdout, &stderr); status != 0 {
		t.Fatal(stderr.String())
	}
}

func queryModels(t *testing.T, profile string) execution.ProfileModels {
	t.Helper()
	code, out, stderr := runCLI("profile", "models", profile, "--json")
	var result execution.ProfileModels
	if err := json.Unmarshal([]byte(out), &result); code != 0 || err != nil {
		t.Fatalf("query exit=%d error=%v stdout=%s stderr=%s", code, err, out, stderr)
	}
	return result
}
