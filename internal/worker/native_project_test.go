package worker

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNativeProjectSeparatesClaudeAccessFromDiscovery(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "workspace")
	outside := filepath.Join(root, "business")
	o := Opts{
		Dir: dir, EnvironmentDirectory: root, AddDirs: []string{outside},
		Native: &NativeControls{CallerContext: true, NativeProject: true},
	}
	args := buildArgs(o, "prompt.md")
	at := slices.Index(args, "--setting-sources")
	if at < 0 || args[at+1] != "project" || slices.Contains(args, "--bare") || slices.Contains(args, "--add-dir") {
		t.Fatalf("unexpected Claude arguments: %v", args)
	}
	at = slices.Index(args, "--settings")
	if at < 0 || !json.Valid([]byte(args[at+1])) {
		t.Fatalf("missing settings: %v", args)
	}
	var settings struct {
		DisableAllHooks bool `json:"disableAllHooks"`
		Permissions     struct {
			AdditionalDirectories []string `json:"additionalDirectories"`
		} `json:"permissions"`
		Excludes []string `json:"claudeMdExcludes"`
	}
	if err := json.Unmarshal([]byte(args[at+1]), &settings); err != nil {
		t.Fatal(err)
	}
	if !settings.DisableAllHooks || !slices.Equal(settings.Permissions.AdditionalDirectories, []string{outside}) ||
		!slices.Contains(settings.Excludes, filepath.Join(root, "CLAUDE.md")) {
		t.Fatalf("unexpected native project settings: %+v", settings)
	}
}

func TestNativeCodexProjectConstrainsDiscovery(t *testing.T) {
	o := Opts{Dir: "/owned/workspace", Native: &NativeControls{CallerContext: true, CodexAppServer: true, NativeProject: true}}
	args := buildCodexAppServerArgs(o)
	params := appServerThreadParams(o, nil)
	settings := params["config"].(map[string]any)
	if !slices.Contains(args, `project_root_markers=["AGENTS.md"]`) || settings["project_doc_max_bytes"] != 32768 ||
		!slices.Equal(settings["project_root_markers"].([]string), []string{"AGENTS.md"}) {
		t.Fatalf("native project discovery escapes the owned directory: %v %v", args, params)
	}
}

func TestSharedWorkspaceScopedHarnessOptions(t *testing.T) {
	claude := Opts{Dir: "/agent/workspace", AddDirs: []string{"/skills/evaluate"},
		Native: &NativeControls{CallerContext: true, SharedWorkspace: true, PermissionMode: "dontAsk"}}
	if err := claude.Native.Validate("claude", "", false); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(hostClaudeArgs(claude, "/instructions"), " ")
	for _, want := range []string{"--tools Read", "--permission-mode dontAsk", "claudeMdExcludes", "/agent/workspace/CLAUDE.md"} {
		if !strings.Contains(args, want) {
			t.Fatalf("missing %q in %s", want, args)
		}
	}
	if strings.Contains(args, "--add-dir") || strings.Contains(args, "--setting-sources project") {
		t.Fatalf("scoped turn enabled project discovery: %s", args)
	}
	codex := Opts{Dir: "/agent/workspace",
		Native: &NativeControls{CallerContext: true, SharedWorkspace: true, CodexAppServer: true, PermissionMode: "bypassPermissions"}}
	if err := codex.Native.Validate("codex", "", false); err != nil {
		t.Fatal(err)
	}
	params := appServerThreadParams(codex, nil)
	if params["sandbox"] != "read-only" || params["config"].(map[string]any)["project_doc_max_bytes"] != 0 {
		t.Fatalf("unexpected scoped App Server turn: %v", params)
	}
}
