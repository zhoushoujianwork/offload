package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/modelpool"
	"github.com/zhoushoujianwork/offload/internal/modelroute"
)

// ModelInfo describes one catalog ID and the number of accounts offering it.
type ModelInfo = modelpool.Model

// ListModels returns the redacted model directory. No prompts are submitted.
func ListModels(ctx context.Context, path, directory string, refresh bool) ([]ModelInfo, error) {
	cfg, err := loadModelConfig(path)
	if err != nil {
		return nil, err
	}
	catalog, err := modelpool.Discover(ctx, path, cfg, directory, refresh)
	return catalog.Models, err
}

// ErrModelProviderUnavailable means the selected provider cannot run the model.
var ErrModelProviderUnavailable = errors.New("selected provider cannot run the model")

// ModelProvider is a redacted, currently eligible model and provider pair.
type ModelProvider struct {
	ModelID      string `json:"model_id"`
	ModelName    string `json:"model_name"`
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	Backend      string `json:"backend"`
}

// ListModelProviders returns pairs that satisfy the request's execution controls.
// Only Directory, ProviderID and selection controls in req are consulted.
// No task is submitted and no credentials appear in the returned pairs.
func ListModelProviders(ctx context.Context, path string, req Request, refresh bool) ([]ModelProvider, error) {
	cfg, err := loadModelConfig(path)
	if err != nil {
		return nil, err
	}
	catalog, err := modelpool.DiscoverForProvider(ctx, path, cfg, req.Directory, refresh, req.ProviderID)
	if err != nil {
		return nil, err
	}
	pairs := make([]ModelProvider, 0)
	need := modelRequirements(req)
	for _, model := range catalog.Models {
		offers, err := catalog.Offers(model.ID)
		if err != nil {
			continue
		}
		if req.Context != nil {
			offers = matchAuthorizedProfile(offers, req.Context.Envelope.Runtime.Profile)
		}
		eligible, err := modelroute.Select(offers, need, time.Now())
		if err != nil {
			continue
		}
		for _, offer := range eligible {
			p := offer.Provider
			name := p.DisplayName
			if name == "" {
				name = p.Name
			}
			pairs = append(pairs, ModelProvider{ModelID: model.ID, ModelName: model.Name,
				ProviderID: p.ID, ProviderName: name, Backend: p.Backend})
		}
	}
	return pairs, nil
}

// ModelBinding carries the runtime identity of a model-routed session.
// Pass it back unmodified as Request.ModelBinding to continue the session.
type ModelBinding struct {
	ModelID         string `json:"model_id"`
	ProviderID      string `json:"provider_id"`
	Backend         string `json:"backend"`
	RawModelID      string `json:"raw_model_id"`
	RuntimeDigest   string `json:"runtime_digest"`
	NativeSessionID string `json:"native_session_id"`
}

// RunModel selects an account for Request.Model or the global default
// model. Each attempt owns its native process and events. CallerRunID is stable
// across attempted accounts. Resume is pinned and never enters the account pool.
func RunModel(ctx context.Context, path string, req Request) (Result, error) {
	cfg, err := loadModelConfig(path)
	if err != nil {
		return modelSetupError(err)
	}
	if !filepath.IsAbs(req.Directory) || strings.TrimSpace(req.Task) == "" {
		return modelSetupError(errors.New("execution requires a task and absolute working directory"))
	}
	if req.CodexHome != "" {
		return modelSetupError(errors.New("model routing takes the Codex home from the selected account"))
	}
	if req.StartedAt.IsZero() {
		req.StartedAt = time.Now()
	}
	timeout := 30 * time.Minute
	if req.Timeout != nil {
		timeout = *req.Timeout
	}
	deadline := req.StartedAt.Add(timeout)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if req.ModelBinding != nil || req.NativeSessionID != "" {
		return resumeModel(ctx, cfg, req)
	}
	model := req.Model
	if model == "" {
		model = cfg.DefaultModel
	}
	if model == "" {
		return modelSetupError(errors.New("select a model or configure a model default"))
	}
	catalog, err := modelpool.DiscoverForProvider(ctx, path, cfg, req.Directory, false, req.ProviderID)
	if err != nil {
		return modelSetupError(err)
	}
	offers, err := catalog.Offers(model)
	if err != nil {
		return modelSetupError(providerSelectionError(req.ProviderID, err))
	}
	if req.Context != nil {
		offers = matchAuthorizedProfile(offers, req.Context.Envelope.Runtime.Profile)
	}
	offers, err = modelroute.Select(offers, modelRequirements(req), time.Now())
	if err != nil {
		return modelSetupError(providerSelectionError(req.ProviderID, err))
	}
	return runModelOffers(ctx, path, req, offers, deadline)
}

func providerSelectionError(providerID string, err error) error {
	if providerID == "" {
		return err
	}
	return fmt.Errorf("%w: %w", ErrModelProviderUnavailable, err)
}

func modelRequirements(req Request) modelroute.Requirements {
	need := modelroute.Requirements{
		ToolRestrictions: req.OnUnsupportedTools != "ignore" && (req.ToolsDisabled || req.AllowedTools != "" || req.DisallowedTools != ""),
		CodexSandbox:     req.CodexSandbox != "",
		Supports: func(p config.Profile) bool {
			snapshot := nativeSnapshot(req.Native)
			return snapshot.Validate(p.BackendName(), "", req.ToolsDisabled) == nil &&
				(req.OnTurnInput == nil || p.BackendName() == "claude" ||
					p.BackendName() == "codex" && req.Native != nil && req.Native.CodexAppServer)
		},
	}
	if req.Context != nil {
		need.ForceBackend = req.Context.Envelope.Runtime.Adapter
	}
	return need
}

func matchAuthorizedProfile(offers []modelpool.Offer, name string) []modelpool.Offer {
	var matching []modelpool.Offer
	for _, offer := range offers {
		if providerProfileName(offer.Provider) == name {
			matching = append(matching, offer)
		}
	}
	return matching
}

func runModelOffers(ctx context.Context, path string, req Request, offers []modelpool.Offer, deadline time.Time) (Result, error) {
	var result Result
	var runErr error
	var switches []history.ProfileSwitch
	var from, reason string
	originalEvent := req.OnRunEvent
	for _, offer := range offers {
		if ctx.Err() != nil {
			return modelSetupError(ctx.Err())
		}
		cfg, err := loadModelConfig(path)
		if err != nil {
			return modelSetupError(err)
		}
		p, found := findModelProvider(cfg, offer.Provider.ID)
		if !found || !p.Profile.Available() || !modelpool.IsModelAllowed(path, p.ID, offer.ModelID) ||
			p.Kind == modelpool.KindGateway && !p.Profile.SameGatewayAccount(offer.Provider.Profile) {
			continue
		}
		offer.Provider = p
		if from != "" {
			switches = append(switches, history.ProfileSwitch{From: from, To: p.ID, Reason: reason})
		}
		working := req
		if from != "" {
			working.RunID = ""
		}
		remaining := time.Until(deadline)
		working.Timeout = &remaining
		observedWork := false
		working.OnRunEvent = func(event RunEvent) error {
			observedWork = observedWork || event.ToolCategory != ""
			if originalEvent != nil {
				return originalEvent(event)
			}
			return nil
		}
		var rec history.Record
		result, rec, runErr = runModelOffer(ctx, cfg, working, offer, switches)
		var canRetry bool
		reason, canRetry = modelroute.RetryReason(rec)
		if runErr == nil || !canRetry || observedWork || req.Context != nil || req.OnTurnInput != nil {
			return result, runErr
		}
		from = p.ID
	}
	if runErr != nil {
		return result, runErr
	}
	return modelSetupError(providerSelectionError(req.ProviderID, errors.New("no available account remains for the selected model")))
}

func resumeModel(ctx context.Context, cfg *config.Config, req Request) (Result, error) {
	binding := req.ModelBinding
	if binding == nil || binding.NativeSessionID == "" || binding.RawModelID == "" ||
		(binding.NativeSessionID != req.NativeSessionID && req.NativeSessionID != "") ||
		(req.Model != "" && req.Model != binding.ModelID && req.Model != binding.RawModelID) ||
		(req.ProviderID != "" && req.ProviderID != binding.ProviderID) {
		return modelSetupError(errors.New("resuming a model run requires its original model binding"))
	}
	p, found := findModelProvider(cfg, binding.ProviderID)
	if !found || p.Backend != binding.Backend || !p.Profile.Available() {
		return modelSetupError(errors.New("the original model account is unavailable"))
	}
	offer := modelpool.Offer{ModelID: binding.ModelID, RawModelID: binding.RawModelID, Provider: p}
	if ProfileFingerprint(modelExecutionConfig(cfg, offer)) != binding.RuntimeDigest {
		return modelSetupError(errors.New("the original model account configuration changed"))
	}
	req.NativeSessionID = binding.NativeSessionID
	result, _, err := runModelOffer(ctx, cfg, req, offer, nil)
	return result, err
}

func runModelOffer(ctx context.Context, cfg *config.Config, req Request, offer modelpool.Offer, switches []history.ProfileSwitch) (Result, history.Record, error) {
	selected := modelExecutionConfig(cfg, offer)
	client, err := New(selected)
	if err != nil {
		result, err := modelSetupError(err)
		return result, history.Record{}, err
	}
	recordHistory := req.RecordHistory
	req.RecordHistory = false
	req.Model = offer.RawModelID
	req.ProviderID = ""
	req.AllowSalvage = false
	result, runErr := client.Run(ctx, req)
	binding := ModelBinding{ModelID: offer.ModelID, ProviderID: offer.Provider.ID, Backend: offer.Provider.Backend,
		RawModelID: offer.RawModelID, RuntimeDigest: ProfileFingerprint(selected), NativeSessionID: result.NativeSessionID}
	if binding.NativeSessionID != "" {
		result.ModelBinding = &binding
	}
	var record history.Record
	if len(result.RawRecord) > 0 && json.Unmarshal(result.RawRecord, &record) == nil {
		modelroute.NoteResult(offer, record, time.Now())
		record.ModelRouteID, record.ModelProviderID, record.RoutedProfileFingerprint = binding.ModelID, binding.ProviderID, binding.RuntimeDigest
		record.ProfileSwitches = switches
		result.RawRecord, _ = json.Marshal(record)
		if recordHistory {
			result.HistoryError = history.Append(history.Path(), record)
			result.HistoryRecorded = result.HistoryError == nil
		}
	}
	return result, record, runErr
}

func findModelProvider(cfg *config.Config, id string) (modelpool.Provider, bool) {
	for _, p := range modelpool.Providers(cfg) {
		if p.ID == id {
			return p, true
		}
	}
	return modelpool.Provider{}, false
}

func providerProfileName(p modelpool.Provider) string {
	if p.ProfileName != "" {
		return p.ProfileName
	}
	return p.ID
}

func modelExecutionConfig(cfg *config.Config, offer modelpool.Offer) Config {
	p := offer.Provider.Profile
	return Config{ProfileName: providerProfileName(offer.Provider),
		Profile: Profile{Backend: p.BackendName(), BaseURL: p.BaseURL, Model: offer.RawModelID,
			ReasoningEffort: p.ReasoningEffort, ServiceTier: p.ServiceTier, Account: p.Account, CodexAccount: p.CodexAccount,
			IdleTimeout: p.IdleTimeout, Endpoint: p.Endpoint, AuthMode: p.AuthMode, TokenCmd: p.TokenCmd, Token: p.Token},
		Limits: Limits{MaxWorkers: cfg.Limits.MaxWorkers, GoMaxProcs: cfg.Limits.GoMaxProcs, GoParallelism: cfg.Limits.GoParallelism}}
}

func loadModelConfig(path string) (*config.Config, error) {
	if !filepath.IsAbs(path) {
		return nil, errProfilePath
	}
	if err := config.CheckEnabledAt(path); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return &config.Config{}, nil
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, errConfigUnreadable
	}
	return cfg, nil
}

func modelSetupError(cause error) (Result, error) {
	kind, exit := "configuration", 2
	switch {
	case errors.Is(cause, context.Canceled):
		kind, exit = "canceled", 1
	case errors.Is(cause, context.DeadlineExceeded):
		kind, exit = "timeout", 124
	case errors.Is(cause, modelroute.ErrExhausted):
		kind, exit = "quota_exhausted", 1
	}
	return Result{Status: "error", ErrorKind: kind, ExitCode: exit, Error: cause.Error()},
		&RunError{Kind: kind, Status: "error", ExitCode: exit, Cause: cause}
}
