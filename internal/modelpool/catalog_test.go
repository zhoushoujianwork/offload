package modelpool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
