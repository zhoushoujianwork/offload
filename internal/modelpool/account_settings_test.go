package modelpool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

func TestAccountSelectionMigratesOnlyPriorCatalogAndKeepsEditsOnRefresh(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	g := newClaudeGateway(t, "claude-opus-5-5", "new")
	path := filepath.Join(dir, "config.json")
	cfg := &config.Config{Profiles: map[string]config.Profile{
		"work": {BaseURL: g.URL, Token: "sensitive-test-credential"},
	}}
	p, err := accountProvider(cfg, "gateway:work")
	if err != nil {
		t.Fatal(err)
	}
	// A valid but expired catalog is enough to preserve prior selections. A
	// fresh lookup is still required before any offer is available.
	writeCatalogCache(cacheFile(path, p), cachedCatalog{
		Checked: time.Now().Add(-2 * catalogMaxAge),
		Models:  []worker.ModelChoice{{ID: "claude-opus-5.5", Name: "Old catalog spelling"}},
	})
	const opus = "claude:claude-opus-5-5"
	const newModel = "claude:new"
	if got := modelIDs(discoverCatalog(t, path, dir, cfg, true)); !slices.Equal(got, []string{opus}) {
		t.Fatalf("only the legacy selection should enter a pool, got %v", got)
	}
	data, err := ReadAccountModels(ctx, path, cfg, dir, p.ID, false)
	if err != nil || len(data.Models) != 2 || !slices.Equal(data.AllowedModelIDs, []string{opus}) {
		t.Fatalf("account editor did not see both listed models and the previous selection: %+v, %v", data, err)
	}
	for _, bad := range []AccountSettings{
		{DisplayName: cfg.Profiles["work"].Token, AllowedModelIDs: []string{opus}},
		{AllowedModelIDs: []string{"claude:never-published"}},
		{AllowedModelIDs: nil},
	} {
		if _, err := SaveAccountModels(ctx, path, cfg, dir, p.ID, bad); err == nil {
			t.Fatal("accepted invalid account settings")
		}
	}
	saved, err := SaveAccountModels(ctx, path, cfg, dir, p.ID, AccountSettings{
		DisplayName: "Team gateway", AllowedModelIDs: []string{newModel},
	})
	if err != nil || saved.ID != p.ID || saved.DisplayName != "Team gateway" || IsModelAllowed(path, p.ID, opus) {
		t.Fatalf("rename or pool membership update failed: %+v, %v", saved, err)
	}

	g.set("new", "another")
	catalog := discoverCatalog(t, path, dir, cfg, true)
	if got := modelIDs(catalog); !slices.Equal(got, []string{newModel}) {
		t.Fatalf("refresh enrolled an unchecked model: %v", got)
	}
	if catalog.Providers[0].DisplayName != "Team gateway" || catalog.Providers[0].ID != p.ID {
		t.Fatalf("renamed account changed its identity: %+v", catalog.Providers[0])
	}
	g.set("another")
	data, err = ReadAccountModels(ctx, path, cfg, dir, p.ID, true)
	if err != nil || len(data.Models) != 1 || !slices.Equal(data.AllowedModelIDs, []string{newModel}) {
		t.Fatalf("temporary catalog removal lost the stored selection: %+v, %v", data, err)
	}
	payload, err := json.Marshal(data)
	if err != nil || strings.Contains(string(payload), cfg.Profiles["work"].Token) || strings.Contains(string(payload), g.URL) {
		t.Fatal("account settings response exposed private connection details")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("account settings unexpectedly created or modified the main configuration")
	}
}

func TestAccountSelectionNewCatalogStartsUnchecked(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	g := newClaudeGateway(t, "alpha")
	path := filepath.Join(dir, "config.json")
	cfg := &config.Config{Profiles: map[string]config.Profile{
		"new": {BaseURL: g.URL, Token: "test-credential"},
	}}
	for range 2 {
		catalog := discoverCatalog(t, path, dir, cfg, true)
		if len(catalog.Models) != 0 || len(catalog.Providers) != 1 || catalog.Providers[0].Status != StatusOK {
			t.Fatal("a new account automatically joined a model pool")
		}
	}
}
