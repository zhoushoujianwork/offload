package modelpool

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

func accountModelByRaw(t *testing.T, data AccountModels, raw string) AccountModel {
	t.Helper()
	for _, model := range data.Models {
		if model.RawModelID == raw {
			return model
		}
	}
	t.Fatalf("model %q missing from %+v", raw, data.Models)
	return AccountModel{}
}

func TestAccountModelsCarryGatewayReleaseDateAndNoGuessedDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[
			{"id":"dated","display_name":"Dated","created_at":"2025-05-14T00:00:00Z"},
			{"id":"epoch","created_at":"1970-01-01T00:00:00Z"},
			{"id":"number","created_at":1747180800},
			{"id":"default","display_name":"Default"},
			{"id":"missing"}]}`)
	}))
	defer server.Close()
	path := filepath.Join(dir, "config.json")
	cfg := &config.Config{Profiles: map[string]config.Profile{"work": {BaseURL: server.URL, Token: "test-credential"}}}
	data, err := ReadAccountModels(context.Background(), path, cfg, dir, "gateway:work", true)
	if err != nil || len(data.Models) != 5 {
		t.Fatalf("catalog was not readable: %+v, %v", data, err)
	}
	released := time.Date(2025, 5, 14, 0, 0, 0, 0, time.UTC).Unix()
	for raw, want := range map[string]int64{"dated": released, "epoch": 0, "number": 0, "default": 0, "missing": 0} {
		if got := accountModelByRaw(t, data, raw); got.ReleasedAt != want || got.IsDefault {
			t.Errorf("%s: %+v, want released_at %d and no default", raw, got, want)
		}
	}
	payload, err := json.Marshal(data)
	if err != nil || strings.Count(string(payload), `"released_at"`) != 1 || strings.Contains(string(payload), `"is_default"`) {
		t.Fatalf("unknown metadata must be omitted from the account JSON: %s, %v", payload, err)
	}
}

func TestAccountModelsPassCachedMetadataAndAcceptOldCaches(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "config.json")
	// The URL is never contacted: a fresh cache is served as is.
	cfg := &config.Config{Profiles: map[string]config.Profile{"work": {BaseURL: "http://127.0.0.1:1", Token: "test-credential"}}}
	p, err := accountProvider(cfg, "gateway:work")
	if err != nil {
		t.Fatal(err)
	}
	cache := cacheFile(path, p)
	if err := os.MkdirAll(filepath.Dir(cache), 0700); err != nil {
		t.Fatal(err)
	}
	// Written by an older Offload: no metadata keys at all.
	legacy := fmt.Sprintf(`{"checked_at":%q,"models":[{"id":"old","name":"Old"}]}`, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(cache, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadAccountModels(context.Background(), path, cfg, dir, p.ID, false)
	if err != nil || len(data.Models) != 1 || data.Models[0].ReleasedAt != 0 || data.Models[0].IsDefault {
		t.Fatalf("old cache: %+v, %v", data, err)
	}
	writeCatalogCache(cache, cachedCatalog{Checked: time.Now().UTC(), Models: []worker.ModelChoice{
		{ID: "chosen", Name: "Chosen", IsDefault: true, ReleasedAt: 1700000000},
		{ID: "corrupt", Name: "Corrupt", ReleasedAt: -7},
	}})
	data, err = ReadAccountModels(context.Background(), path, cfg, dir, p.ID, false)
	if err != nil || len(data.Models) != 2 {
		t.Fatalf("new cache: %+v, %v", data, err)
	}
	if got := accountModelByRaw(t, data, "chosen"); !got.IsDefault || got.ReleasedAt != 1700000000 {
		t.Fatalf("cached metadata was lost: %+v", got)
	}
	if got := accountModelByRaw(t, data, "corrupt"); got.IsDefault || got.ReleasedAt != 0 {
		t.Fatalf("negative cached release date leaked: %+v", got)
	}
}

func TestAccountModelMetadataDoesNotChangeStoredSettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "config.json")
	cfg := &config.Config{Profiles: map[string]config.Profile{"work": {BaseURL: "http://127.0.0.1:1", Token: "test-credential"}}}
	p, err := accountProvider(cfg, "gateway:work")
	if err != nil {
		t.Fatal(err)
	}
	writeCatalogCache(cacheFile(path, p), cachedCatalog{Checked: time.Now().UTC(), Models: []worker.ModelChoice{
		{ID: "alpha", Name: "Alpha", IsDefault: true, ReleasedAt: 1700000000}, {ID: "beta", Name: "Beta"},
	}})
	// An empty explicit snapshot stays empty however the catalog describes models.
	file := accountSettingsPath(path, p.ID)
	if err := writeAccountSettings(file, AccountSettings{AllowedModelIDs: []string{}}, false); err != nil {
		t.Fatal(err)
	}
	data, err := ReadAccountModels(context.Background(), path, cfg, dir, p.ID, false)
	if err != nil || len(data.AllowedModelIDs) != 0 || data.AllowedModelIDs == nil {
		t.Fatalf("catalog metadata changed an empty selection: %+v, %v", data, err)
	}
	if _, err := SaveAccountModels(context.Background(), path, cfg, dir, p.ID,
		AccountSettings{DisplayName: "Team", AllowedModelIDs: []string{"claude:alpha"}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		t.Fatalf("settings are not JSON: %s", raw)
	}
	keys := []string{}
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"allowed_model_ids", "display_name"}) {
		t.Fatalf("settings schema changed: %s", raw)
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("settings permissions changed: %v %v", st, err)
	}
	if st, err := os.Stat(filepath.Dir(file)); err != nil || st.Mode().Perm() != 0700 {
		t.Fatalf("settings directory permissions changed: %v %v", st, err)
	}
}
