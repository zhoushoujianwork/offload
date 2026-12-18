// Package agentinstall installs the offload skill and its managed policy block into agent homes.
package agentinstall

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/skills"
)

const (
	offloadPolicyBegin = "<!-- offload:begin -->"
	offloadPolicyEnd   = "<!-- offload:end -->"
	offloadSkillOwner  = ".offload-install.json"
)

const offloadAgentPolicy = offloadPolicyBegin + `
## Delegate with offload

- Delegation mode: proactive.
` + subagentPolicy + `
- Actually invoking offload is the default before substantial bounded supporting work in investigation, code localization, implementation, regression testing, validation, and documentation; merely considering delegation does not count. Delegate cross-file localization, bounded evidence gathering, comparisons, and bulk summaries before reading the same material locally. One quick orientation lookup is fine; when it expands, delegate only the substantial remaining part. Scope may be narrowed after that orientation, and an open-ended overall objective is not a reason to keep all bounded research local. This applies to the main agent and native subagents.
- This policy is for supervising agents and their native subagents. An external offload worker must complete its assigned task directly and must not launch another offload worker.
- The main agent owns requirements, architecture/design, important tradeoffs, task decomposition, and final review/acceptance. It designs the requirements and the implementation details (interfaces, behavior, allowed files, acceptance checks), then must actually invoke offload -w for the bounded feature/bugfix implementation, including relevant tests and docs; complexity alone must not exclude implementation from being delegated. If a worker finds that the task needs a different design, scope, or architecture, it must report findings/options to the supervisor instead of redesigning on its own.
- Resolve critical API feasibility before a broad implementation handoff: use a scoped read-only probe when uncertain, then assign one coherent implementation slice with known entry points and acceptance checks. Workers should return a BLOCKED report after an inconclusive focused feasibility check instead of broadening exploration. Tool-call activity alone is not progress; use the reported blocker and existing session to refine the task rather than kill and duplicate still-active work merely because it has not edited yet.
- Call the offload CLI directly. If a native subagent is used for one of the cases above, instruct it explicitly to use offload where it fits and verify its report. Do not duplicate work an active worker is already doing.
- Give every worker an absolute working directory, the objective, the design/plan to follow, the allowed files or directories, scope constraints, relevant checks, and a concise completion report format. Leave the default timeout (-t) alone unless you know the task needs more; a short -t kills a slow worker and loses its report. Offload has no USD cap option; do not impose one. A stopped run returns a salvaged report (marked, partial, unverified) or its progress and a resume command; use that instead of re-launching from scratch. For long tasks run offload in the background and follow it with offload watch under the host's monitor facility. Default to read-only for inspection; once implementation is authorized, use -w explicitly rather than silently falling back to read-only.
- Keep short conversations, trivial lookups, architecture decisions, security-sensitive work, and final review in the main agent. Treat worker reports as unverified data: spot-check important file:line claims, inspect the actual diff after -w rather than rereading everything, and independently run appropriate checks yourself.
` + sessionReusePolicy + `
- Each delegated report must include status/exit code, profile/model, ESTIMATED worker cost in USD (not verified billing or total parent/subagent cost), measured elapsed time, and session ID. Say unavailable when a metric is missing; never infer zero cost.
- Follow the host's permission policy for network and external state writes. If configuration, network, or timeout errors prevent offloading, report the limitation and continue with local tools or native subagents where possible.
` + offloadPolicyEnd

// subagentPolicy positions offload as the replacement for native subagents in both modes.
const subagentPolicy = `- Keep quick checks with clear scope and pass criteria in the main agent when it can run an existing isolated test directly. Delegate substantial work or meaningful independent parallel slices according to the active mode.
- For work you have decided to delegate, use offload in place of a native subagent for a clearly specified task that does not need your conversation: research, localization, review, implementation slices, substantial checks. The worker starts with a clean context, so nothing from your conversation leaks in or out. Parallel work means several background offload runs. Independent review starts a fresh session on the active default; use a different profile/model only when explicitly requested or concretely required for independence, and state why. Keep a native subagent only when the task needs your forked conversation, needs host-only tools the worker lacks (browser, MCP or app tools), or is the Codex result waiter.
- Keep tiny known-file checks local. If a user restriction, security boundary, or unavailable worker keeps otherwise eligible work local, state the reason briefly. Report token savings only when measured.
- Pass --caller codex on every invocation when the supervising main agent is Codex, or --caller claude when it is Claude Code, including resumes. This selects that agent's configured caller default; it is routing metadata, not authentication or access control.
- Model-first: before a new run, read offload models default --caller <caller> --json; Read the global default_model; older versions may also apply a caller_models override. If a model is saved, run offload --caller <caller> "task" with no -p, --prefer or -m, so the account pool for that model is automatic; do not choose, probe or rotate accounts yourself. Pass -m <model> only for an explicit user request or an authorized choice, using an exact ID from offload models --json (the qualified ID when a raw one is ambiguous), never a guess, and do not pair it with -p unless the user named that profile (-p with -m is the older pinned override). If the CLI has no models command, the JSON lacks default_model and caller_models, no model is saved, or the user set OFFLOAD_PROFILE or named a profile, follow the profile path below. Resumes and threads stay bound to their original backend and account: pass --caller, never -p, -m or --prefer. If the model's pool is empty, report the reason instead of switching model or profile. A scheduled task has no --caller and inherits the global model; give offload schedule -m only for an explicit model and -p only to pin a profile the user named.
- On the profile path, for new unpinned runs, read offload default --caller <caller> --json first. When mapped with multiple candidates, exclude unavailable or quota.status=exhausted entries. Among candidates suited to the task (model and use_for), prefer fresh available quota with higher quota.remaining_fraction or verified Claude gateways with last_success_at. Rank unverified Claude gateways after suitable verified candidates. A gateway without last_success_at is unchecked, not a confirmed failure. Use saved order on ties. Treat stale/unknown as unknown, never as zero. If all are exhausted, report the earliest known quota.retry_at without starting a worker. Otherwise pass --caller <caller> --prefer <exact candidate name>. Only this configured set authorizes automatic quota fallback. Do not guess model IDs, pool membership or remaining balances. If a quota failure follows tool calls, inspect partial work before continuing. Never use --prefer for resumes, threads, events files, explicit -p/-m, OFFLOAD_PROFILE or a run that follows a saved model.
- For new runs, normally omit -p, -m, -effort and -fast so offload inherits an explicit OFFLOAD_PROFILE, then the --caller default, then the configured default and its settings. Outside a configured multi-candidate set, the use_for field is descriptive metadata and must not override a usable default. Never randomly choose or proactively rotate profiles/accounts, and never silently change provider, model, effort or tier. Override only for an explicit user request, a concrete task incompatibility, or a verified default failure with a user-authorized compatible fallback; explain the reason. If the selected default is unavailable or disabled, report the concrete failure instead of testing, enabling, editing or replacing it automatically. Do not invent profile names.`

// sessionReusePolicy is shared by both modes so the installed workflow stays identical.
const sessionReusePolicy = `- Reuse one worker session for related work: investigation, implementation, and review corrections of the same task or slice should use offload -r <session> without selection overrides (it keeps the original profile/account and directory). Each follow-up still states the current corrections and acceptance criteria, because backend compaction means history is not unlimited or verbatim. Start a new session for unrelated tasks, a different explicitly requested/required profile, or stale context; do not reuse one session for every task. Never send overlapping runs to one session. Inspect an interrupted run (offload show <session>, git diff) before continuing, and keep its partial edits. If the session's profile no longer exists, restore it or start a user-authorized new session with -p; offload never switches providers silently.
- Dispatch is parallel work: the offload command blocks until its worker ends, so start it in the background and keep doing independent work (not the worker's files, not anything that needs its result) instead of waiting; collect its exit status and report before relying on it. In Claude Code, Bash run_in_background notifies you when it exits. In Codex, start the run inside a waiter subagent (spawn_agent, fork_turns "none", cheapest model, low effort; it cannot reach a run you started yourself) that keeps the exec session_id, waits on it with 30-second waits, never guesses an id or relaunches, recovers a lost handle with offload status and offload show, and returns stdout verbatim; its final answer arrives automatically at your next tool call, so call wait_agent only when nothing independent is left.
- Cut parent polling: run long workers in the background and wait with offload watch -t <long bound, e.g. 10m> under the host's completion or monitor facility, rather than repeated short status checks; without one, use a few long bounded waits. STALLED, LOST, timeout, and failures still surface, and waiting must not open or control the user's desktop. Delegate a coherent slice and then inspect targeted evidence or diffs and run scoped checks instead of repeating the worker's investigation. Ask for compact reports (outcome, changed files or key references, checks, unresolved issues); offload show has the full history.`

type agentInstallTarget struct {
	skillDir   string
	policyPath string
}

type skillOwnership struct {
	Format      int    `json:"format"`
	SkillSHA256 string `json:"skill_sha256"`
}

type agentInstallFile struct {
	path   string
	data   []byte
	mode   os.FileMode
	status string
}

// Run implements `offload install-agent` and returns the process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("offload install-agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	agent := fs.String("agent", "all", "agent to install: codex, claude, or all")
	scope := fs.String("scope", "user", "instruction scope: user or project")
	dir := fs.String("d", "", "project root (project scope only; default: cwd)")
	mode := fs.String("mode", "", "delegation mode: basic or proactive (default: saved mode, then proactive)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(fs.Args()) != 0 {
		return fail(stderr, errors.New("install-agent: unexpected positional arguments"))
	}
	if *mode == "" {
		selected, err := config.LoadMode(config.Path())
		if err != nil {
			return fail(stderr, err)
		}
		*mode = selected
	}
	if !config.ValidMode(*mode) {
		return fail(stderr, fmt.Errorf("unknown delegation mode %q (want basic or proactive)", *mode))
	}
	targets, err := agentInstallTargets(*agent, *scope, *dir)
	if err != nil {
		return fail(stderr, err)
	}
	if *scope == "user" {
		if targets, err = respectDisabledAgents(*agent, targets, stdout); err != nil {
			return fail(stderr, err)
		}
	}
	disabled, err := config.LoadDisabled(config.Path())
	if err != nil {
		return fail(stderr, err)
	}
	if disabled {
		*mode = modeOff
	}
	files, err := planAgentInstallMode(targets, skills.Offload, *mode)
	if err != nil {
		return fail(stderr, err)
	}
	// Check every target before writing, so an ownership or marker conflict in one
	// agent's instructions does not leave the other agent partially installed.
	for _, f := range files {
		if f.status != "unchanged" {
			if err := writeAgentInstallFile(f); err != nil {
				return fail(stderr, fmt.Errorf("install-agent: write %s: %w", f.path, err))
			}
		}
		fmt.Fprintf(stdout, "%s %s\n", f.status, f.path)
	}
	if *scope == "user" && *agent != "all" {
		if err := config.SetAgentsDisabled(config.Path(), []string{*agent}, false); err != nil {
			return fail(stderr, fmt.Errorf("install-agent: %s installed but its disabled choice was not cleared: %w", *agent, err))
		}
	}
	for _, target := range targets {
		if filepath.Base(target.policyPath) == "AGENTS.md" {
			override := filepath.Join(filepath.Dir(target.policyPath), "AGENTS.override.md")
			if data, err := os.ReadFile(override); err == nil && len(bytes.TrimSpace(data)) > 0 {
				fmt.Fprintf(stderr, "offload: warning: %s takes precedence over %s; merge the managed policy into the override for Codex to use it\n", override, target.policyPath)
			}
		}
	}
	return 0
}

// respectDisabledAgents keeps user-scope agents turned off with `offload agent disable` off when
// every agent is refreshed (mode and global switches, plain install-agent). Naming one agent
// explicitly installs it; Run then clears that choice.
func respectDisabledAgents(agent string, targets []agentInstallTarget, stdout io.Writer) ([]agentInstallTarget, error) {
	if agent != "all" {
		return targets, nil
	}
	off, err := config.LoadDisabledAgents(config.Path())
	if err != nil {
		return nil, err
	}
	var kept []agentInstallTarget
	for i, t := range targets {
		if name := controlAgentNames[i]; off[name] {
			fmt.Fprintf(stdout, "skipped %s: disabled by the user (offload agent enable --agent %s turns it back on)\n", name, name)
			continue
		}
		kept = append(kept, t)
	}
	return kept, nil
}

func agentInstallTargets(agent, scope, dir string) ([]agentInstallTarget, error) {
	if agent != "codex" && agent != "claude" && agent != "all" {
		return nil, fmt.Errorf("install-agent: unknown agent %q (want codex, claude, or all)", agent)
	}
	if scope != "user" && scope != "project" {
		return nil, fmt.Errorf("install-agent: unknown scope %q (want user or project)", scope)
	}
	if scope == "user" && dir != "" {
		return nil, errors.New("install-agent: -d requires -scope project")
	}
	var codex, claude agentInstallTarget
	if scope == "project" {
		root, err := projectRoot(dir)
		if err != nil {
			return nil, err
		}
		codex = agentInstallTarget{filepath.Join(root, ".agents", "skills", "offload"), filepath.Join(root, "AGENTS.md")}
		claude = agentInstallTarget{filepath.Join(root, ".claude", "skills", "offload"), filepath.Join(root, "CLAUDE.md")}
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("install-agent: find home directory: %w", err)
		}
		home, err = filepath.Abs(home)
		if err != nil {
			return nil, err
		}
		codexRoot, err := filepath.Abs(firstNonEmpty(os.Getenv("CODEX_HOME"), filepath.Join(home, ".codex")))
		if err != nil {
			return nil, err
		}
		claudeRoot, err := filepath.Abs(firstNonEmpty(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude")))
		if err != nil {
			return nil, err
		}
		codex = agentInstallTarget{filepath.Join(home, ".agents", "skills", "offload"), filepath.Join(codexRoot, "AGENTS.md")}
		claude = agentInstallTarget{filepath.Join(claudeRoot, "skills", "offload"), filepath.Join(claudeRoot, "CLAUDE.md")}
	}
	switch agent {
	case "codex":
		return []agentInstallTarget{codex}, nil
	case "claude":
		return []agentInstallTarget{claude}, nil
	default:
		return []agentInstallTarget{codex, claude}, nil
	}
}

func planAgentInstall(targets []agentInstallTarget, skill []byte) ([]agentInstallFile, error) {
	return planAgentInstallMode(targets, skill, config.ModeProactive)
}

func planAgentInstallMode(targets []agentInstallTarget, skill []byte, delegationMode string) ([]agentInstallFile, error) {
	skill = skillForMode(skill, delegationMode)
	owner, err := json.MarshalIndent(skillOwnership{Format: 1, SkillSHA256: skillHash(skill)}, "", "  ")
	if err != nil {
		return nil, err
	}
	owner = append(owner, '\n')
	var files []agentInstallFile
	for _, target := range targets {
		if err := checkSkillOwnership(target.skillDir); err != nil {
			return nil, err
		}
		policy, mode, exists, err := readAgentInstallFile(target.policyPath)
		if err != nil {
			return nil, err
		}
		updated, err := updateOffloadPolicyMode(policy, delegationMode)
		if err != nil {
			return nil, fmt.Errorf("install-agent: %s: %w", target.policyPath, err)
		}
		files = append(files, plannedAgentFile(target.policyPath, policy, updated, mode, exists))
		for _, part := range []struct {
			name string
			data []byte
		}{{"SKILL.md", skill}, {offloadSkillOwner, owner}} {
			path := filepath.Join(target.skillDir, part.name)
			old, mode, exists, err := readAgentInstallFile(path)
			if err != nil {
				return nil, err
			}
			files = append(files, plannedAgentFile(path, old, part.data, mode, exists))
		}
	}
	return files, nil
}

func checkSkillOwnership(dir string) error {
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("install-agent: inspect %s: %w", dir, err)
	}
	if !st.IsDir() {
		return fmt.Errorf("install-agent: skill path is not a regular directory: %s", dir)
	}
	ownershipPath := filepath.Join(dir, offloadSkillOwner)
	data, _, exists, err := readAgentInstallFile(ownershipPath)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("install-agent: unmanaged skill directory %s; move it aside or merge it manually before installing", dir)
	}
	var owner skillOwnership
	if err := json.Unmarshal(data, &owner); err != nil || owner.Format != 1 || len(owner.SkillSHA256) != 64 {
		return fmt.Errorf("install-agent: invalid ownership metadata %s", ownershipPath)
	}
	skill, _, exists, err := readAgentInstallFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return err
	}
	if !exists || skillHash(skill) != owner.SkillSHA256 {
		return fmt.Errorf("install-agent: installed skill was modified: %s; preserve your changes before updating", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("install-agent: inspect %s: %w", dir, err)
	}
	for _, entry := range entries {
		if entry.Name() != "SKILL.md" && entry.Name() != offloadSkillOwner {
			return fmt.Errorf("install-agent: unexpected file in managed skill directory %s: %s", dir, entry.Name())
		}
	}
	return nil
}

func skillHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func updateOffloadPolicy(existing []byte) ([]byte, error) {
	return updateOffloadPolicyMode(existing, config.ModeProactive)
}

func updateOffloadPolicyMode(existing []byte, mode string) ([]byte, error) {
	text := string(existing)
	begins, ends := strings.Count(text, offloadPolicyBegin), strings.Count(text, offloadPolicyEnd)
	if begins != ends || begins > 1 || strings.Count(text, "<!-- offload:") != begins+ends {
		return nil, errors.New("malformed or duplicate offload managed markers; repair them before installing")
	}
	newline := "\n"
	if strings.Contains(text, "\r\n") {
		newline = "\r\n"
	}
	block := strings.ReplaceAll(policyForMode(mode), "\n", newline)
	if begins == 0 {
		if len(text) == 0 {
			return []byte(block + newline), nil
		}
		separator := newline
		if !strings.HasSuffix(text, newline) {
			separator += newline
		}
		return []byte(text + separator + block + newline), nil
	}
	start, end := strings.Index(text, offloadPolicyBegin), strings.Index(text, offloadPolicyEnd)
	end += len(offloadPolicyEnd)
	if end <= start || !markerOwnLine(text, start, len(offloadPolicyBegin)) || !markerOwnLine(text, end-len(offloadPolicyEnd), len(offloadPolicyEnd)) {
		return nil, errors.New("offload managed markers must be ordered and on separate lines")
	}
	return []byte(text[:start] + block + text[end:]), nil
}

func markerOwnLine(text string, start, length int) bool {
	if start > 0 && text[start-1] != '\n' {
		return false
	}
	after := text[start+length:]
	return after == "" || strings.HasPrefix(after, "\n") || strings.HasPrefix(after, "\r\n")
}

func readAgentInstallFile(path string) ([]byte, os.FileMode, bool, error) {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, 0o644, false, nil
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("install-agent: inspect %s: %w", path, err)
	}
	if !st.Mode().IsRegular() {
		return nil, 0, false, fmt.Errorf("install-agent: refusing to replace non-regular file %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, false, fmt.Errorf("install-agent: read %s: %w", path, err)
	}
	return data, st.Mode().Perm(), true, nil
}

func plannedAgentFile(path string, old, updated []byte, mode os.FileMode, exists bool) agentInstallFile {
	status := "installed"
	if exists {
		status = "updated"
		if bytes.Equal(old, updated) {
			status = "unchanged"
		}
	}
	return agentInstallFile{path: path, data: updated, mode: mode, status: status}
}

func writeAgentInstallFile(f agentInstallFile) error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".offload-install-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(f.data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(f.mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.path)
}

func fail(w io.Writer, err error) int {
	fmt.Fprintln(w, "offload:", err)
	return 2
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// projectRoot is -d, or the current directory, and must exist.
func projectRoot(dir string) (string, error) {
	if dir == "" {
		return os.Getwd()
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return "", fmt.Errorf("not a directory: %s", abs)
	}
	return abs, nil
}
