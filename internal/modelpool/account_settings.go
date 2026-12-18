package modelpool

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

const MaxAccountSettingsBytes = 1 << 20

var errAccountSettings = errors.New("could not read or save account model settings")

type AccountModels struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	Status           string         `json:"status"`
	Models           []AccountModel `json:"models"`
	MaxAllowedModels int            `json:"max_allowed_models"`
	AccountSettings
}

type AccountModel struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	RawModelID string `json:"raw_model_id"`
	// ReleasedAt (Unix seconds) and IsDefault are optional catalog metadata,
	// omitted when the account's catalog does not state them.
	ReleasedAt int64 `json:"released_at,omitempty"`
	IsDefault  bool  `json:"is_default,omitempty"`
}

type AccountSettings struct {
	DisplayName     string   `json:"display_name,omitempty"`
	AllowedModelIDs []string `json:"allowed_model_ids"`
}

func accountSettingsPath(path, providerID string) string {
	key := sha256.Sum256([]byte(providerID))
	return filepath.Join(filepath.Dir(path), "account-models", fmt.Sprintf("%x.json", key))
}

func readAccountSettings(file string) (AccountSettings, error) {
	var settings AccountSettings
	st, err := os.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		return settings, err
	}
	dir, dirErr := os.Lstat(filepath.Dir(file))
	if err != nil || dirErr != nil || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 ||
		!st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > MaxAccountSettingsBytes {
		return settings, errAccountSettings
	}
	b, err := os.ReadFile(file)
	if err != nil || len(b) > MaxAccountSettingsBytes || json.Unmarshal(b, &settings) != nil ||
		settings.AllowedModelIDs == nil || len(settings.AllowedModelIDs) > maxChoices {
		return AccountSettings{}, errAccountSettings
	}
	return settings, nil
}

func (s AccountSettings) displayName(p Provider) string {
	if len(s.DisplayName) > 160 || strings.ContainsFunc(s.DisplayName, unicode.IsControl) ||
		includesCredential(s.DisplayName, p.Profile) ||
		p.Profile.BaseURL != "" && strings.Contains(s.DisplayName, p.Profile.BaseURL) {
		return ""
	}
	return s.DisplayName
}

// SourceDisplayName returns the saved name without seeding settings or
// fetching the provider catalog.
func SourceDisplayName(path string, p Provider) string {
	settings, err := readAccountSettings(accountSettingsPath(path, p.ID))
	if err != nil {
		return p.Name
	}
	return settings.displayName(p)
}

func writeAccountSettings(file string, settings AccountSettings, initial bool) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return errAccountSettings
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return errAccountSettings
	}
	data, err := json.Marshal(settings)
	if err != nil || len(data) > MaxAccountSettingsBytes {
		return errAccountSettings
	}
	tmp, err := os.CreateTemp(dir, ".new-")
	if err != nil {
		return errAccountSettings
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil || closeErr != nil {
		return errAccountSettings
	}
	if initial {
		// A discovery may be racing with an edit in a different process. Only
		// seed an absent preference and read the winner when the file exists.
		if err := os.Link(tmp.Name(), file); err != nil && !errors.Is(err, os.ErrExist) {
			return errAccountSettings
		}
		return nil
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return errAccountSettings
	}
	return nil
}

func loadOrSeedAccountSettings(path string, p Provider) (AccountSettings, error) {
	file := accountSettingsPath(path, p.ID)
	settings, err := readAccountSettings(file)
	if !errors.Is(err, os.ErrNotExist) {
		return settings, err
	}
	baseline := readStoredCatalog(cacheFile(path, p))
	ids := []string{}
	if !baseline.Unsafe {
		for _, model := range accountModelChoices(p, normalizeChoices(p.Profile, baseline.Models)) {
			ids = append(ids, model.ID)
		}
	}
	if err := writeAccountSettings(file, AccountSettings{AllowedModelIDs: ids}, true); err != nil {
		return AccountSettings{}, err
	}
	return readAccountSettings(file)
}

func IsModelAllowed(path, providerID, modelID string) bool {
	prefs, err := readAccountSettings(accountSettingsPath(path, providerID))
	return err == nil && slices.Contains(prefs.AllowedModelIDs, modelID)
}

func accountModelChoices(p Provider, choices []worker.ModelChoice) []AccountModel {
	result := make([]AccountModel, 0, len(choices))
	for _, choice := range dedupeClaudeGatewayChoices(p, choices) {
		id, name := modelIdentity(p, choice)
		result = append(result, AccountModel{ID: id, Name: name, RawModelID: choice.ID,
			ReleasedAt: max(choice.ReleasedAt, 0), IsDefault: choice.IsDefault})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func inspectAccountModels(ctx context.Context, path string, p Provider, dir string, refresh bool) (AccountModels, error) {
	settings, err := loadOrSeedAccountSettings(path, p)
	if err != nil {
		return AccountModels{}, errAccountSettings
	}
	settings.DisplayName = settings.displayName(p)
	p.DisplayName = settings.DisplayName
	if err := config.CheckEnabledAt(path); err != nil {
		if !errors.Is(err, config.ErrDisabled) {
			return AccountModels{}, err
		}
		p.Status = StatusDisabled
	}
	discovery, stop := context.WithTimeout(ctx, catalogTimeout)
	defer stop()
	models := accountModelChoices(p, discoverProvider(discovery, path, dir, &p, refresh))
	if err := ctx.Err(); err != nil {
		return AccountModels{}, err
	}
	return AccountModels{
		ID: p.ID, Name: p.Name, Status: p.Status, Models: models,
		MaxAllowedModels: maxChoices, AccountSettings: settings,
	}, nil
}

func accountProvider(cfg *config.Config, id string) (Provider, error) {
	for _, p := range Providers(cfg) {
		if p.ID == id {
			return p, nil
		}
	}
	return Provider{}, errors.New("unknown model account")
}

func ReadAccountModels(ctx context.Context, path string, cfg *config.Config, dir, id string, refresh bool) (AccountModels, error) {
	p, err := accountProvider(cfg, id)
	if err != nil {
		return AccountModels{}, err
	}
	return inspectAccountModels(ctx, path, p, dir, refresh)
}

func SaveAccountModels(ctx context.Context, path string, cfg *config.Config, dir, id string, settings AccountSettings) (AccountModels, error) {
	p, err := accountProvider(cfg, id)
	if err != nil {
		return AccountModels{}, err
	}
	settings.DisplayName = strings.TrimSpace(settings.DisplayName)
	if settings.DisplayName != settings.displayName(p) {
		return AccountModels{}, errors.New("invalid account display name")
	}
	if settings.AllowedModelIDs == nil || len(settings.AllowedModelIDs) > maxChoices {
		return AccountModels{}, errors.New("invalid allowed model list")
	}
	current, err := inspectAccountModels(ctx, path, p, dir, false)
	if err != nil {
		return AccountModels{}, err
	}
	eligible := make(map[string]bool, len(current.Models)+len(current.AllowedModelIDs))
	for _, model := range current.Models {
		eligible[model.ID] = true
	}
	for _, previous := range current.AllowedModelIDs {
		eligible[previous] = true
	}
	for _, model := range settings.AllowedModelIDs {
		if !eligible[model] || config.ValidateModelID(model) != nil {
			return AccountModels{}, errors.New("the account did not publish one of the selected models")
		}
	}
	settings.AllowedModelIDs = slices.Clone(settings.AllowedModelIDs)
	slices.Sort(settings.AllowedModelIDs)
	settings.AllowedModelIDs = slices.Compact(settings.AllowedModelIDs)
	if err := writeAccountSettings(accountSettingsPath(path, p.ID), settings, false); err != nil {
		return AccountModels{}, err
	}
	current.AccountSettings = settings
	return current, nil
}
