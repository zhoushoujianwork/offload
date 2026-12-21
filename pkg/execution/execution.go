// Package execution runs Claude Code or Codex directly through Offload's shared
// worker. The caller owns task policy, session serialization, delivery and memory.
// Run installs no signal handlers and never changes the process environment/cwd.
package execution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/runevents"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

// Profile explicitly selects the backend and its native configuration. Token
// fields are credentials; do not log or serialize the configuration.
type Profile struct {
	Disabled                                              bool
	Backend, BaseURL, Model, ReasoningEffort, ServiceTier string
	Account                                               string `json:",omitempty"`
	CodexAccount, IdleTimeout, Endpoint                   string
	// AuthMode is empty for a gateway Claude profile (BaseURL plus Token or TokenCmd) or "native" for a
	// Claude profile that uses the installed Claude Code's own official login. A native profile has no
	// BaseURL, Token, TokenCmd or Endpoint and needs a Model. Empty is omitted from ProfileFingerprint,
	// so existing gateway and Codex fingerprints are unchanged.
	AuthMode string `json:",omitempty"`
	TokenCmd string `json:"-"`
	Token    string `json:"-"`
}

// Limits sets shared admission and child build defaults, not OS containment.
// Zero uses Offload defaults; -1 disables the corresponding limit. Existing
// OFFLOAD_MAX_WORKERS, GOMAXPROCS and GOFLAGS retain their usual precedence.
type Limits struct{ MaxWorkers, GoMaxProcs, GoParallelism int }

type Config struct {
	ProfileName string
	Profile     Profile
	Limits      Limits
}

// Capture is an optional caller-owned transcript sink. Methods must be safe for
// the same usage as Offload's recorder and return promptly. The caller owns its
// creation and finalization. Raw output is sensitive, not sanitized telemetry.
type Capture interface {
	AddSecrets(...string)
	BeginAttempt(kind, task string)
	Line([]byte)
	Skipped(reason string, bytes int)
}

// RawEvent contains one bounded complete native output line. Backend formats
// differ; no token deltas or normalized tool schema are implied. Data is copied
// and may be retained by the observer. Do not forward it to public logs.
type RawEvent struct {
	RunID, CallerRunID, Backend, NativeProtocol string
	Data                                        []byte
}

// ProcessEnvironment describes per-run changes to the native child process
// environment, applied on top of the base environment. Set adds or replaces
// variables and Unset removes them; a name in both is set. Values are passed
// only to the child. Values echoed in transcripts, events and history are
// masked except for the public switch PYTHONDONTWRITEBYTECODE=1.
// Variables Offload owns (ANTHROPIC_*, CODEX_HOME, Codex
// and OpenAI credentials, Claude configuration, and HOME/XDG_* for isolated
// environments) are rejected as a configuration error.
type ProcessEnvironment struct {
	Set   map[string]string
	Unset []string
}

// RunEvent is one sanitized structured run event. It is the same type and JSON
// shape (including schema_version) as a line of the CLI -events-file NDJSON.
// It carries correlation and allowlisted activity metadata only: never prompts,
// model text, tool arguments or credentials. Unlike RawEvent it is safe to
// persist or log. Event types are "start", "progress" and "final".
type RunEvent = runevents.Event

type Request struct {
	// ModelBinding pins a RunModel continuation to the account that created it.
	ModelBinding *ModelBinding
	// ProviderID confines RunModel to this catalog provider. Empty uses automatic routing.
	ProviderID string
	// Context opts into AGH's versioned execution contract.
	Context *ContextExecution `json:"context,omitempty"`
	// ProcessEnvironment optionally changes this run's child environment only.
	// Nil leaves the environment unchanged.
	ProcessEnvironment *ProcessEnvironment
	// PresetDocuments are caller-reviewed instructions, never ambient files.
	PresetDocuments []PresetDocument
	// EnvironmentDirectory opts into an environment returned by NewEnvironment.
	// Directory must be its Workspace; task directories are explicit add-dirs.
	EnvironmentDirectory       string
	Monitor                    *MonitorOptions
	Native                     *NativeControls
	RunID, CallerRunID, Caller string
	// RecordHistory opts into the standard private Offload run log. The caller
	// must not also append this result. CLI callers leave it false.
	RecordHistory          bool
	Task, Directory, Model string
	NativeSessionID        string
	// CodexHome pins the account home recorded by the prior native invocation.
	CodexHome             string
	AdditionalDirectories []string
	Instructions          []byte
	InstructionsFile      string
	Write                 bool // File-change authorization, including Antigravity ACP edit requests; does not add filesystem containment.
	ExecutionPolicy       string
	CodexSandbox          string
	ToolsDisabled         bool
	AllowedTools          string
	DisallowedTools       string
	OnUnsupportedTools    string
	Timeout               *time.Duration // Nil uses 30m; zero/negative expires immediately, like CLI -t.
	IdleTimeout           *time.Duration
	StartedAt             time.Time
	AllowSalvage          bool // Explicit CLI compatibility; defaults to no additional model invocation.
	OnEvent               func(RawEvent) error
	// OnRunEvent receives sanitized RunEvents: start (run ID, backend and the
	// requested session), one progress per native output line, and final. The
	// native session ID appears once the backend reports it. It is independent
	// of OnEvent and Capture and may be used with either. Like OnEvent it is
	// called synchronously and in order, so a slow callback blocks the run. A
	// returned error stops the invocation with error kind "events_io" and is
	// retained in RunError.Cause. A start error prevents the native launch.
	OnRunEvent func(RunEvent) error
	// OnTurnInput opts into adding user messages while the run works. Once the
	// turn runs, it is called once, from another goroutine, with a function
	// that may be called until Run returns. That function returns nil when the
	// run took the message and will answer it:
	//   - the Codex app-server steers the running turn with it;
	//   - Claude answers it in a further turn of the same process, started when
	//     the running turn ends, and that turn's report is joined to
	//     Result.Report. Claude Code hands a mid-turn message to the model in a
	//     form that some gateways drop silently, so it is not used.
	// It returns an error matching ErrTurnClosed when the run had ended and
	// the message was not taken; the caller still holds it. Any other error
	// leaves delivery unknown. Added text is not passed to Capture.
	//
	// It requires Native controls on Claude or the Codex app-server, without
	// Context, Extraction or JSONSchema.
	OnTurnInput func(add func(text string) error)
	Capture     Capture
}

// ErrTurnClosed is returned by the function given to Request.OnTurnInput when
// the run no longer accepts input. The message was not taken.
var ErrTurnClosed = worker.ErrTurnClosed

// Result is execution evidence, never task acceptance. Missing usage/cost stays
// nil. RawRecord preserves the complete private CLI/history-compatible record.
type Result struct {
	ModelBinding                                *ModelBinding   `json:"model_binding,omitempty"`
	ContextReceipt                              *ContextReceipt `json:"context_receipt,omitempty"`
	EnvironmentDirectory                        string
	MonitorError                                error
	NativeStderr                                string
	NativeExitCode                              *int
	StructuredOutput                            json.RawMessage
	RunID, CallerRunID, Profile, Backend, Model string
	// RequestedModel is configuration intent; ObservedModel is native evidence.
	// Empty ObservedModel means unavailable, never an inferred profile fallback.
	RequestedModel, ObservedModel      string
	NativeSessionID, Status, ErrorKind string
	NativeProtocol                     string
	Report, Error, Cleanup             string
	ExitCode                           int
	Usage                              json.RawMessage
	// PartialUsage is an observed lower bound, never a complete invocation total.
	PartialUsage json.RawMessage
	CostUSD      *float64
	ElapsedMS    *int64
	RawRecord    json.RawMessage
	// History failure is independent of execution: never retry native work to
	// repair it. These fields are populated only when RecordHistory is true.
	HistoryRecorded bool
	HistoryError    error
}

// RunError distinguishes execution failure from a successful report. Cause
// retains context cancellation/deadline and observer errors when available.
type RunError struct {
	Kind, Status string
	ExitCode     int
	Cause        error
}

func (e *RunError) Error() string {
	return fmt.Sprintf("offload execution: %s (status=%s, exit=%d)", e.Kind, e.Status, e.ExitCode)
}
func (e *RunError) Unwrap() error { return e.Cause }

// Client snapshots a validated profile and is safe for concurrent independent
// runs. Callers must serialize turns of the same native session. Standard
// Offload account/state homes remain process-wide; the client does not own them.
type Client struct {
	cfg     Config
	profile config.Profile
	limits  config.Limits
}

var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
var activeRuns sync.Map

func internalProfile(p Profile) config.Profile {
	return config.Profile{Disabled: p.Disabled, Backend: p.Backend, BaseURL: p.BaseURL, Model: p.Model,
		ReasoningEffort: p.ReasoningEffort, ServiceTier: p.ServiceTier, Account: p.Account, CodexAccount: p.CodexAccount,
		IdleTimeout: p.IdleTimeout, Endpoint: p.Endpoint, AuthMode: p.AuthMode, TokenCmd: p.TokenCmd, Token: p.Token}
}

// New validates explicit configuration; it starts no process and loads no
// credentials. Use LoadConfig to opt into reading a named installed profile.
func New(c Config) (*Client, error) {
	if strings.TrimSpace(c.ProfileName) == "" {
		return nil, errors.New("execution requires an explicit profile name")
	}
	profiles := config.Config{Profiles: map[string]config.Profile{c.ProfileName: internalProfile(c.Profile)}}
	_, p, err := profiles.ResolveForRun(c.ProfileName)
	if err != nil {
		return nil, err
	}
	limits := config.Limits{MaxWorkers: c.Limits.MaxWorkers, GoMaxProcs: c.Limits.GoMaxProcs, GoParallelism: c.Limits.GoParallelism}
	return &Client{cfg: c, profile: p, limits: limits}, nil
}

// LoadConfig reads exactly the specified absolute config path and resolves an
// explicit profile/alias. It neither writes defaults nor uses OFFLOAD_PROFILE.
func LoadConfig(path, name string) (Config, error) {
	if !filepath.IsAbs(path) || strings.TrimSpace(name) == "" {
		return Config{}, errors.New("LoadConfig requires an absolute path and explicit profile name")
	}
	c, err := config.Load(path)
	if err != nil {
		return Config{}, err
	}
	canonical, p, err := c.ResolveForRun(name)
	if err != nil {
		return Config{}, err
	}
	return Config{ProfileName: canonical, Profile: Profile{Disabled: p.Disabled, Backend: p.Backend, BaseURL: p.BaseURL,
		Model: p.Model, ReasoningEffort: p.ReasoningEffort, ServiceTier: p.ServiceTier,
		Account: p.Account, CodexAccount: p.CodexAccount, IdleTimeout: p.IdleTimeout, Endpoint: p.Endpoint, AuthMode: p.AuthMode, TokenCmd: p.TokenCmd, Token: p.Token},
		Limits: Limits{MaxWorkers: c.Limits.MaxWorkers, GoMaxProcs: c.Limits.GoMaxProcs, GoParallelism: c.Limits.GoParallelism}}, nil
}

// Run owns one native invocation until cleanup completes. No Offload CLI is
// launched. History is appended only when explicitly requested. Raw events are ordered;
// observer errors stop this invocation. There are no retries/profile fallbacks.
func (c *Client) Run(ctx context.Context, req Request) (Result, error) {
	if req.ProviderID != "" {
		return modelSetupError(errors.New("provider selection requires RunModel"))
	}
	if req.Context != nil {
		return c.runContext(ctx, req)
	}
	return c.run(ctx, req, nil)
}

func (c *Client) run(ctx context.Context, req Request, managed *activeContextRun) (result Result, resultErr error) {
	started := req.StartedAt
	if started.IsZero() {
		started = time.Now()
	}
	id := req.RunID
	if id == "" {
		id = worker.NewRunID()
	}
	setupError := func(kind string, cause error) (Result, error) {
		elapsed := time.Since(started).Milliseconds()
		r := Result{RunID: id, CallerRunID: req.CallerRunID, Profile: c.cfg.ProfileName,
			Backend: c.profile.BackendName(), Model: c.profile.Model, Status: "error",
			ErrorKind: kind, ExitCode: 2, Error: cause.Error(), ElapsedMS: &elapsed}
		model := req.Model
		if model == "" {
			model = c.profile.Model
		}
		r.Model = model
		r.RawRecord, _ = json.Marshal(history.Record{RunID: id, CallerRunID: req.CallerRunID,
			Caller: history.CallerOrUnspecified(req.Caller), TS: started.Format("2006-01-02 15:04:05"),
			Profile: r.Profile, Backend: r.Backend, Model: model, Task: req.Task, Dir: req.Directory,
			Status: r.Status, ErrorKind: kind, Error: r.Error, Result: r.Error, ExitCode: &r.ExitCode, ElapsedMs: &elapsed})
		return r, &RunError{Kind: kind, Status: r.Status, ExitCode: r.ExitCode, Cause: cause}
	}
	if !runIDPattern.MatchString(id) {
		return setupError("configuration", errors.New("run ID must contain 1-128 safe correlation characters"))
	}
	if _, busy := activeRuns.LoadOrStore(id, struct{}{}); busy {
		return setupError("configuration", errors.New("run ID is already active in this process"))
	}
	defer activeRuns.Delete(id)
	var monitor *monitoring
	defer func() {
		if req.RecordHistory {
			var record history.Record
			if err := json.Unmarshal(result.RawRecord, &record); err != nil {
				result.HistoryError = fmt.Errorf("decode execution history: %w", err)
			} else {
				result.HistoryError = history.Append(history.Path(), record)
				result.HistoryRecorded = result.HistoryError == nil
			}
		}
		if monitor != nil {
			monitor.finishResult(&result)
		}
	}()
	if err := ctx.Err(); err != nil {
		kind := "canceled"
		if errors.Is(err, context.DeadlineExceeded) {
			kind = "timeout"
		}
		return setupError(kind, errors.Join(ctx.Err(), context.Cause(ctx)))
	}
	if strings.TrimSpace(req.Task) == "" || !filepath.IsAbs(req.Directory) {
		return setupError("configuration", errors.New("execution requires a task and absolute working directory"))
	}
	if info, err := os.Stat(req.Directory); err != nil || !info.IsDir() {
		return setupError("configuration", errors.New("working directory must exist"))
	}
	if len(req.PresetDocuments) > 0 {
		if req.Native == nil || !req.Native.CallerContext || req.Native.Extraction || req.InstructionsFile != "" {
			return setupError("configuration", errors.New("preset documents require native caller context without extraction or an instructions file"))
		}
		compiled, err := compilePresetDocuments(req.Instructions, req.PresetDocuments)
		if err != nil {
			return setupError("configuration", err)
		}
		req.Instructions = compiled
	}
	if len(req.Instructions) > 256<<10 || len(req.Instructions) > 0 && req.InstructionsFile != "" {
		return setupError("configuration", errors.New("instructions must fit 256KiB and cannot combine bytes with a file"))
	}
	timeout := 30 * time.Minute
	if req.Timeout != nil {
		timeout = *req.Timeout
	}
	maxWorkers, err := c.limits.EffectiveMaxWorkers()
	if err != nil {
		return setupError("configuration", err)
	}
	native := nativeSnapshot(req.Native)
	if c.profile.BackendName() == "codex" && native != nil && native.CallerContext && (len(req.Instructions) > 0 || req.InstructionsFile != "") && req.EnvironmentDirectory == "" {
		return setupError("configuration", errors.New("Codex native instructions require an isolated execution environment"))
	}
	if native != nil && (req.AllowSalvage || (native.Extraction || native.RestrictedReadOnly) && len(req.AdditionalDirectories) > 0) {
		return setupError("unsupported_controls", errors.New("host native controls cannot salvage or widen isolated execution directories"))
	}
	if err := native.Validate(c.profile.BackendName(), req.NativeSessionID, req.ToolsDisabled); err != nil {
		return setupError("unsupported_controls", err)
	}
	if req.OnTurnInput != nil {
		backend := c.profile.BackendName()
		if managed != nil || native == nil || native.Extraction || native.JSONSchema != "" ||
			backend != "claude" && !(backend == "codex" && native.CodexAppServer) {
			return setupError("unsupported_controls", errors.New("turn input requires native controls on Claude or the Codex app-server, without context execution, extraction or structured output"))
		}
	}
	envSet, envUnset, err := validateProcessEnvironment(req.ProcessEnvironment, req.EnvironmentDirectory != "")
	if err != nil {
		return setupError("configuration", err)
	}
	if managed != nil && managed.codexAPIKey != "" {
		envSet = map[string]string{"OPENAI_API_KEY": managed.codexAPIKey}
	}
	redact := worker.EnvSecrets(envSet)
	// Only the Claude adapter passes the profile token to the child.
	if managed != nil && c.profile.BackendName() == "claude" && c.profile.Token != "" {
		redact = map[string]string{"ANTHROPIC_AUTH_TOKEN": c.profile.Token}
	}
	o := worker.Opts{EnvSet: envSet, EnvUnset: envUnset, ProfileName: c.cfg.ProfileName, Profile: c.profile, Model: req.Model,
		EnvironmentDirectory: req.EnvironmentDirectory,
		Native:               native,
		CodexHome:            req.CodexHome, RunID: id, CallerRunID: req.CallerRunID, Caller: req.Caller,
		Task: req.Task, Dir: req.Directory, AddDirs: slices.Clone(req.AdditionalDirectories), Resume: req.NativeSessionID,
		Instructions: bytes.Clone(req.Instructions), InstructionsFile: req.InstructionsFile,
		Write: req.Write, ExecutionPolicy: req.ExecutionPolicy, CodexSandbox: req.CodexSandbox,
		ToolsDisabled: req.ToolsDisabled, AllowedTools: req.AllowedTools, DisallowedTools: req.DisallowedTools,
		OnUnsupportedTools: req.OnUnsupportedTools, Timeout: timeout, StartedAt: started,
		NoSalvage: !req.AllowSalvage, MaxWorkers: maxWorkers, Limits: c.limits, Transcript: req.Capture,
		OnTurnInput: req.OnTurnInput}
	if managed != nil {
		o.Context = &worker.ContextDispatch{
			Clean: managed.mode == RuntimeClean, Executable: managed.executable,
			BeforeStart: managed.authorize, Dispatched: func() { managed.dispatched.Store(true) },
			Injected: func() { managed.injected.Store(true) },
		}
	}
	if o.Model == "" {
		o.Model = c.profile.Model
	}
	if req.IdleTimeout != nil {
		idle := *req.IdleTimeout
		o.IdleTimeout = &idle
	}
	for _, dir := range o.AddDirs {
		if !filepath.IsAbs(dir) {
			return setupError("configuration", errors.New("additional directories must be absolute"))
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return setupError("configuration", errors.New("additional directory must exist"))
		}
	}
	if req.Monitor != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		monitor, err = c.startMonitoring(req, id, o.Model, cancel)
		if err != nil {
			return setupError("monitor", err)
		}
		if monitor.capture != nil {
			o.Transcript = monitor.capture
		}
	}
	var observerErr error
	var runEvents *runevents.Writer
	if req.OnRunEvent != nil {
		runEvents = runevents.New(nil, func(e runevents.Event) error {
			err := req.OnRunEvent(e)
			observerErr = errors.Join(observerErr, err)
			return err
		}, history.Record{RunID: id, CallerRunID: req.CallerRunID, Caller: req.Caller,
			Session: req.NativeSessionID, Backend: c.profile.BackendName(), Model: o.Model})
		if err := runEvents.Emit("start", "", "", nil); err != nil {
			return setupError("events_io", err)
		}
		o.OnLine = runEvents.Progress
	}
	if req.OnEvent != nil {
		progress := o.OnLine
		o.OnLine = func(line []byte) error {
			protocol := ""
			if native != nil && native.CodexAppServer {
				protocol = "codex-app-server"
			}
			if c.profile.BackendName() == "agy" {
				protocol = worker.AgyProtocol
			}
			err := req.OnEvent(RawEvent{RunID: id, CallerRunID: req.CallerRunID, Backend: c.profile.BackendName(), NativeProtocol: protocol, Data: redactEnvValues(line, redact)})
			observerErr = errors.Join(observerErr, err)
			if err != nil || progress == nil {
				return err
			}
			return progress(line)
		}
	}
	record, runErr := worker.Run(ctx, o)
	if runEvents != nil {
		// A sticky start/progress error is already recorded in observerErr.
		_ = runEvents.Emit("final", "", "", &record)
	}
	if monitor != nil {
		record.ResumedFrom = req.Monitor.ResumedFrom
		if monitor.capture != nil {
			record.Transcript = "captured"
		}
	}
	record.Result = string(redactEnvValues([]byte(record.Result), redact))
	record.NativeStderr = string(redactEnvValues([]byte(record.NativeStderr), redact))
	record.Error = string(redactEnvValues([]byte(record.Error), redact))
	if managed != nil && len(record.StructuredOutput) > 0 && len(redact) > 0 {
		redacted := redactEnvValues(record.StructuredOutput, redact)
		if !bytes.Equal(redacted, record.StructuredOutput) {
			record.StructuredOutput = nil
		}
	}
	raw, encodeErr := json.Marshal(record)
	usage, _ := json.Marshal(record.Usage)
	if record.Usage == nil {
		usage = nil
	}
	var partialUsage json.RawMessage
	if record.UsageScope == "partial_run" {
		partialUsage, usage = usage, nil
	}
	exit := -1
	if record.ExitCode != nil {
		exit = *record.ExitCode
	}
	result = Result{NativeStderr: record.NativeStderr, NativeExitCode: record.NativeExitCode, StructuredOutput: record.StructuredOutput, RunID: record.RunID, CallerRunID: record.CallerRunID, Profile: record.Profile,
		EnvironmentDirectory: record.EnvironmentDirectory,
		NativeProtocol:       record.NativeProtocol,
		Backend:              record.Backend, Model: record.Model, RequestedModel: record.RequestedModel, ObservedModel: record.ObservedModel, NativeSessionID: record.Session,
		Status: record.Status, ErrorKind: record.ErrorKind, ExitCode: exit, Report: record.Result,
		Error: record.Error, Cleanup: record.Cleanup, Usage: usage, PartialUsage: partialUsage, CostUSD: record.CostUSD,
		ElapsedMS: record.ElapsedMs, RawRecord: raw}
	if record.Status == "ok" && runErr == nil && encodeErr == nil && observerErr == nil && record.Cleanup == "" {
		return result, nil
	}
	if record.Status != "ok" && ctx.Err() != nil {
		runErr = errors.Join(runErr, ctx.Err(), context.Cause(ctx))
	}
	if record.ErrorKind == "timeout" {
		runErr = errors.Join(runErr, context.DeadlineExceeded)
	}
	if record.Cleanup != "" {
		result.ErrorKind = "cleanup"
		runErr = errors.Join(runErr, errors.New("native process cleanup remains unresolved"))
	}
	cause := errors.Join(runErr, record.NativeCause, encodeErr, observerErr)
	if cause == nil {
		cause = errors.New("native execution did not complete successfully")
	}
	return result, &RunError{Kind: result.ErrorKind, Status: result.Status, ExitCode: exit, Cause: cause}
}

func validateProcessEnvironment(pe *ProcessEnvironment, isolated bool) (map[string]string, []string, error) {
	if pe == nil {
		return nil, nil, nil
	}
	check := func(name string) error {
		if name == "" || strings.ContainsAny(name, "=\x00") {
			return errors.New("invalid process environment variable name")
		}
		u := strings.ToUpper(name)
		switch {
		case strings.HasPrefix(u, "ANTHROPIC_"), strings.HasPrefix(u, "CLAUDE_CODE_"), strings.HasPrefix(u, "CODEX_"),
			u == "CLAUDE_CONFIG_DIR", u == "OPENAI_API_KEY", u == "OFFLOAD_CLAUDE", u == "OFFLOAD_CODEX":
			return errors.New("process environment cannot change a variable owned by Offload")
		case isolated && (u == "HOME" || strings.HasPrefix(u, "XDG_")):
			return errors.New("process environment cannot change isolated environment locations")
		}
		return nil
	}
	var set map[string]string
	if len(pe.Set) > 0 {
		set = make(map[string]string, len(pe.Set))
	}
	for k, v := range pe.Set {
		if err := check(k); err != nil {
			return nil, nil, err
		}
		if strings.ContainsRune(v, 0) {
			return nil, nil, errors.New("invalid process environment variable value")
		}
		set[k] = v
	}
	for _, k := range pe.Unset {
		if err := check(k); err != nil {
			return nil, nil, err
		}
	}
	return set, slices.Clone(pe.Unset), nil
}

// redactEnvValues returns a copy of line with caller-supplied environment
// values replaced, so a backend echoing them cannot expose them in events.
func redactEnvValues(line []byte, set map[string]string) []byte {
	out := bytes.Clone(line)
	for _, v := range set {
		if v != "" {
			escaped, _ := json.Marshal(v)
			if len(escaped) > 2 && string(escaped[1:len(escaped)-1]) != v {
				out = bytes.ReplaceAll(out, escaped[1:len(escaped)-1], []byte("[REDACTED]"))
			}
			out = bytes.ReplaceAll(out, []byte(v), []byte("[REDACTED]"))
		}
	}
	return out
}
