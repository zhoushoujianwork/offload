package modelpool

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/quota"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

const (
	catalogFreshFor = 5 * time.Minute
	catalogMaxAge   = 24 * time.Hour
	catalogTimeout  = 20 * time.Second
	catalogParallel = 6
	maxChoices      = 2000
)

// Discover refreshes eligible account catalogs and aggregates identical model
// IDs within each backend. Catalog failures are reported per provider.
func Discover(ctx context.Context, path string, cfg *config.Config, dir string, refresh bool) (Catalog, error) {
	return DiscoverForProvider(ctx, path, cfg, dir, refresh, "")
}

// DiscoverForProvider limits catalog requests to the selected provider when set.
func DiscoverForProvider(ctx context.Context, path string, cfg *config.Config, dir string, refresh bool, providerID string) (Catalog, error) {
	if !filepath.IsAbs(path) {
		return Catalog{}, ErrConfigPath
	}
	if err := config.CheckEnabledAt(path); err != nil {
		return Catalog{}, err
	}
	if err := ctx.Err(); err != nil {
		return Catalog{}, err
	}
	providers := Providers(cfg)
	if providerID != "" {
		providers = slices.DeleteFunc(providers, func(p Provider) bool { return p.ID != providerID })
	}
	results := make([][]worker.ModelChoice, len(providers))
	selections := make([]AccountSettings, len(providers))
	discovery, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	var wg sync.WaitGroup
	semaphore := make(chan struct{}, catalogParallel)
	for index := range providers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-discovery.Done():
			}
			p := &providers[index]
			settings, err := loadOrSeedAccountSettings(path, *p)
			if err != nil {
				p.Status, p.Reason = StatusUnavailable, "could not read model settings for this account"
				return
			}
			p.DisplayName = settings.displayName(*p)
			selections[index] = settings
			if !p.Disabled {
				results[index] = discoverProvider(discovery, path, dir, p, refresh)
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Catalog{}, err
	}
	catalog := Catalog{SchemaVersion: SchemaVersion, Models: []Model{}, Providers: providers,
		offers: make(map[string][]Offer), selected: make(map[string]bool)}
	if cfg != nil && cfg.DefaultModel != "" {
		catalog.selected[cfg.DefaultModel] = true
	}
	if catalog.Providers == nil {
		catalog.Providers = []Provider{}
	}
	models := make(map[string]Model)
	now := time.Now()
	for index, provider := range providers {
		allowed := make(map[string]bool, len(selections[index].AllowedModelIDs))
		for _, modelID := range selections[index].AllowedModelIDs {
			allowed[modelID] = true
			catalog.selected[modelID] = true
		}
		balance := quota.ModelsForProfile(provider.Profile, now)
		for _, choice := range dedupeClaudeGatewayChoices(provider, results[index]) {
			id, name := modelIdentity(provider, choice)
			if !allowed[id] {
				continue
			}
			model, exists := models[id]
			if !exists {
				model = Model{ID: id, Name: name, RawModelID: catalogRawID(provider, choice.ID), Backend: provider.Backend}
				if model.Backend == "claude" {
					model.LegacyAlias = claudeGatewayDottedAlias(model.RawModelID)
				}
			}
			model.Providers++
			if provider.available() {
				if balance(choice.ID).Status != "exhausted" &&
					quota.ModelRetryAt(provider.ID, choice.ID, provider.Profile, now).IsZero() {
					model.Available++
				}
				catalog.offers[id] = append(catalog.offers[id], Offer{ModelID: id, RawModelID: choice.ID, Provider: provider})
			}
			models[id] = model
		}
	}
	for _, model := range models {
		catalog.Models = append(catalog.Models, model)
	}
	sort.Slice(catalog.Models, func(i, j int) bool { return catalog.Models[i].ID < catalog.Models[j].ID })
	return catalog, nil
}

// A floating alias can point at different model versions on different
// gateways. Keep those selections provider-specific until the catalog names
// a concrete model. The published ID is still passed unchanged to the backend.
func modelIdentity(p Provider, choice worker.ModelChoice) (string, string) {
	id := p.Backend + ":" + catalogRawID(p, choice.ID)
	raw := strings.ToLower(choice.ID)
	if i := strings.LastIndexAny(raw, "/:"); i >= 0 {
		raw = raw[i+1:]
	}
	switch raw {
	case "default", "auto", "sonnet", "opus", "haiku":
	default:
		if !strings.HasSuffix(raw, "-latest") && !strings.HasSuffix(raw, "-default") {
			return id, choice.Name
		}
	}
	digest := sha256.Sum256([]byte(p.ID))
	suffix := fmt.Sprintf("@%x", digest[:8])
	id = id[:min(len(id), config.MaxModelIDBytes-len(suffix))]
	label := p.DisplayName
	if label == "" {
		label = p.Name
	}
	return id + suffix, choice.Name + " · " + label
}

// Gateways publish the three Claude 5.5 models either with the dotted version
// (claude-opus-5.5) or with the official hyphenated one (claude-opus-5-5), and
// both reach the same model. The catalog lists them once under the hyphenated
// key. This exact allowlist is the only rewrite: no other family, version, case
// or punctuation is merged.
var claudeGatewayDotted = map[string]string{
	"claude-opus-5.5":   "claude-opus-5-5",
	"claude-sonnet-5.5": "claude-sonnet-5-5",
	"claude-haiku-5.5":  "claude-haiku-5-5",
}

// claudeGatewayCanonicalID returns the catalog spelling of an allowlisted
// Claude 5.5 ID given in either spelling.
func claudeGatewayCanonicalID(id string) (string, bool) {
	if canonical, ok := claudeGatewayDotted[id]; ok {
		return canonical, true
	}
	return id, claudeGatewayDottedAlias(id) != ""
}

func claudeGatewayDottedAlias(id string) string {
	for dotted, canonical := range claudeGatewayDotted {
		if id == canonical {
			return dotted
		}
	}
	return ""
}

// catalogRawID is the raw ID a Model carries. Only a Claude gateway merges the
// allowlisted dotted spelling into the hyphenated one. Offers keep the ID the
// provider published, so each gateway receives exactly what it advertised.
func catalogRawID(p Provider, id string) string {
	if p.Backend == "claude" && p.Kind == KindGateway {
		if canonical, ok := claudeGatewayDotted[id]; ok {
			return canonical
		}
	}
	return id
}

// dedupeClaudeGatewayChoices keeps one choice per provider for each Claude 5.5
// model. When a gateway lists both spellings, the hyphenated one wins whatever
// the order. Every other choice, and every other provider, is untouched.
func dedupeClaudeGatewayChoices(p Provider, choices []worker.ModelChoice) []worker.ModelChoice {
	if p.Backend != "claude" || p.Kind != KindGateway {
		return choices
	}
	kept := make([]worker.ModelChoice, 0, len(choices))
	position := make(map[string]int)
	for _, choice := range choices {
		canonical, ok := claudeGatewayCanonicalID(choice.ID)
		if !ok {
			kept = append(kept, choice)
			continue
		}
		at, seen := position[canonical]
		switch {
		case !seen:
			position[canonical] = len(kept)
			kept = append(kept, choice)
		case choice.ID == canonical:
			kept[at] = choice
		}
	}
	return kept
}

// savedClaudeAlias maps a previously saved dotted Claude 5.5 ID, bare or
// qualified by the claude backend, to its catalog model ID.
func savedClaudeAlias(id string) (string, bool) {
	canonical, ok := claudeGatewayDotted[strings.TrimPrefix(id, "claude:")]
	return "claude:" + canonical, ok
}

// Model resolves a qualified ID, or an unqualified ID that one backend lists.
// A saved dotted Claude 5.5 ID that no model lists under that exact spelling
// resolves to the hyphenated model, so it keeps working when the gateway that
// published the dotted spelling is missing. An exact match, or an ambiguous
// unqualified ID, is never overridden by this fallback.
func (c Catalog) Model(id string) (Model, error) {
	for _, model := range c.Models {
		if model.ID == id {
			return model, nil
		}
	}
	var match Model
	for _, model := range c.Models {
		if model.RawModelID == id {
			if match.ID != "" {
				return Model{}, fmt.Errorf("%w: %q; include the backend", ErrAmbiguousModel, id)
			}
			match = model
		}
	}
	if match.ID == "" {
		if canonical, ok := savedClaudeAlias(id); ok {
			for _, model := range c.Models {
				if model.ID == canonical {
					return model, nil
				}
			}
		}
		return Model{}, fmt.Errorf("%w: %q", ErrUnknownModel, id)
	}
	return match, nil
}

// Offers returns the available account bindings for the exact model.
func (c Catalog) Offers(id string) ([]Offer, error) {
	model, err := c.Model(id)
	if err != nil {
		if errors.Is(err, ErrUnknownModel) && c.hasSelectedModel(id) {
			return nil, fmt.Errorf("%w: %q", ErrModelUnavailable, id)
		}
		return nil, err
	}
	offers := c.offers[model.ID]
	if len(offers) == 0 {
		return nil, fmt.Errorf("%w: %q", ErrModelUnavailable, model.ID)
	}
	return slices.Clone(offers), nil
}

func (c Catalog) hasSelectedModel(id string) bool {
	if c.selected[id] {
		return true
	}
	if canonical, ok := savedClaudeAlias(id); ok && c.selected[canonical] {
		return true
	}
	for selected := range c.selected {
		if _, raw, ok := strings.Cut(selected, ":"); ok && raw == id {
			return true
		}
	}
	return false
}

func discoverProvider(ctx context.Context, path, dir string, p *Provider, refresh bool) []worker.ModelChoice {
	cache := cacheFile(path, *p)
	saved := readCatalogCache(cache)
	showSaved := func() []worker.ModelChoice {
		if !saved.Checked.IsZero() {
			p.CheckedAt = saved.Checked.Format(time.RFC3339)
		}
		return saved.Models
	}
	if p.Status != StatusPending {
		return showSaved()
	}
	if !refresh && !saved.Stale && !saved.Unsafe && len(saved.Models) > 0 && time.Since(saved.Checked) < catalogFreshFor {
		p.Status = StatusOK
		return showSaved()
	}
	var models []worker.ModelChoice
	err := ctx.Err()
	if err == nil {
		models, _, _, err = worker.DiscoverModels(ctx, p.Profile, dir)
	}
	models = normalizeChoices(p.Profile, models)
	if err == nil && len(models) > 0 {
		p.Status = StatusOK
		saved = cachedCatalog{Checked: time.Now().UTC(), Models: models}
		writeCatalogCache(cache, saved)
		return showSaved()
	}
	p.Status, p.Reason = StatusUnavailable, "could not read the provider model catalog"
	if len(saved.Models) > 0 && err != nil {
		saved.Stale = true
		saved.Unsafe = saved.Unsafe || unsafeCachedCatalog(err)
		if !saved.Unsafe {
			p.Status, p.Reason = StatusStale, "refresh failed; showing the previous model catalog"
		}
		writeCatalogCache(cache, saved)
	}
	return showSaved()
}

func normalizeChoices(p config.Profile, choices []worker.ModelChoice) []worker.ModelChoice {
	models := make([]worker.ModelChoice, 0, min(len(choices), maxChoices))
	seen := make(map[string]bool)
	for _, choice := range choices {
		if config.ValidateModelID(p.BackendName()+":"+choice.ID) != nil || config.ValidateModelID(choice.ID) != nil ||
			seen[choice.ID] || includesCredential(choice.ID, p) {
			continue
		}
		choice.Name = strings.TrimSpace(choice.Name)
		if choice.Name == "" || len(choice.Name) > 300 || includesCredential(choice.Name, p) {
			choice.Name = choice.ID
		}
		seen[choice.ID] = true
		models = append(models, choice)
		if len(models) == maxChoices {
			break
		}
	}
	return models
}

func includesCredential(value string, p config.Profile) bool {
	return (len(p.Token) >= 3 && strings.Contains(value, p.Token)) ||
		(len(p.TokenCmd) >= 3 && strings.Contains(value, p.TokenCmd))
}

func unsafeCachedCatalog(err error) bool {
	message := err.Error()
	return strings.Contains(message, "HTTP 401") || strings.Contains(message, "HTTP 403") ||
		strings.Contains(message, "HTTP 404") || strings.Contains(message, "credentials are unavailable") ||
		strings.Contains(message, "account unavailable")
}
