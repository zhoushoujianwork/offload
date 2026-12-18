// Package cli implements the offload command line: running a task, and inspecting past runs.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhoushoujianwork/offload/internal/agentinstall"
	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/live"
	"github.com/zhoushoujianwork/offload/internal/modelpool"
	"github.com/zhoushoujianwork/offload/internal/modelroute"
	"github.com/zhoushoujianwork/offload/internal/quota"
	"github.com/zhoushoujianwork/offload/internal/runcontrol"
	"github.com/zhoushoujianwork/offload/internal/runevents"
	"github.com/zhoushoujianwork/offload/internal/slots"
	"github.com/zhoushoujianwork/offload/internal/text"
	"github.com/zhoushoujianwork/offload/internal/thread"
	"github.com/zhoushoujianwork/offload/internal/transcript"
	"github.com/zhoushoujianwork/offload/internal/worker"
	"github.com/zhoushoujianwork/offload/pkg/execution"
)

const usage = `offload — hand a task to Claude Code or Codex; print only its final report.

usage:
  offload [flags] "task"        run a task (task may also come on stdin; --model selects a model)
  offload models [--json] [--refresh]   list models and supporting accounts
  offload models default [MODEL|--clear] [--json]
  offload models account catalog ID --json [--refresh]
  offload models account save --json
  offload accounts list|sync --json   list accounts or refresh native sign-in status
  offload accounts delete <backend> <name> --profiles-json '["profile"]'
  offload accounts login|check|enable|disable <codex|claude|agy> <name>
  offload accounts [--json]    list managed Codex accounts
  offload accounts add <name>  add a managed account using device sign-in
  offload accounts import <name>
                                import Codex OAuth auth.json from stdin
  offload config               open interactive settings (also: offload in a terminal)
  offload ls [n]                list the last n runs (default 10)
  offload show <session>        print every report of a session
  offload resume --id <id> [--json]
                                continue a saved run/session in a new invocation
  offload history list|show --json
                                structured full conversation history for native clients
  offload task show|stop|resume --id RUN_ID --json
                                inspect, stop or explicitly resume a registered task
  offload transcript read|list|capabilities --json
                                read-only access to transcripts recorded with -capture-transcript
  offload status [--json]       whether offload is enabled, and what each worker is doing right now
  offload stats [--json] [--period today|week|month|all]
                                run, token and cost totals for a period (default today)
  offload accounting repair [--apply] [--json]
                                recover verified accounting from native session logs (dry run by default)
  offload watch [-t dur]        one line per event (start, progress, STALLED, finish) until all workers end;
                                with -t, stop after dur and exit 124 if workers are still active
  offload schedule add|list|show|update|pause|resume|delete|results|start|status
                                run tasks later or repeatedly (offload schedule help)
  offload profiles [--json]     list profiles (* = the one a run would use)
  offload profile save --json   create or edit a profile from a JSON request on stdin
  offload profiles --json --refresh-quota   refresh native AGY subscription usage
  offload profile models <profile> [--json]
                                discover model IDs to pass to -m for a single run
  offload profile upgrade [--due | NAME [fixed|family|recommended|rollback]]
                                check model catalogs and verify upgrades (may incur charges)
  offload default [profile]     show or set the saved default profile
  offload default --caller ID [profile|--clear]
  offload default --caller ID --managed-codex-fallback on|off
  offload default --caller ID --json | --pool PROFILE [PROFILE ...]
                                show, set or clear (--clear) the profile new runs with --caller ID use
                                (a routing convenience, not authentication or access control)
  offload disable / enable [--json]
                                persistently block / allow every new worker and model call (running tasks are not stopped)
  offload mode [basic|proactive] show or switch delegation mode and agent rules
  offload install-agent [flags] install delegation instructions for a host agent
  offload agent status|enable|disable [--agent codex|claude|all] [--json]
                                inspect or toggle the user-scope offload skill
  offload feedback              open the project homepage in your browser (Issues are one click away)
  offload version

flags:
`

// Run dispatches one offload invocation and returns the process exit code.
func Run(version string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 && terminalStream(stdin) && terminalStream(stdout) {
		return cmdSettings(nil, stdin, stdout, stderr)
	}
	if len(args) > 0 {
		switch args[0] {
		case "resume":
			return cmdResume(args[1:], stdout, stderr)
		case "config":
			return cmdSettings(args[1:], stdin, stdout, stderr)
		case "ls":
			return cmdList(args[1:], stdout, stderr)
		case "show":
			return cmdShow(args[1:], stdout, stderr)
		case "history":
			return cmdHistory(args[1:], stdin, stdout, stderr)
		case "task":
			return cmdTask(args[1:], stdout, stderr)
		case "transcript":
			return cmdTranscript(args[1:], stdout, stderr)
		case "status":
			return cmdStatusArgs(args[1:], stdout, stderr)
		case "watch":
			fs := flag.NewFlagSet("offload watch", flag.ContinueOnError)
			fs.SetOutput(stderr)
			limit := fs.Duration("t", 0, "stop watching after this long (exit 124 if workers are still active); default: until all finish")
			if err := fs.Parse(args[1:]); err != nil {
				return 2
			}
			if fs.NArg() != 0 || *limit < 0 {
				return fail(stderr, errors.New("usage: offload watch [-t duration]"))
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if *limit > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, *limit)
				defer cancel()
			}
			return cmdWatch(ctx, stdout, stderr)
		case "schedule":
			return cmdSchedule(args[1:], stdin, stdout, stderr)
		case "stats":
			return cmdStats(args[1:], stdout, stderr)
		case "accounting":
			return cmdAccounting(args[1:], stdout, stderr)
		case "accounts":
			return cmdAccounts(args[1:], stdin, stdout, stderr)
		case "profiles":
			return cmdProfilesArgs(args[1:], stdout, stderr)
		case "models":
			return cmdModels(args[1:], stdin, stdout, stderr)
		case "profile":
			return cmdProfile(args[1:], stdin, stdout, stderr)
		case "default":
			return cmdDefault(args[1:], stdout, stderr)
		case "disable", "enable":
			return cmdSwitch(args[0] == "disable", args[1:], stdout, stderr)
		case "mode":
			return agentinstall.RunMode(args[1:], stdout, stderr)
		case "install-agent":
			return agentinstall.Run(args[1:], stdout, stderr)
		case "agent":
			return agentinstall.RunControl(args[1:], stdout, stderr)
		case "feedback":
			return cmdFeedback(args[1:], stdout, stderr)
		case "version":
			fmt.Fprintln(stdout, version)
			return 0
		}
	}
	return cmdRun(args, stdin, stdout, stderr)
}

// callerFlag parses --caller. It rejects invalid values and repeated occurrences, so a run never
// has an ambiguous attribution. The zero value means the flag was not given.
type callerFlag struct {
	value string
	set   bool
}

func (c *callerFlag) String() string {
	if c == nil {
		return ""
	}
	return c.value
}

func (c *callerFlag) Set(v string) error {
	if c.set {
		return errors.New("caller may be given only once")
	}
	c.set = true
	n, err := history.NormalizeCaller(v)
	if err != nil {
		return err
	}
	c.value = n
	return nil
}

func cmdRun(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return cmdRunSaved(args, stdin, stdout, stderr, nil)
}

func cmdRunSaved(args []string, stdin io.Reader, stdout, stderr io.Writer, parent *history.Record) int {
	var route candidateRoute
	for {
		route.retry = false
		code := runAttempt(args, stdin, stdout, stderr, parent, &route)
		if !route.retry {
			return code
		}
		stdin = strings.NewReader(route.task)
	}
}

func runAttempt(args []string, stdin io.Reader, stdout, stderr io.Writer, parent *history.Record, route *candidateRoute) int {
	started := time.Now()
	fs := flag.NewFlagSet("offload", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage); fs.PrintDefaults() }
	prefer := fs.String("prefer", "", "start with this caller candidate, retaining quota fallback")
	profile := fs.String("p", "", "profile name or alias (default: $OFFLOAD_PROFILE, then the --caller default, then config default)")
	model := fs.String("m", "", "select a catalog ID, or override the model of a legacy profile")
	fs.StringVar(model, "model", "", "select a catalog ID or an unambiguous raw model from the account pool")
	legacyModelOverride := fs.Bool("legacy-model-override", false, "preserve the profile-model override for an existing scheduled task")
	effort := fs.String("effort", "", "override the profile's reasoning effort for this run")
	fast := fs.Bool("fast", false, "for this run: -fast uses the priority (fast) service tier, -fast=false the default tier; Codex profiles only")
	write := fs.Bool("w", false, "authorize file changes for this task (default: told to stay read-only); also permits individual Antigravity edit requests")
	resume := fs.String("r", "", "resume a session id; reuses its original dir unless -d is given")
	threadKey := fs.String("thread", "", "continue a named conversation: the first run with a key starts a session, later runs with the same key (and directory) resume it; cannot be combined with -r")
	threadReset := fs.Bool("thread-reset", false, "with -thread: start a new session for the key instead of resuming its saved one")
	dir := fs.String("d", "", "working directory (default: cwd)")
	var addDirs dirList
	fs.Var(&addDirs, "add-dir", "additional directory the worker may use (repeatable; relative paths resolve against the current directory; absolute recommended). A resume inherits the session's saved set unless this replaces it")
	clearAddDirs := fs.Bool("clear-add-dirs", false, "resume without the session's saved additional directories (cannot be combined with --add-dir)")
	idle := fs.Duration("idle", 0, "idle timeout (0 disables; default 30m managed-development, 10m otherwise)")
	timeout := fs.Duration("t", 30*time.Minute, "timeout")
	noSalvage := fs.Bool("no-salvage", false, "skip automatic report salvage for stopped Claude workers")
	jsonOutput := fs.Bool("json", false, "print one structured run result instead of plain report")
	executionPolicy := fs.String("execution-policy", "default", "default or managed-development (requires -w)")
	instructionsFile := fs.String("instructions-file", "", "absolute private operator instructions file (<=256KiB)")
	codexSandbox := fs.String("codex-sandbox", "", "managed Codex sandbox: workspace-write or danger-full-access")
	callerRunID := fs.String("caller-run-id", "", "supervisor correlation ID (1-128 safe characters)")
	var caller callerFlag
	fs.Var(&caller, "caller", "optional caller ID for attribution: lowercase [a-z0-9][a-z0-9._-]{0,63}, e.g. agh, clawflow (per invocation; default unspecified)")
	eventsFile := fs.String("events-file", "", "absolute exclusive-create sanitized NDJSON events file")
	captureTranscript := fs.Bool("capture-transcript", true, "record this run's messages and tool calls to a private transcript readable with `offload transcript read` (separate from -events-file)")
	toolsDisabled := fs.Bool("tools-disabled", false, "disable all worker tools (Claude only)")
	allowedTools := fs.String("allowed-tools", "", "explicit comma-separated Claude tool allowlist")
	disallowedTools := fs.String("disallowed-tools", "", "explicit comma-separated Claude tool denylist")
	onUnsupportedTools := fs.String("on-unsupported-tools", worker.UnsupportedToolsFail, "when the profile's backend cannot enforce a tool restriction (Codex): fail (default) or ignore (run without it and record tool_restriction: not_enforced)")
	parseErr := fs.Parse(args)
	if errors.Is(parseErr, flag.ErrHelp) {
		return 0
	}
	task := strings.Join(fs.Args(), " ")
	callerID := history.CallerOrUnspecified(caller.value)
	if parseErr != nil {
		callerID = history.CallerUnspecified // a rejected invocation has no trustworthy attribution
	}

	logPath := history.Path()
	rec := history.Record{RunID: worker.NewRunID(), CallerRunID: *callerRunID, Caller: callerID, ExecutionPolicy: *executionPolicy, Session: *resume, TS: started.Format("2006-01-02 15:04:05"), Status: "error", Profile: *profile,
		Model: *model, Dir: *dir, Task: task, CostIsEstimate: true}
	var events *runevents.Writer
	var eventFile *os.File
	var capture *transcript.Recorder
	if *captureTranscript {
		rec.Transcript = "not_created"
	}
	eventsStarted := false
	finish := func() int {
		rec.ProfileSwitches = append(slices.Clone(route.switches), rec.ProfileSwitches...)
		if events != nil {
			var err error
			if !eventsStarted {
				err = events.Emit("start", "", "", &rec)
				eventsStarted = true
			}
			if err == nil {
				err = events.Emit("final", "", "", &rec)
			}
			if closeErr := eventFile.Close(); err == nil {
				err = closeErr
			}
			if err != nil {
				code := 2
				rec.Status = "error"
				rec.ExitCode = &code
				rec.ErrorKind = "events_io"
				rec.Error = err.Error()
				rec.Result = err.Error()
			}
		}
		if capture != nil {
			capture.End(transcript.EndInfo{Status: rec.Status, ExitCode: rec.ExitCode, ErrorKind: rec.ErrorKind, StopReason: rec.StopReason,
				TerminationClass: rec.TerminationClass(), Session: rec.Session})
		}
		if route.retry {
			return printRun(rec, logPath, false, io.Discard, stderr)
		}
		return printRun(rec, logPath, *jsonOutput, stdout, stderr)
	}
	failRun := func(err error) int {
		// Setup never launched a session run. Do not make a failed setup the latest
		// resume baseline for saved directories, profile or usage accounting.
		rec.Session, rec.ThreadStart = "", ""
		code := 2
		rec.ErrorKind = worker.ErrorKind(err)
		if errors.Is(err, errExhausted) || errors.Is(err, modelroute.ErrExhausted) {
			rec.ErrorKind = "quota_exhausted"
			code = 1
		}
		rec.ExitCode, rec.Error, rec.Result = &code, err.Error(), err.Error()
		elapsed := time.Since(started).Milliseconds()
		rec.ElapsedMs = &elapsed
		return finish()
	}
	if parseErr != nil {
		return failRun(parseErr)
	}
	if err := config.CheckEnabled(); err != nil {
		return failRun(err)
	}
	if task == "" && !isTerminal(stdin) {
		b, _ := io.ReadAll(stdin)
		task = strings.TrimSpace(string(b))
		rec.Task = task
	}
	if task == "" {
		fs.Usage()
		return failRun(errors.New("task required"))
	}
	if *threadReset && *threadKey == "" {
		return failRun(errors.New("-thread-reset needs -thread <key>"))
	}
	var th *threadRun
	if *threadKey != "" {
		if *resume != "" {
			return failRun(errors.New("-thread cannot be combined with -r; use one or the other"))
		}
		var terr error
		if th, terr = beginThread(*threadKey, *dir, *threadReset); terr != nil {
			return failRun(terr)
		}
		defer th.lock.Release()
		rec.Thread, rec.ThreadStart = *threadKey, th.start
		*resume, rec.Session = th.session, th.session
	}
	if *eventsFile != "" {
		var err error
		events, eventFile, err = runevents.Open(*eventsFile, rec)
		if err != nil {
			return failRun(err)
		}
	}
	explicitDirs, err := normalizeAddDirs(addDirs, *clearAddDirs)
	if err != nil {
		return failRun(err)
	}
	rec.AddDirs = slices.Clone(explicitDirs)
	if *resume != "" {
		// The lock closes the race the live-state check below only narrows: of two simultaneous
		// resumes, one fails to take it. It is held until this process exits.
		lock, _, lockErr := slots.LockSession(slots.Dir(), *resume)
		switch {
		case errors.Is(lockErr, slots.ErrSessionBusy):
			pid := slots.HolderPID(slots.Dir(), *resume)
			return failRun(fmt.Errorf("session %s already has an active run (pid %d); do not send overlapping follow-ups to one session. "+
				"Wait for it (offload watch -t 10m), inspect the result or partial edits with offload show %s and git diff, then resume once",
				*resume, pid, *resume))
		case lockErr != nil:
			return failRun(fmt.Errorf("lock session %s: %w", *resume, lockErr))
		}
		defer lock.Release()
		if s, busy := activeSessionRun(*resume); busy {
			return failRun(fmt.Errorf("session %s already has an active run (pid %d); do not send overlapping follow-ups to one session. "+
				"Wait for it (offload watch -t 10m), inspect the result or partial edits with offload show %s and git diff, then resume once",
				*resume, s.PID, *resume))
		}
	}
	cfg, err := config.Load(config.Path())
	if err != nil {
		return failRun(err)
	}
	pinnedCodexHome := ""
	selected := *profile
	resumedProfile := ""
	var modelDispatch *cliModelDispatch
	var boundModel *modelpool.Offer
	var modelPrevious *history.Record
	if *resume != "" {
		records, readErr := history.Read(logPath)
		if readErr != nil {
			return failRun(readErr)
		}
		if hits := history.BySession(records, *resume); len(hits) > 0 {
			modelPrevious = &hits[len(hits)-1]
		}
		if parent != nil {
			modelPrevious = parent
		}
	}
	if modelPrevious != nil && modelPrevious.ModelProviderID != "" {
		raw := firstNonEmpty(modelPrevious.RequestedModel, modelPrevious.Model)
		if *model != "" && *model != raw && *model != modelPrevious.ModelRouteID ||
			*profile != "" && *profile != modelPrevious.Profile {
			return failRun(errors.New("a model-routed continuation must use its original account and model"))
		}
		offer, err := pinnedCLIModel(cfg, modelPrevious.ModelProviderID, modelPrevious.ModelRouteID,
			modelPrevious.Backend, raw, modelPrevious.RoutedProfileFingerprint)
		if err != nil {
			return failRun(err)
		}
		boundModel = &offer
		selected, _ = routedProfile(offer)
		*model = raw
		pinnedCodexHome = modelPrevious.CodexHome
	}
	configuredModel := cfg.DefaultModel
	var catalogFlag bool
	fs.Visit(func(f *flag.Flag) { catalogFlag = catalogFlag || f.Name == "model" })
	modelSelection := catalogFlag || strings.Contains(*model, ":") || configuredModel != ""
	if modelSelection && *prefer != "" {
		return failRun(errors.New("--prefer is only available for legacy profile routing"))
	}
	if modelSelection && *resume == "" && parent == nil && selected == "" && *prefer == "" && !*legacyModelOverride &&
		(os.Getenv("OFFLOAD_PROFILE") == "" || catalogFlag || strings.Contains(*model, ":")) {
		requested := firstNonEmpty(*model, configuredModel)
		if requested != "" {
			if err := config.ValidateModelID(requested); err != nil {
				return failRun(err)
			}
			workDir, err := resolveDir(*dir, "", logPath)
			if err != nil {
				return failRun(err)
			}
			var fastSet bool
			fs.Visit(func(f *flag.Flag) { fastSet = fastSet || f.Name == "fast" })
			need := modelroute.Requirements{
				ToolRestrictions: *onUnsupportedTools != worker.UnsupportedToolsIgnore && (*toolsDisabled || *allowedTools != "" || *disallowedTools != ""),
				CodexSandbox:     fastSet || *codexSandbox != "",
			}
			lookup, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			modelDispatch, err = planModelDispatch(lookup, cfg, workDir, requested, started.Add(*timeout), need)
			if err != nil {
				return failRun(err)
			}
			boundModel = &modelDispatch.offers[0]
			selected, _ = routedProfile(*boundModel)
			*model = boundModel.RawModelID
		}
	}
	// Resumes retain their original profile even after the default changes.
	if selected == "" && modelPrevious != nil {
		selected = modelPrevious.Profile
		resumedProfile = selected
	}
	// Precedence for a new run: -p, then the profile a resume or thread is bound to (both set
	// selected above), then OFFLOAD_PROFILE, then the default mapped to an explicit --caller, then
	// the global default. The caller only routes the choice; it is not authentication.
	callerMapped := ""
	if selected == "" && os.Getenv("OFFLOAD_PROFILE") == "" && caller.set {
		if mapped, ok := cfg.DefaultFor(caller.value); ok {
			selected, callerMapped = mapped, caller.value
			if *resume == "" && parent == nil && *model == "" && *eventsFile == "" && th == nil {
				lookup := context.Background()
				if *timeout > 0 {
					var stop context.CancelFunc
					lookup, stop = context.WithDeadline(lookup, started.Add(*timeout))
					defer stop()
				}
				selected, err = route.next(lookup, cfg, caller.value, *prefer)
				if err != nil {
					return failRun(err)
				}
				if *timeout > 0 && route.initialized {
					if route.deadline.IsZero() {
						route.deadline = started.Add(*timeout)
					}
					*timeout = time.Until(route.deadline)
					if *timeout <= 0 {
						return failRun(context.DeadlineExceeded)
					}
				}
			}
		}
	}
	if route.initialized && callerMapped == "" {
		return failRun(errors.New("caller defaults removed during retry"))
	}
	if *prefer != "" && !route.initialized {
		return failRun(errors.New("--prefer requires a new caller-default run without profile, model, thread or events overrides"))
	}
	if selected == "" {
		selected = os.Getenv("OFFLOAD_PROFILE")
	}
	if selected == "" {
		selected = cfg.EffectiveDefault()
		if *resume == "" && parent == nil && th == nil && cfg.Default != "" && selected != cfg.Default {
			route.switches = append(route.switches, history.ProfileSwitch{From: cfg.Default, To: selected, Reason: "profile unavailable"})
		}
	}
	var name string
	var prof config.Profile
	if boundModel != nil {
		name, prof = routedProfile(*boundModel)
	} else {
		name, prof, err = cfg.ResolveForRun(selected)
	}
	if err != nil && callerMapped != "" {
		err = fmt.Errorf("default profile for --caller %s: %w", callerMapped, err)
	}
	if resumedProfile != "" {
		if _, exists := cfg.Profiles[resumedProfile]; !exists {
			name, prof = resumedProfile, config.Profile{}
			err = fmt.Errorf("unknown profile %q; available: %s", resumedProfile, cfg.ProfileChoices())
		}
	}
	if err == nil && *resume != "" && boundModel == nil {
		rs, readErr := history.Read(logPath)
		if readErr != nil {
			return failRun(readErr)
		}
		if hit := history.BySession(rs, *resume); len(hit) > 0 {
			previous := hit[len(hit)-1]
			if parent != nil {
				previous = *parent
			}
			if *model == "" && previous.Model != "" && previous.Profile == name && len(prof.Policy().History) > 0 {
				prof.Model = previous.Model
			}
			if previous.Account != prof.Account && (previous.Account != "" || prof.Account != "") {
				return failRun(errors.New("resume requires the original managed account; restore the profile binding"))
			}
			if previous.Backend == "codex" {
				prof.CodexAccount = previous.CodexAccount
				pinnedCodexHome = previous.CodexHome
			}
		}
	}
	if err == nil && selected != name {
		rec.ProfileAlias = selected
	}
	rec.Profile, rec.Model = name, firstNonEmpty(*model, prof.Model)
	rec.Backend = prof.BackendName()
	if err == nil && th != nil && th.entry != nil {
		if cerr := th.entry.Check(prof.BackendName(), name); cerr != nil {
			return failRun(cerr)
		}
	}
	if err != nil {
		if resumedProfile != "" && !prof.Disabled {
			// Never fall back to the default profile: that would silently change the provider.
			err = fmt.Errorf("cannot resume session %s: its profile %q is unavailable (%w). Restore that profile in %s to continue the session, "+
				"or start a new session with -p <profile> and restate the context; offload show %s has the previous reports",
				*resume, resumedProfile, err, config.Path(), *resume)
		}
		return failRun(err)
	}
	var fastPassed bool
	var effortPassed bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "effort":
			effortPassed = true
			prof.ReasoningEffort = *effort
		case "fast":
			fastPassed = true
			prof.ServiceTier = "default"
			if *fast {
				prof.ServiceTier = "priority"
			}
		}
	})
	if fastPassed && prof.BackendName() != "codex" {
		return failRun(errors.New("fast mode is only supported by Codex profiles"))
	}
	if err := prof.ValidateCodexSettings(); err != nil {
		return failRun(err)
	}
	if err := prof.ValidateClaudeSettings(); err != nil {
		return failRun(err)
	}
	rec.ReasoningEffort = prof.ReasoningEffort
	if prof.BackendName() == "codex" {
		rec.ServiceTier = prof.ServiceTier
	}
	wd, err := resolveDir(*dir, *resume, logPath)
	if err != nil {
		if *resume != "" && *dir == "" {
			err = fmt.Errorf("cannot resume session %s: %w. Restore that directory to continue the session, or pass -d to run elsewhere "+
				"(the session's files may not be visible there); offload show %s has the previous reports", *resume, err, *resume)
		}
		return failRun(err)
	}
	effectiveDirs, err := resolveAddDirs(explicitDirs, *clearAddDirs, *resume, logPath, wd)
	rec.AddDirs = slices.Clone(effectiveDirs)
	if err != nil {
		return failRun(err)
	}
	// Check tool restrictions against the backend now, before the events file reports a start and
	// before Run can request a worker slot.
	toolCheck := worker.Opts{ProfileName: name, Profile: prof, ToolsDisabled: *toolsDisabled, AllowedTools: *allowedTools,
		DisallowedTools: *disallowedTools, OnUnsupportedTools: *onUnsupportedTools}
	if _, err := worker.CheckToolRestrictions(&toolCheck); err != nil {
		return failRun(err)
	}
	maxWorkers, err := cfg.Limits.EffectiveMaxWorkers()
	if err != nil {
		return failRun(err)
	}
	o := worker.Opts{CodexHome: pinnedCodexHome, ProfileName: name, Profile: prof, Model: firstNonEmpty(*model, prof.Model), Write: *write,
		Resume: *resume, Dir: wd, AddDirs: effectiveDirs, Task: task, Timeout: *timeout, StartedAt: started, NoSalvage: *noSalvage,
		RunID: rec.RunID, CallerRunID: *callerRunID, Caller: callerID, ExecutionPolicy: *executionPolicy, InstructionsFile: *instructionsFile, CodexSandbox: *codexSandbox,
		ToolsDisabled: *toolsDisabled, AllowedTools: *allowedTools, DisallowedTools: *disallowedTools, OnUnsupportedTools: *onUnsupportedTools,
		MaxWorkers: maxWorkers, Limits: cfg.Limits}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "idle" {
			o.IdleTimeout = idle
		}
	})
	if *captureTranscript {
		// Opened before the worker slot is requested, so a queued run is already readable. The
		// task text is the one thing written now; backend output arrives through the worker.
		var err error
		capture, err = transcript.Open(transcript.Identity{RunID: rec.RunID, CallerRunID: runevents.SafeMeta(rec.CallerRunID), Caller: runevents.SafeCaller(rec.Caller),
			Backend: rec.Backend, Model: rec.Model, Session: runevents.SafeMeta(*resume)},
			transcript.NewRedactor(transcript.EnvSecrets(os.Environ())...))
		if err != nil {
			rec.Transcript = "failed"
			rec.ErrorKind = "configuration"
			code := 2
			rec.ExitCode = &code
			rec.Error = "capture-transcript: " + err.Error()
			rec.Result = rec.Error
			capture = nil
			return finish()
		}
		rec.Transcript = "captured"
		o.Transcript = capture
	}
	if events != nil {
		if err := events.Emit("start", "", "", &rec); err != nil {
			rec.ErrorKind = "events_io"
			code := 2
			rec.ExitCode = &code
			rec.Error = err.Error()
			rec.Result = err.Error()
			eventsStarted = true
			return finish()
		}
		eventsStarted = true
		o.OnLine = events.Progress
	}

	// SIGTERM is what a host shutdown, service stop or a supervisor's timeout wrapper sends; handle it
	// like Ctrl-C so the worker's process group is stopped instead of orphaned. The signal is kept in
	// the cancellation cause: SIGINT is recorded as a requested cancel, SIGTERM as an interruption.
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go func() {
		select {
		case sig := <-signals:
			cancel(&worker.SignalError{Signal: sig})
		case <-ctx.Done():
		}
	}()
	info := runcontrol.Info{RunID: o.RunID, Caller: o.Caller, CallerRunID: o.CallerRunID, Profile: o.ProfileName, Backend: o.Profile.BackendName(), Model: o.Model, Directory: o.Dir, CLIResume: true, ProfileFingerprint: execution.ProfileFingerprint(publicExecutionConfig(o))}
	if boundModel != nil {
		info.ModelRouteID, info.ModelProviderID = boundModel.ModelID, boundModel.Provider.ID
		info.ProfileFingerprint = routedFingerprint(*boundModel)
	}
	if parent != nil {
		if source, err := runcontrol.Read(parent.RunID); err == nil && source.Phase == "done" && source.ResumedBy == "" {
			info.ResumedFrom = parent.RunID
		}
	}
	registration, err := runcontrol.Register(info, func() { cancel(context.Canceled) })
	if err != nil {
		return failRun(fmt.Errorf("register task controls: %w", err))
	}
	defer func() {
		if err := registration.Finish(rec); err != nil {
			fmt.Fprintln(stderr, "offload: task control finalization failed")
		}
	}()
	profileAlias, transcriptState := rec.ProfileAlias, rec.Transcript
	if modelDispatch != nil {
		rec, o = modelDispatch.run(ctx, o, registration, stderr, effortPassed, fastPassed)
		name, prof = o.ProfileName, o.Profile
	} else {
		rec = runExecution(ctx, o)
		if boundModel != nil {
			modelroute.NoteResult(*boundModel, rec, time.Now())
			rec.ModelRouteID, rec.ModelProviderID, rec.RoutedProfileFingerprint = info.ModelRouteID, info.ModelProviderID, info.ProfileFingerprint
		}
	}
	if boundModel == nil && th != nil && th.start == "resumed" && rec.Status != "ok" && thread.SessionMissing(rec.Backend, rec.Error+"\n"+rec.Result) {
		fmt.Fprintf(stderr, "[offload] thread %s: saved session %s no longer exists; starting a new session without the earlier conversation\n", th.key, th.session)
		th.start, o.Resume = "fallback", ""
		rec = runExecution(ctx, o)
	}
	rec.ProfileAlias, rec.Transcript = profileAlias, transcriptState
	authLost := false
	rolledBack := false
	if rec.Status != "ok" && o.Resume == "" && *model == "" {
		rolledBack = rollbackRejectedModel(config.Path(), name, o.Profile, rec.ErrorKind, rec.Error+"\n"+rec.Result)
		if rolledBack {
			fmt.Fprintf(stderr, "[offload] %s 模型不可用，后续任务已回退到 %s\n", name, o.Profile.Policy().Previous(o.Profile.Model))
		}
	}
	if rec.Status != "ok" && !rolledBack && o.Profile.AccountID() != "" {
		if _, category := config.ClassifyFailure(rec.ErrorKind, rec.Error+"\n"+rec.Result); category == "authentication failed" {
			authLost = noteAuthFailure(o.Profile, started)
		}
	}
	if rec.Status != "ok" && !authLost && !rolledBack {
		_, category := config.ClassifyFailure(rec.ErrorKind, rec.Error+"\n"+rec.Result)
		if boundModel == nil || category != "model not available" && rec.ErrorKind != "quota_exhausted" {
			recordRunFailure(config.Path(), rec.Profile, rec.ErrorKind, rec.Error+"\n"+rec.Result)
		}
	} else if rec.Status == "ok" {
		recordRunSuccess(config.Path(), o, time.Now())
	}
	if th != nil {
		rec.Thread, rec.ThreadStart = th.key, th.start
		if rec.Session != "" {
			if err := thread.Save(th.key, th.dir, rec.Backend, rec.Profile, rec.Session); err != nil {
				fmt.Fprintf(stderr, "[offload] thread %s: binding not saved, the next run will start a new session: %v\n", th.key, err)
			}
		}
	}
	// Capture effective defaults too, so a later config/version change does not
	// silently select another model or idle window for the continuation.
	if rec.Model != "" {
		o.Model = rec.Model
	}
	if effectiveIdle, err := time.ParseDuration(rec.IdleTimeout); err == nil {
		o.IdleTimeout = &effectiveIdle
	}
	if rec.ErrorKind == "quota_exhausted" && rec.Backend == "agy" && ctx.Err() == nil {
		refreshCtx := ctx
		if *timeout > 0 {
			var stop context.CancelFunc
			refreshCtx, stop = context.WithDeadline(ctx, started.Add(*timeout))
			defer stop()
		}
		data := quota.RefreshFor(refreshCtx, prof.Account, true)
		snaps := route.refresh(refreshCtx, cfg, map[string]quota.Snapshot{prof.Account: data})
		route.filter(cfg, snaps)
		if q := data.For(rec.Model, time.Now()); q.RetryAt != nil && (route.earliest == nil || q.RetryAt.Before(*route.earliest)) {
			route.earliest = q.RetryAt
		}
		if len(route.remaining) == 0 && route.earliest != nil {
			rec.Error += "; earliest known reset " + route.earliest.Local().Format(time.RFC3339)
		}
	}
	if (rec.ErrorKind == "quota_exhausted" || authLost) && rec.Turns == 0 && rec.Cleanup == "" &&
		ctx.Err() == nil && len(route.remaining) > 0 && (route.deadline.IsZero() || time.Now().Before(route.deadline)) {
		route.task, route.retry = task, true
		reason := "quota exhausted"
		if authLost {
			reason = "account sign-in required"
			route.remaining = slices.DeleteFunc(route.remaining, func(n string) bool { return !cfg.Profiles[n].AccountAvailable() })
			if len(route.remaining) == 0 {
				route.retry = false
			}
		}
		if route.retry {
			route.from, route.reason = name, reason
			fmt.Fprintf(stderr, "[offload] %s on %s; trying caller candidate %s\n", reason, name, route.remaining[0])
		}
	}
	rec.ResumeSettings = savedResumeSettings(o)
	if parent != nil {
		rec.ResumedFrom = parent.RunID
		rec.ResumeSettings.Task = parent.ResumeSettings.Task
	}
	return finish()
}

// activeSessionRun finds another offload process still working in the session. The live state is
// advisory, so this narrows the window for overlapping follow-ups rather than closing it.
func activeSessionRun(session string) (live.State, bool) {
	states, err := live.List()
	if err != nil {
		return live.State{}, false
	}
	for _, s := range states {
		if s.Active() && s.Session == session && s.PID != os.Getpid() {
			return s, true
		}
	}
	return live.State{}, false
}

func printRun(rec history.Record, logPath string, jsonOutput bool, stdout, stderr io.Writer) int {
	warning := ""
	for _, sw := range rec.ProfileSwitches {
		fmt.Fprintf(stderr, "[offload] 已自动切换 Profile %s → %s (%s)\n", text.OneLine(sw.From), text.OneLine(sw.To), text.OneLine(sw.Reason))
	}
	if err := history.Append(logPath, rec); err != nil {
		warning = " warning=" + text.OneLine("run log not written: "+err.Error())
	}
	if jsonOutput {
		if err := json.NewEncoder(stdout).Encode(rec); err != nil {
			fmt.Fprintln(stderr, "offload: write JSON result:", err)
			return 2
		}
	} else {
		fmt.Fprintln(stdout, rec.Result)
	}
	errText := ""
	if rec.Error != "" {
		errText = " error=" + text.OneLine(rec.Error)
	}
	if rec.Salvaged {
		errText = " salvaged=true" + errText
	}
	if rec.Denials > 0 {
		errText = fmt.Sprintf(" permission_denials=%d", rec.Denials) + errText
	}
	if rec.ToolRestriction != "" {
		errText += " tool_restriction=" + rec.ToolRestriction
	}
	if rec.Cleanup != "" {
		errText += " cleanup=" + text.OneLine(rec.Cleanup)
	}
	usageText := ""
	if rec.Backend == "agy" && rec.UsageScope == "run" && rec.Usage != nil {
		usageText = " " + compactUsage(rec)
	}
	fmt.Fprintf(stderr, "[offload] %s exit_code=%s %s/%s turns=%d estimated_cost=%s elapsed=%s%s session=%s%s%s%s\n",
		rec.Status, exitText(rec), rec.Profile, rec.Model, rec.Turns, costText(rec), elapsedText(rec), waitText(rec),
		firstNonEmpty(rec.Session, "-"), usageText, errText, warning)
	if rec.ExitCode != nil {
		return *rec.ExitCode
	}
	return 1
}

func costText(rec history.Record) string {
	if rec.CostUSD == nil {
		return "unknown"
	}
	if rec.CostBasis == "api_baseline" {
		return fmt.Sprintf("API baseline est. $%.4f", *rec.CostUSD)
	}
	return fmt.Sprintf("$%.4f", *rec.CostUSD)
}

func elapsedText(rec history.Record) string {
	if rec.ElapsedMs == nil {
		return "unknown"
	}
	return fmt.Sprintf("%.3fs", float64(*rec.ElapsedMs)/1000)
}

// waitText splits elapsed into queue wait and execution when the run was admitted. The -t timeout
// covers only the execution part.
func waitText(rec history.Record) string {
	if rec.WaitMs == nil || rec.ExecMs == nil {
		return ""
	}
	return fmt.Sprintf(" wait=%.3fs exec=%.3fs", float64(*rec.WaitMs)/1000, float64(*rec.ExecMs)/1000)
}

func exitText(rec history.Record) string {
	if rec.ExitCode == nil {
		return "unknown"
	}
	return strconv.Itoa(*rec.ExitCode)
}

// resolveDir picks the worker's cwd. Claude stores sessions per directory, so a resume
// must run where the session started.
func resolveDir(dir, resume, logPath string) (string, error) {
	if dir == "" && resume != "" {
		rs, err := history.Read(logPath)
		if err != nil {
			return "", err
		}
		if hit := history.BySession(rs, resume); len(hit) > 0 {
			dir = hit[0].Dir
		}
	}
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

// dirList collects every --add-dir value in order; validation happens after parsing so a bad value
// is recorded and reported like other setup errors.
type dirList []string

func (d *dirList) String() string {
	if d == nil {
		return ""
	}
	return strings.Join(*d, ",")
}

func (d *dirList) Set(v string) error {
	*d = append(*d, v)
	return nil
}

// normalizeAddDirs validates the explicit flags before any config, token or provider is touched.
// Paths resolve against the invocation directory, exactly like -d, not against the worker's cwd.
func normalizeAddDirs(raw []string, clear bool) ([]string, error) {
	if clear && len(raw) > 0 {
		return nil, errors.New("--clear-add-dirs cannot be combined with --add-dir")
	}
	var out []string
	for _, p := range raw {
		if p == "" {
			return nil, errors.New("--add-dir: empty path")
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("--add-dir %q: %w", p, err)
		}
		if st, err := os.Stat(abs); err != nil || !st.IsDir() {
			return nil, fmt.Errorf("--add-dir: not a directory: %s", abs)
		}
		out = append(out, abs)
	}
	return out, nil
}

// uniqueDirs keeps order, drops duplicates and the primary working directory. It returns nil for none.
func uniqueDirs(dirs []string, primary string) []string {
	var out []string
	seen := map[string]bool{filepath.Clean(primary): true}
	for _, d := range dirs {
		d = filepath.Clean(d)
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// resolveAddDirs picks the run's additional directories. Explicit --add-dir replaces the whole saved
// set, --clear-add-dirs empties it, and otherwise a known resumed session inherits the set recorded
// by its latest run. Inherited paths are revalidated; a missing one is an error, never dropped silently.
// On an inheritance error the saved set is still returned so the failure record keeps it.
func resolveAddDirs(explicit []string, clear bool, resume, logPath, primary string) ([]string, error) {
	if len(explicit) > 0 {
		return uniqueDirs(explicit, primary), nil
	}
	if clear || resume == "" {
		return nil, nil
	}
	rs, err := history.Read(logPath)
	if err != nil {
		return nil, err
	}
	hit := history.BySession(rs, resume)
	if len(hit) == 0 {
		return nil, nil
	}
	saved := uniqueDirs(hit[len(hit)-1].AddDirs, primary)
	for _, d := range saved {
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			return saved, fmt.Errorf("cannot resume session %s: its saved additional directory is not a directory: %s. "+
				"Pass --clear-add-dirs to resume without saved directories, or --add-dir <dir> to replace them; offload show %s has the previous reports",
				resume, d, resume)
		}
	}
	return saved, nil
}

func cmdShow(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		return fail(stderr, errors.New("usage: offload show <session>"))
	}
	rs, err := history.Read(history.Path())
	if err != nil {
		return fail(stderr, err)
	}
	hit := history.BySession(rs, args[0])
	if len(hit) == 0 {
		return fail(stderr, fmt.Errorf("no run with session %s", args[0]))
	}
	for _, r := range hit {
		fmt.Fprintf(stdout, "## %s %s %s/%s %s\nexit_code=%s turns=%d estimated_cost=%s elapsed=%s session=%s caller=%s\n",
			r.TS, r.Status, r.Profile, r.Model, r.Dir, exitText(r), r.Turns, costText(r), elapsedText(r), r.Session, history.CallerOrUnspecified(r.Caller))
		if len(r.AddDirs) > 0 {
			fmt.Fprintf(stdout, "add_dirs=%q\n", r.AddDirs)
		}
		if r.Thread != "" {
			fmt.Fprintf(stdout, "thread=%s thread_start=%s\n", r.Thread, r.ThreadStart)
		}
		showCostDetails(stdout, r)
		fmt.Fprintf(stdout, "> %s\n\n%s\n\n", r.Task, r.Result)
	}
	return 0
}

// cmdProfiles never prints tokens.
func cmdProfiles(stdout, stderr io.Writer) int {
	cfg, err := config.Load(config.Path())
	if err != nil {
		return fail(stderr, err)
	}
	active, _, _ := cfg.Resolve("")
	names := make([]string, 0, len(cfg.Profiles))
	for n := range cfg.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		mark := " "
		if n == active {
			mark = "*"
		}
		p := cfg.Profiles[n]
		aliases := ""
		if len(p.Aliases) > 0 {
			aliases = " (aliases: " + strings.Join(p.Aliases, ", ") + ")"
		}
		tools := "tool-limits=no"
		if p.SupportsToolRestrictions() {
			tools = "tool-limits=yes"
		}
		if p.Disabled {
			aliases += " [disabled]"
		}
		if p.Unavailable != nil {
			aliases += fmt.Sprintf(" [unavailable since %s: %s]", p.Unavailable.At, config.SanitizeReason(p.Unavailable.Reason))
		}
		if p.UseFor != "" {
			aliases += " — " + p.UseFor
		}
		gateway := p.BaseURL
		if p.UsesNativeAuth() || p.BackendName() == "agy" {
			gateway = "native official login"
		}
		fmt.Fprintf(stdout, "%s %-12s %-8s %-5s %-15s %-24s %s%s\n", mark, n, p.BackendName(), firstNonEmpty(p.Endpoint, "-"), tools, p.Model, gateway, aliases)
	}
	return 0
}

const defaultUsage = "usage: offload default [profile] | offload default --caller <caller> [profile|--clear|--json|--pool PROFILE ...|--managed-codex-fallback on|off]"

func cmdDefault(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "--caller" || args[0] == "-caller") {
		return cmdCallerDefault(args[1:], stdout, stderr)
	}
	if len(args) > 1 {
		return fail(stderr, errors.New(defaultUsage))
	}
	if len(args) == 1 {
		if err := config.SetDefault(config.Path(), args[0]); err != nil {
			return fail(stderr, err)
		}
	}
	cfg, err := config.Load(config.Path())
	if err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintln(stdout, cfg.Default)
	return 0
}

// cmdCallerDefault shows, sets or clears the default profile for one explicit --caller ID. Setting
// stores the canonical profile name, resolving an alias. Clearing (--clear) removes the mapping so
// the caller follows the global default. Showing, and the output after setting or clearing, is the
// mapped profile, or the global default when the caller has none.
func cmdCallerDefault(args []string, stdout, stderr io.Writer) int {
	managed := len(args) == 3 && args[1] == "--managed-codex-fallback"
	pool := len(args) >= 3 && args[1] == "--pool"
	if len(args) < 1 || (len(args) > 2 && !pool && !managed) {
		return fail(stderr, errors.New(defaultUsage))
	}
	caller, err := config.NormalizeCallerDefaultKey(args[0])
	if err != nil {
		return fail(stderr, err)
	}
	if managed {
		if args[2] != "on" && args[2] != "off" {
			return fail(stderr, errors.New("expected --managed-codex-fallback on|off"))
		}
		if err := config.SetCodexFallback(config.Path(), caller, args[2] == "on"); err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, caller, "managed Codex fallback", args[2])
		return 0
	} else if pool {
		if err := config.SetCandidates(config.Path(), caller, args[2:]); err != nil {
			return fail(stderr, err)
		}
	} else if len(args) == 2 && args[1] != "--json" {
		if args[1] == "--clear" || args[1] == "-clear" {
			err = config.ClearCallerDefault(config.Path(), caller)
		} else {
			err = config.SetCallerDefault(config.Path(), caller, args[1])
		}
		if err != nil {
			return fail(stderr, err)
		}
	}
	cfg, err := config.Load(config.Path())
	if err != nil {
		return fail(stderr, err)
	}
	if len(args) == 2 && args[1] == "--json" {
		return printCandidates(cfg, caller, stdout, stderr)
	}
	if _, ok := cfg.CallerDefaults[caller]; ok {
		fmt.Fprintln(stdout, strings.Join(cfg.Candidates(caller), "\n"))
		return 0
	}
	fmt.Fprintln(stdout, cfg.Default)
	return 0
}

func fail(w io.Writer, err error) int {
	fmt.Fprintln(w, "offload:", err)
	return 2
}

func isTerminal(r io.Reader) bool {
	return terminalStream(r)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
