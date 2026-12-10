package execution

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

// ModelChoice carries the model ID to pass to Request.Model and a display name.
type ModelChoice = worker.ModelChoice

// ProfileModels describes model discovery for a saved execution profile.
type ProfileModels struct {
	SchemaVersion   int           `json:"schema_version"`
	Profile         string        `json:"profile"`
	Backend         string        `json:"backend"`
	ConfiguredModel string        `json:"configured_model"`
	BackendDefault  string        `json:"backend_default"`
	Status          string        `json:"status"` // "ok" or "unavailable"
	Source          string        `json:"source"`
	Models          []ModelChoice `json:"models"`
	Reason          string        `json:"reason,omitempty"`
}

// ListProfileModels asks the selected profile's backend for its model catalog.
// A catalog unavailable from the backend is reported in the result. The saved
// model is returned separately because it has not been checked by the catalog.
// This may resolve credentials and start a native CLI but does not run a task.
func ListProfileModels(ctx context.Context, path, name string) (ProfileModels, error) {
	if !filepath.IsAbs(path) {
		return ProfileModels{}, errProfilePath
	}
	if strings.TrimSpace(name) == "" {
		return ProfileModels{}, errors.New("profile name is required")
	}
	if err := config.CheckEnabled(); err != nil {
		return ProfileModels{}, err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return ProfileModels{}, errConfigUnreadable
	}
	name, profile, err := cfg.ResolveForRun(name)
	if err != nil {
		return ProfileModels{}, err
	}
	dir, err := os.Getwd()
	if err != nil {
		return ProfileModels{}, err
	}
	queryCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	choices, current, source, err := worker.DiscoverModels(queryCtx, profile, dir)
	if ctx.Err() != nil {
		return ProfileModels{}, ctx.Err()
	}
	result := ProfileModels{
		SchemaVersion: 1, Profile: name, Backend: profile.BackendName(), ConfiguredModel: profile.Model,
		BackendDefault: current, Status: "ok", Source: source, Models: []ModelChoice{},
	}
	seen := make(map[string]bool, len(choices))
	for _, choice := range choices {
		if strings.TrimSpace(choice.ID) == "" || seen[choice.ID] {
			continue
		}
		seen[choice.ID] = true
		if choice.Name == "" {
			choice.Name = choice.ID
		}
		result.Models = append(result.Models, choice)
	}
	if len(result.Models) == 0 {
		result.Status, result.Reason = "unavailable", "backend published no model choices"
		if err != nil {
			result.Reason = err.Error()
		}
	}
	return result, nil
}
