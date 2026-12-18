package execution

import (
	"context"
	"errors"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/modelpool"
)

const (
	ModelSourceLocal   = modelpool.KindLocal
	ModelSourceAccount = modelpool.KindAccount
	ModelSourceGateway = modelpool.KindGateway
)

// ModelSource identifies one account or third-party gateway, including a
// disabled or unavailable one. It contains no credentials or endpoints.
type ModelSource struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Backend string `json:"backend"`
	Kind    string `json:"kind"`
	Status  string `json:"status"`
}

// ModelSourceModels contains the source's published models and its allowlist.
type ModelSourceModels = modelpool.AccountModels

func loadModelSourceConfig(path string) (*config.Config, bool, error) {
	cfg, err := loadModelConfig(path)
	disabled := errors.Is(err, config.ErrDisabled)
	if disabled {
		cfg, err = config.Load(path)
		if err != nil {
			return nil, false, errConfigUnreadable
		}
	}
	return cfg, disabled, err
}

// ListModelSources returns the deduplicated roster without probing any source.
func ListModelSources(path string) ([]ModelSource, error) {
	cfg, disabled, err := loadModelSourceConfig(path)
	if err != nil {
		return nil, err
	}
	providers := modelpool.Providers(cfg)
	sources := make([]ModelSource, 0, len(providers))
	for _, p := range providers {
		status := p.Status
		if disabled {
			status = modelpool.StatusDisabled
		}
		sources = append(sources, ModelSource{
			ID: p.ID, Name: modelpool.SourceDisplayName(path, p), Backend: p.Backend,
			Kind: p.Kind, Status: status,
		})
	}
	return sources, nil
}

// InspectModelSource reads one source's settings and catalog. Discovery is
// limited to that source, and does not submit a task.
func InspectModelSource(ctx context.Context, path, directory, id string, refresh bool) (ModelSourceModels, error) {
	cfg, _, err := loadModelSourceConfig(path)
	if err != nil {
		return ModelSourceModels{}, err
	}
	return modelpool.ReadAccountModels(ctx, path, cfg, directory, id, refresh)
}

// ModelSourceSettings specifies the display name and allowed catalog models for
// a single source. An empty list excludes the source from all model pools.
type ModelSourceSettings = modelpool.AccountSettings

// SaveModelSourceSettings validates the selection against the source catalog
// and persists it through the same settings path as the Offload app.
func SaveModelSourceSettings(ctx context.Context, path, directory, id string, settings ModelSourceSettings) (ModelSourceModels, error) {
	cfg, _, err := loadModelSourceConfig(path)
	if err != nil {
		return ModelSourceModels{}, err
	}
	return modelpool.SaveAccountModels(ctx, path, cfg, directory, id, settings)
}
