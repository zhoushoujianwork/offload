package worker

import (
	"encoding/json"
	"path/filepath"
	"slices"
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
