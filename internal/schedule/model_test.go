package schedule

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestValidateModelIDIsSyntaxOnly(t *testing.T) {
	for _, ok := range []string{
		"", // no model chosen
		"claude-sonnet-4-5",
		"gpt-5.5",
		"claude-opus-4-1[1m]",
		"anthropic/claude-sonnet-4",  // backend-qualified
		"codex:gpt-5.5",              // backend-qualified with another separator
		"acct-1/models/gemini-3-pro", // path-like raw ID from a gateway
		"deepseek-ai/DeepSeek-V3.1",  // raw ID that contains a slash
		strings.Repeat("a", MaxModelIDLen),
	} {
		if err := ValidateModelID(ok); err != nil {
			t.Errorf("ValidateModelID(%q) = %v, want nil", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"space":         "claude sonnet",
		"leading flag":  "-p",
		"double dash":   "--prefer",
		"tab":           "gpt\t5",
		"newline":       "gpt\n5",
		"nul":           "gpt\x005",
		"escape":        "gpt\x1b[0m",
		"unicode space": "gpt 5",
		"invalid utf8":  "gpt\xff",
		"too long":      strings.Repeat("a", MaxModelIDLen+1),
	} {
		if err := ValidateModelID(bad); err == nil {
			t.Errorf("%s: ValidateModelID(%q) accepted", name, bad)
		}
	}
}

func hasFlag(args []string, flag string) bool { return slices.Contains(args, flag) }

func flagValue(args []string, flag string) (string, bool) {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1], true
	}
	return "", false
}

// A task chooses its route only through the fields it stores: BuildArgs never adds a profile, a
// preference or a caller on its own.
func TestBuildArgsRouteIsOnlyWhatTheTaskStores(t *testing.T) {
	base := Task{ID: "t-1", Dir: "/w", Policy: "default"}
	cases := []struct {
		name           string
		profile, model string
		wantP, wantM   string // "" means the flag must be absent
	}{
		{"default inherits", "", "", "", ""},
		{"model only routes by model", "", "claude-sonnet-4-5", "", "claude-sonnet-4-5"},
		{"qualified model only", "", "anthropic/claude-sonnet-4", "", "anthropic/claude-sonnet-4"},
		{"profile only keeps the pin", "cheap", "", "cheap", ""},
		{"profile and model keeps the pinned override", "cheap", "m-2", "cheap", "m-2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			task := base
			task.Profile, task.Model = c.profile, c.model
			task.RouteModel = c.profile == "" && c.model != ""
			args := BuildArgs(&task, "r1")
			modelFlag := "-m"
			if task.RouteModel {
				modelFlag = "--model"
			}
			for flag, want := range map[string]string{"-p": c.wantP, modelFlag: c.wantM} {
				got, present := flagValue(args, flag)
				if (want != "") != present || got != want {
					t.Errorf("%s = %q (present=%v), want %q in %v", flag, got, present, want, args)
				}
			}
			for _, never := range []string{"--prefer", "--caller", "-caller", "--profile"} {
				if hasFlag(args, never) {
					t.Errorf("BuildArgs added %s on its own: %v", never, args)
				}
			}
			if v, _ := flagValue(args, "--caller-run-id"); v != "sched:t-1:r1" {
				t.Errorf("caller-run-id = %q", v)
			}
			if v, _ := flagValue(args, "--execution-policy"); v != "default" {
				t.Errorf("execution policy = %q", v)
			}
		})
	}
}

// A model-only run keeps every other option, in particular the execution policy and tool limits.
func TestBuildArgsModelOnlyKeepsExecutionOptions(t *testing.T) {
	task := &Task{ID: "t-2", Dir: "/w", Model: "gpt-5.5", RouteModel: true, Policy: "managed-development", Write: true, Timeout: "10m", Idle: "2m",
		Sandbox: "workspace-write", AllowedTools: "Read", DisallowedTools: "Bash", OnUnsupportedTools: "ignore", NoSalvage: true,
		ToolsDisabled: true, AddDirs: []string{"/abs/lib"}}
	args := strings.Join(BuildArgs(task, "r9"), " ")
	for _, want := range []string{"--model gpt-5.5", "--execution-policy managed-development", "-t 10m", "-idle 2m", "--codex-sandbox workspace-write",
		"--allowed-tools Read", "--disallowed-tools Bash", "--on-unsupported-tools ignore", "-w", "--no-salvage", "--tools-disabled", "--add-dir /abs/lib"} {
		if !strings.Contains(args, want) {
			t.Errorf("%q missing %q", args, want)
		}
	}
	if strings.Contains(args, "-p ") {
		t.Errorf("model-only task pinned a profile: %q", args)
	}
}

func TestLegacyModelOnlyTaskKeepsItsProfileOverride(t *testing.T) {
	var task Task
	if err := json.Unmarshal([]byte(`{"id":"old","model":"old-model","dir":"/w","policy":"default"}`), &task); err != nil {
		t.Fatal(err)
	}
	args := BuildArgs(&task, "r1")
	if !slices.Contains(args, "--legacy-model-override") {
		t.Fatalf("stored override would change routes: %v", args)
	}
}

// Tasks stored before model routing existed load unchanged and run with the same arguments.
func TestLegacyStoredTasksKeepTheirMeaning(t *testing.T) {
	cases := map[string]struct {
		json         string
		profile, mdl string
		wantArgs     string
		notWant      []string
	}{
		"profile and model": {
			json:    `{"id":"t-old1","prompt":"p","dir":"/w","profile":"cheap","model":"m-2","write":true,"execution_policy":"managed-development","timeout":"5m","schedule":{"kind":"every","expr":"1h","timezone":"UTC"},"misfire":"skip","paused":false,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","consecutive_failures":0}`,
			profile: "cheap", mdl: "m-2",
			wantArgs: "-p cheap -m m-2 -t 5m",
		},
		"profile only": {
			json:    `{"id":"t-old2","prompt":"p","dir":"/w","profile":"cheap","execution_policy":"default","schedule":{"kind":"every","expr":"1h","timezone":"UTC"},"misfire":"skip","paused":false,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","consecutive_failures":0}`,
			profile: "cheap", wantArgs: "-p cheap", notWant: []string{"-m "},
		},
		"neither": {
			json:     `{"id":"t-old3","prompt":"p","dir":"/w","execution_policy":"default","schedule":{"kind":"every","expr":"1h","timezone":"UTC"},"misfire":"skip","paused":false,"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","consecutive_failures":0}`,
			wantArgs: "--execution-policy default", notWant: []string{"-p ", "-m "},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			st := NewStore(t.TempDir())
			var id struct{ ID string }
			if err := json.Unmarshal([]byte(c.json), &id); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(st.Root+"/tasks", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(st.taskPath(id.ID), []byte(c.json), 0o600); err != nil {
				t.Fatal(err)
			}
			task, err := st.Find(id.ID)
			if err != nil {
				t.Fatal(err)
			}
			if task.Profile != c.profile || task.Model != c.mdl {
				t.Fatalf("loaded profile=%q model=%q", task.Profile, task.Model)
			}
			args := strings.Join(BuildArgs(task, "r1"), " ")
			if !strings.Contains(args, c.wantArgs) || !strings.Contains(args, "--execution-policy "+task.Policy) {
				t.Errorf("args %q missing %q or policy %q", args, c.wantArgs, task.Policy)
			}
			for _, n := range c.notWant {
				if strings.Contains(args, n) {
					t.Errorf("args %q must not contain %q", args, n)
				}
			}
			// Saving again must not invent a profile or a model, nor drop a stored one.
			if err := st.Save(task); err != nil {
				t.Fatal(err)
			}
			again, err := st.Load(id.ID)
			if err != nil || again.Profile != c.profile || again.Model != c.mdl || again.Policy != task.Policy || again.Timeout != task.Timeout {
				t.Fatalf("round trip changed the task: %+v err=%v", again, err)
			}
			raw, _ := os.ReadFile(st.taskPath(id.ID))
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if _, has := fields["profile"]; has != (c.profile != "") {
				t.Errorf("profile key present=%v for stored profile %q", has, c.profile)
			}
			if _, has := fields["model"]; has != (c.mdl != "") {
				t.Errorf("model key present=%v for stored model %q", has, c.mdl)
			}
		})
	}
}
