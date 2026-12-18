package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

func TestGatewayCatalogKeepsAccountGroupsAndInvalidatesChangedCredentials(t *testing.T) {
	var calls atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusOK)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if code := status.Load(); code != http.StatusOK {
			w.WriteHeader(int(code))
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"alpha","display_name":"Alpha"},{"id":"alpha"},{"id":"invalid id"}]}`)
	}))
	defer gateway.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	t.Setenv("XDG_CONFIG_HOME", dir)
	original := config.Profile{BaseURL: gateway.URL, Token: "test-credential-one", Model: "legacy"}
	cfg := &config.Config{Profiles: map[string]config.Profile{"east": original, "east-alias": original}}
	get := func(refresh bool) Catalog {
		t.Helper()
		catalog, err := Discover(context.Background(), path, cfg, dir, refresh)
		if err != nil {
			t.Fatal(err)
		}
		return catalog
	}
	if err := writeAccountSettings(accountSettingsPath(path, "gateway:east"),
		AccountSettings{AllowedModelIDs: []string{"claude:alpha"}}, false); err != nil {
		t.Fatal(err)
	}
	first := get(false)
	offers, err := first.Offers("alpha")
	if err != nil || len(offers) != 1 || len(first.Models) != 1 || calls.Load() != 1 {
		t.Fatalf("expected one provider and one model, got %+v, error %v, calls %d", first, err, calls.Load())
	}
	raw, err := json.Marshal(first)
	if err != nil || strings.Contains(string(raw), original.Token) || strings.Contains(string(raw), gateway.URL) {
		t.Fatal("catalog must not serialize gateway credentials or address")
	}
	if again := get(false); again.Models[0].Available != 1 || calls.Load() != 1 {
		t.Fatalf("fresh catalog was not reused: %+v, calls %d", again, calls.Load())
	}
	status.Store(http.StatusServiceUnavailable)
	if stale := get(true); stale.Providers[0].Status != StatusStale || calls.Load() != 2 {
		t.Fatalf("failed refresh did not preserve last successful catalog: %+v", stale)
	}
	status.Store(http.StatusUnauthorized)
	if rejected := get(true); rejected.Providers[0].Status != StatusUnavailable || rejected.Models[0].Available != 0 {
		t.Fatalf("rejected credentials must be excluded: %+v", rejected)
	}
	original.Token = "test-credential-two"
	cfg.Profiles = map[string]config.Profile{"east": original}
	status.Store(http.StatusOK)
	if refreshed := get(false); refreshed.Models[0].Available != 1 || calls.Load() != 4 {
		t.Fatalf("credential change did not invalidate the cache: %+v", refreshed)
	}
	original.Disabled = true
	cfg.Profiles["east"] = original
	paused := get(true)
	if _, err := paused.Offers("claude:alpha"); !errors.Is(err, ErrModelUnavailable) || calls.Load() != 4 {
		t.Fatalf("paused provider queried or eligible: error %v, calls %d", err, calls.Load())
	}
}

func TestFloatingAliasesAreProviderSpecific(t *testing.T) {
	first := Provider{Backend: "claude", ID: "gateway:a", Name: "A"}
	second := Provider{Backend: "claude", ID: "gateway:b", Name: "B"}
	alias := worker.ModelChoice{ID: "claude-sonnet-latest", Name: "Sonnet"}
	firstID, _ := modelIdentity(first, alias)
	secondID, _ := modelIdentity(second, alias)
	if firstID == secondID {
		t.Fatal("floating alias was merged across gateways")
	}
	exact := worker.ModelChoice{ID: "claude-sonnet-5-5", Name: "Sonnet 5.5"}
	firstID, _ = modelIdentity(first, exact)
	secondID, _ = modelIdentity(second, exact)
	if firstID != secondID {
		t.Fatal("exact model ID was not shared")
	}
}

func TestUnqualifiedModelIsAmbiguousAcrossBackends(t *testing.T) {
	catalog := Catalog{Models: []Model{
		{ID: "agy:shared", RawModelID: "shared"},
		{ID: "claude:shared", RawModelID: "shared"},
	}}
	if _, err := catalog.Model("shared"); !errors.Is(err, ErrAmbiguousModel) {
		t.Fatalf("unexpected error: %v", err)
	}
	if model, err := catalog.Model("claude:shared"); err != nil || model.ID != "claude:shared" {
		t.Fatalf("qualified model did not resolve: %+v %v", model, err)
	}
}

// claudeGateway is a local /v1/models server. Tests change what it lists, or
// make it fail, between discoveries.
type claudeGateway struct {
	*httptest.Server
	calls  atomic.Int32
	status atomic.Int32
	list   atomic.Value
}

func newClaudeGateway(t *testing.T, ids ...string) *claudeGateway {
	t.Helper()
	g := &claudeGateway{}
	g.status.Store(http.StatusOK)
	g.set(ids...)
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.calls.Add(1)
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		if code := g.status.Load(); code != http.StatusOK {
			w.WriteHeader(int(code))
			return
		}
		type item struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		}
		data := []item{}
		for _, id := range g.list.Load().([]string) {
			data = append(data, item{ID: id, DisplayName: "name of " + id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *claudeGateway) set(ids ...string) { g.list.Store(ids) }

func gatewayConfig(t *testing.T, profiles map[string]*claudeGateway) (string, string, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfg := &config.Config{Profiles: map[string]config.Profile{}}
	for name, g := range profiles {
		cfg.Profiles[name] = config.Profile{BaseURL: g.URL, Token: "test-credential-" + name}
	}
	path := filepath.Join(dir, "config.json")
	for name, g := range profiles {
		p := Provider{ID: "gateway:" + name, Backend: "claude", Kind: KindGateway}
		choices := []worker.ModelChoice{}
		for _, id := range g.list.Load().([]string) {
			choices = append(choices, worker.ModelChoice{ID: id})
		}
		ids := []string{}
		for _, choice := range accountModelChoices(p, choices) {
			ids = append(ids, choice.ID)
		}
		if err := writeAccountSettings(accountSettingsPath(path, p.ID), AccountSettings{AllowedModelIDs: ids}, false); err != nil {
			t.Fatal(err)
		}
	}
	return path, dir, cfg
}

func discoverCatalog(t *testing.T, path, dir string, cfg *config.Config, refresh bool) Catalog {
	t.Helper()
	catalog, err := Discover(context.Background(), path, cfg, dir, refresh)
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func modelIDs(catalog Catalog) []string {
	ids := make([]string, 0, len(catalog.Models))
	for _, model := range catalog.Models {
		ids = append(ids, model.ID)
	}
	return ids
}

// offerRawIDs maps each offering profile name to the raw ID it is asked for.
func offerRawIDs(t *testing.T, catalog Catalog, id string) map[string]string {
	t.Helper()
	offers, err := catalog.Offers(id)
	if err != nil {
		t.Fatalf("offers for %q: %v", id, err)
	}
	raw := make(map[string]string, len(offers))
	for _, offer := range offers {
		if offer.ModelID != catalogModelID(t, catalog, id) {
			t.Fatalf("offer carries model %q, want the catalog key", offer.ModelID)
		}
		raw[offer.Provider.ProfileName] = offer.RawModelID
	}
	return raw
}

func catalogModelID(t *testing.T, catalog Catalog, id string) string {
	t.Helper()
	model, err := catalog.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	return model.ID
}

func TestClaude55GatewaysShareOneModelAndKeepPublishedIDs(t *testing.T) {
	cc := newClaudeGateway(t, "claude-opus-5.5", "claude-sonnet-5.5", "claude-haiku-5.5")
	llm := newClaudeGateway(t, "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5")
	path, dir, cfg := gatewayConfig(t, map[string]*claudeGateway{"cc": cc, "llm": llm})
	catalog := discoverCatalog(t, path, dir, cfg, false)

	want := []string{"claude:claude-haiku-5-5", "claude:claude-opus-5-5", "claude:claude-sonnet-5-5"}
	if got := modelIDs(catalog); !slices.Equal(got, want) {
		t.Fatalf("catalog keys = %v, want %v", got, want)
	}
	for _, model := range catalog.Models {
		if model.Providers != 2 || model.Available != 2 || model.Backend != "claude" ||
			model.RawModelID != strings.TrimPrefix(model.ID, "claude:") {
			t.Fatalf("model did not aggregate both accounts under the canonical ID: %+v", model)
		}
	}
	for family, dotted := range map[string]string{"opus": "claude-opus-5.5", "sonnet": "claude-sonnet-5.5", "haiku": "claude-haiku-5.5"} {
		canonical := "claude-" + family + "-5-5"
		got := offerRawIDs(t, catalog, "claude:"+canonical)
		if len(got) != 2 || got["cc"] != dotted || got["llm"] != canonical {
			t.Fatalf("%s offers send %v, want cc=%q llm=%q", family, got, dotted, canonical)
		}
	}
	// A saved dotted default keeps resolving to the same two offers.
	for _, saved := range []string{"claude-opus-5.5", "claude:claude-opus-5.5"} {
		if got := offerRawIDs(t, catalog, saved); got["cc"] != "claude-opus-5.5" || got["llm"] != "claude-opus-5-5" {
			t.Fatalf("saved ID %q resolved to offers %v", saved, got)
		}
	}
}

func TestClaude55SameGatewayListingBothSpellingsPrefersHyphen(t *testing.T) {
	for name, ids := range map[string][]string{
		"dotted first": {"claude-opus-5.5", "claude-opus-5-5"},
		"hyphen first": {"claude-opus-5-5", "claude-opus-5.5"},
	} {
		t.Run(name, func(t *testing.T) {
			both := newClaudeGateway(t, ids...)
			other := newClaudeGateway(t, "claude-opus-5.5")
			path, dir, cfg := gatewayConfig(t, map[string]*claudeGateway{"both": both, "other": other})
			catalog := discoverCatalog(t, path, dir, cfg, false)
			if got := modelIDs(catalog); !slices.Equal(got, []string{"claude:claude-opus-5-5"}) {
				t.Fatalf("catalog keys = %v", got)
			}
			model := catalog.Models[0]
			if model.Providers != 2 || model.Available != 2 {
				t.Fatalf("a provider listing both spellings was counted twice: %+v", model)
			}
			if model.Name != "name of claude-opus-5-5" {
				t.Fatalf("display name came from %q, want the canonical entry", model.Name)
			}
			if got := offerRawIDs(t, catalog, "claude:claude-opus-5-5"); len(got) != 2 ||
				got["both"] != "claude-opus-5-5" || got["other"] != "claude-opus-5.5" {
				t.Fatalf("offers send %v", got)
			}
		})
	}
}

func TestClaude55PausedGatewayLeavesPoolEvenWhenCached(t *testing.T) {
	cc := newClaudeGateway(t, "claude-opus-5.5")
	llm := newClaudeGateway(t, "claude-opus-5-5")
	path, dir, cfg := gatewayConfig(t, map[string]*claudeGateway{"cc": cc, "llm": llm})
	const id = "claude:claude-opus-5-5"
	if catalog := discoverCatalog(t, path, dir, cfg, false); catalog.Models[0].Available != 2 {
		t.Fatalf("both accounts should be available: %+v", catalog.Models)
	}

	paused := cfg.Profiles["cc"]
	paused.Disabled = true
	cfg.Profiles["cc"] = paused
	before := cc.calls.Load()
	catalog := discoverCatalog(t, path, dir, cfg, true)
	if model := catalog.Models[0]; model.ID != id || model.Providers != 1 || model.Available != 1 {
		t.Fatalf("paused account should be excluded from the pool: %+v", model)
	}
	if got := offerRawIDs(t, catalog, id); len(got) != 1 || got["llm"] != "claude-opus-5-5" {
		t.Fatalf("paused account still offered: %v", got)
	}
	if cc.calls.Load() != before {
		t.Fatal("a paused gateway was queried")
	}

	paused.Disabled = false
	cfg.Profiles["cc"] = paused
	catalog = discoverCatalog(t, path, dir, cfg, false)
	if model := catalog.Models[0]; model.Providers != 2 || model.Available != 2 {
		t.Fatalf("re-enabled account is not available again: %+v", model)
	}
	if got := offerRawIDs(t, catalog, id); got["cc"] != "claude-opus-5.5" || got["llm"] != "claude-opus-5-5" {
		t.Fatalf("offers after re-enable send %v", got)
	}
	if cc.calls.Load() != before {
		t.Fatal("re-enabling should reuse the fresh cached catalog")
	}

	// Without a cached catalog a paused gateway contributes nothing.
	path, dir, cfg = gatewayConfig(t, map[string]*claudeGateway{"cc": cc, "llm": llm})
	fresh := cfg.Profiles["cc"]
	fresh.Disabled = true
	cfg.Profiles["cc"] = fresh
	calls := cc.calls.Load()
	catalog = discoverCatalog(t, path, dir, cfg, false)
	if model := catalog.Models[0]; model.Providers != 1 || model.Available != 1 || cc.calls.Load() != calls {
		t.Fatalf("an uncached paused account must not be counted: %+v", model)
	}
}

func TestClaude55DottedDefaultSurvivesMissingGateway(t *testing.T) {
	cc := newClaudeGateway(t, "claude-opus-5.5")
	llm := newClaudeGateway(t, "claude-opus-5-5")
	cc.status.Store(http.StatusServiceUnavailable)
	path, dir, cfg := gatewayConfig(t, map[string]*claudeGateway{"cc": cc, "llm": llm})
	catalog := discoverCatalog(t, path, dir, cfg, false)
	if got := modelIDs(catalog); !slices.Equal(got, []string{"claude:claude-opus-5-5"}) {
		t.Fatalf("catalog keys = %v", got)
	}
	for _, saved := range []string{"claude-opus-5.5", "claude:claude-opus-5.5", "claude-opus-5-5", "claude:claude-opus-5-5"} {
		got := offerRawIDs(t, catalog, saved)
		if len(got) != 1 || got["llm"] != "claude-opus-5-5" {
			t.Fatalf("saved ID %q resolved to offers %v", saved, got)
		}
	}
}

func TestClaude55FallbackHonorsExactAndAmbiguousIDs(t *testing.T) {
	gateway := Model{ID: "claude:claude-opus-5-5", RawModelID: "claude-opus-5-5"}
	t.Run("separate model with the dotted ID", func(t *testing.T) {
		catalog := Catalog{Models: []Model{gateway,
			{ID: "agy:claude-opus-5.5", RawModelID: "claude-opus-5.5"},
			{ID: "claude:claude-opus-5.5", RawModelID: "claude-opus-5.5"}}}
		if model, err := catalog.Model("claude:claude-opus-5.5"); err != nil || model.ID != "claude:claude-opus-5.5" {
			t.Fatalf("exact qualified ID was replaced: %+v %v", model, err)
		}
		if model, err := catalog.Model("agy:claude-opus-5.5"); err != nil || model.ID != "agy:claude-opus-5.5" {
			t.Fatalf("exact qualified ID was replaced: %+v %v", model, err)
		}
		if _, err := catalog.Model("claude-opus-5.5"); !errors.Is(err, ErrAmbiguousModel) {
			t.Fatalf("ambiguous unqualified ID fell back to the canonical model: %v", err)
		}
	})
	t.Run("single exact unqualified match", func(t *testing.T) {
		catalog := Catalog{Models: []Model{gateway, {ID: "agy:claude-opus-5.5", RawModelID: "claude-opus-5.5"}}}
		if model, err := catalog.Model("claude-opus-5.5"); err != nil || model.ID != "agy:claude-opus-5.5" {
			t.Fatalf("exact unqualified match was replaced: %+v %v", model, err)
		}
	})
	t.Run("other backends and families do not fall back", func(t *testing.T) {
		catalog := Catalog{Models: []Model{gateway, {ID: "claude:claude-opus-5-4", RawModelID: "claude-opus-5-4"}}}
		for _, id := range []string{"agy:claude-opus-5.5", "codex:claude-opus-5.5", "claude-opus-5.4", "claude:claude-opus-5.4",
			"claude-opus-5.5-fast", "Claude-Opus-5.5", "claude-sonnet-5.5"} {
			if _, err := catalog.Model(id); !errors.Is(err, ErrUnknownModel) {
				t.Fatalf("%q resolved or failed unexpectedly: %v", id, err)
			}
		}
	})
}

func TestUnrelatedVersionsAndFamiliesStaySeparate(t *testing.T) {
	ids := []string{
		"claude-opus-5.4", "claude-opus-5-4", "claude-opus-4.5", "claude-opus-4-5",
		"claude-sonnet-4.5", "claude-sonnet-4-5", "claude-opus-5.5-fast", "claude-opus-5-5-fast",
		"claude-fable-5.5", "claude-fable-5-5", "Claude-Opus-5.5", "claude-opus-5-5", "gpt-5.5", "gpt-5-5",
	}
	one := newClaudeGateway(t, ids...)
	two := newClaudeGateway(t, ids...)
	path, dir, cfg := gatewayConfig(t, map[string]*claudeGateway{"one": one, "two": two})
	catalog := discoverCatalog(t, path, dir, cfg, false)
	if len(catalog.Models) != len(ids) {
		t.Fatalf("models were merged: %v", modelIDs(catalog))
	}
	for _, id := range ids {
		model, err := catalog.Model("claude:" + id)
		if err != nil || model.RawModelID != id || model.Providers != 2 {
			t.Fatalf("%q was rewritten or merged: %+v %v", id, model, err)
		}
		if got := offerRawIDs(t, catalog, "claude:"+id); got["one"] != id || got["two"] != id {
			t.Fatalf("%q offers send %v", id, got)
		}
	}
}

func TestClaude55AliasAppliesOnlyToClaudeGateways(t *testing.T) {
	choice := worker.ModelChoice{ID: "claude-opus-5.5", Name: "Opus 5.5"}
	for _, p := range []Provider{
		{ID: "claude:account:a", Backend: "claude", Kind: KindAccount},
		{ID: "claude:local", Backend: "claude", Kind: KindLocal},
		{ID: "agy:account:a", Backend: "agy", Kind: KindAccount},
		{ID: "codex:account:a", Backend: "codex", Kind: KindAccount},
	} {
		if id, _ := modelIdentity(p, choice); id != p.Backend+":claude-opus-5.5" {
			t.Fatalf("%s: dotted ID was rewritten to %q", p.ID, id)
		}
		if got := dedupeClaudeGatewayChoices(p, []worker.ModelChoice{choice, {ID: "claude-opus-5-5"}}); len(got) != 2 {
			t.Fatalf("%s: choices were merged: %v", p.ID, got)
		}
	}
	gateway := Provider{ID: "gateway:a", Backend: "claude", Kind: KindGateway}
	if id, _ := modelIdentity(gateway, choice); id != "claude:claude-opus-5-5" {
		t.Fatalf("gateway ID = %q", id)
	}
}
