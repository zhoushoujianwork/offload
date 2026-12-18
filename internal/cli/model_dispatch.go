package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
	"github.com/zhoushoujianwork/offload/internal/modelpool"
	"github.com/zhoushoujianwork/offload/internal/modelroute"
	"github.com/zhoushoujianwork/offload/internal/runcontrol"
	"github.com/zhoushoujianwork/offload/internal/worker"
	"github.com/zhoushoujianwork/offload/pkg/execution"
)

type cliModelDispatch struct {
	offers   []modelpool.Offer
	deadline time.Time
}

func planModelDispatch(ctx context.Context, cfg *config.Config, dir, model string, deadline time.Time,
	requirements modelroute.Requirements) (*cliModelDispatch, error) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	catalog, err := modelpool.Discover(ctx, config.Path(), cfg, dir, false)
	if err != nil {
		return nil, err
	}
	offers, err := catalog.Offers(model)
	if err != nil {
		return nil, err
	}
	offers, err = modelroute.Select(offers, requirements, time.Now())
	if err != nil {
		return nil, err
	}
	return &cliModelDispatch{offers: offers, deadline: deadline}, nil
}

func routedProfile(offer modelpool.Offer) (string, config.Profile) {
	p := offer.Provider.Profile
	p.Model, p.GatewayAccount = offer.RawModelID, false
	return firstNonEmpty(offer.Provider.ProfileName, offer.Provider.ID), p
}

func routedFingerprint(offer modelpool.Offer) string {
	name, profile := routedProfile(offer)
	return execution.ProfileFingerprint(publicExecutionConfig(worker.Opts{ProfileName: name, Profile: profile}))
}

func modelProvider(cfg *config.Config, id string) (modelpool.Provider, bool) {
	for _, provider := range modelpool.Providers(cfg) {
		if provider.ID == id && provider.Profile.Available() {
			return provider, true
		}
	}
	return modelpool.Provider{}, false
}

func pinnedCLIModel(cfg *config.Config, id, model, backend, raw, fingerprint string) (modelpool.Offer, error) {
	provider, ok := modelProvider(cfg, id)
	if !ok || provider.Backend != backend || raw == "" {
		return modelpool.Offer{}, errors.New("the original model account is unavailable")
	}
	offer := modelpool.Offer{ModelID: model, RawModelID: raw, Provider: provider}
	if fingerprint == "" || routedFingerprint(offer) != fingerprint {
		return modelpool.Offer{}, errors.New("the original model account configuration changed; restore it before resuming")
	}
	return offer, nil
}

func cliRouteInfo(offer modelpool.Offer) runcontrol.Route {
	name, profile := routedProfile(offer)
	return runcontrol.Route{Profile: name, Backend: profile.BackendName(), Model: offer.RawModelID,
		ProfileFingerprint: routedFingerprint(offer), ModelRouteID: offer.ModelID, ModelProviderID: offer.Provider.ID}
}

func (plan *cliModelDispatch) run(ctx context.Context, initial worker.Opts, registration *runcontrol.Registration,
	stderr io.Writer, effortOverride, tierOverride bool) (history.Record, worker.Opts) {
	var result history.Record
	last := initial
	var switches []history.ProfileSwitch
	var from, reason string
	for index, offer := range plan.offers {
		if ctx.Err() != nil || (!plan.deadline.IsZero() && time.Now().After(plan.deadline)) {
			break
		}
		cfg, err := config.Load(config.Path())
		if err != nil {
			break
		}
		p, ok := modelProvider(cfg, offer.Provider.ID)
		if !ok || !modelpool.IsModelAllowed(config.Path(), p.ID, offer.ModelID) ||
			p.Kind == modelpool.KindGateway && !p.Profile.SameGatewayAccount(offer.Provider.Profile) {
			continue
		}
		offer.Provider = p
		o := initial
		o.ProfileName, o.Profile = routedProfile(offer)
		o.Model = offer.RawModelID
		o.NoSalvage = true
		if effortOverride {
			o.Profile.ReasoningEffort = initial.Profile.ReasoningEffort
		}
		if tierOverride {
			o.Profile.ServiceTier = initial.Profile.ServiceTier
		}
		if !plan.deadline.IsZero() {
			o.Timeout = time.Until(plan.deadline)
		}
		route := cliRouteInfo(offer)
		if err := registration.UpdateRoute(route); err != nil {
			fmt.Fprintln(stderr, "offload: could not persist the selected account")
			break
		}
		if from != "" {
			switches = append(switches, history.ProfileSwitch{From: from, To: route.ModelProviderID, Reason: reason})
			fmt.Fprintf(stderr, "[offload] %s on %s; trying %s for %s\n", reason, from, route.ModelProviderID, route.ModelRouteID)
		}
		observedWork := false
		o.OnLine = func(line []byte) error {
			observedWork = observedWork || mayContainToolActivity(line)
			if initial.OnLine != nil {
				return initial.OnLine(line)
			}
			return nil
		}
		last = o
		result = runExecution(ctx, o)
		modelroute.NoteResult(offer, result, time.Now())
		result.ModelRouteID, result.ModelProviderID, result.RoutedProfileFingerprint = route.ModelRouteID, route.ModelProviderID, route.ProfileFingerprint
		result.ProfileSwitches = switches
		var canRetry bool
		reason, canRetry = modelroute.RetryReason(result)
		if !canRetry || observedWork || o.Resume != "" || index == len(plan.offers)-1 {
			return result, last
		}
		from = route.ModelProviderID
	}
	if result.RunID == "" {
		message, kind, code := "no eligible account remains for the selected model", "configuration", 2
		if ctx.Err() != nil {
			message, kind, code = "model execution canceled", "canceled", 1
		} else if !plan.deadline.IsZero() && time.Now().After(plan.deadline) {
			message, kind, code = "model execution timed out before launch", "timeout", 124
		}
		result = history.Record{RunID: initial.RunID, Caller: initial.Caller, CallerRunID: initial.CallerRunID,
			TS: initial.StartedAt.Format("2006-01-02 15:04:05"), Task: initial.Task, Dir: initial.Dir,
			Profile: initial.ProfileName, Backend: initial.Profile.BackendName(), Model: initial.Model,
			Status: "error", ErrorKind: kind, Error: message, Result: message, ExitCode: &code}
	}
	return result, last
}

func mayContainToolActivity(line []byte) bool {
	for _, marker := range []string{"tool_use", "tool_call", "tool_call_update", "command_execution", "file_change", "patch_apply", "mcp_tool"} {
		// Treat ambiguous output conservatively. This check only suppresses retries.
		if bytes.Contains(line, []byte(marker)) {
			return true
		}
	}
	return false
}
