package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/zhoushoujianwork/offload/internal/history"
)

const (
	// MaxModelIDBytes bounds a stored model id. Ids are opaque, so only the size and the character set
	// are checked.
	MaxModelIDBytes = 200
	// maxCallerModels bounds caller_models so a hand-edited file cannot grow the map without limit.
	maxCallerModels = 256
)

// ValidateModelID checks a model id for safe storage and use as a single argument. The id is opaque:
// "backend:raw" style ids are valid and never parsed. It must be 1 to MaxModelIDBytes printable
// ASCII characters without whitespace, and must not start with "-" so it cannot be read as an option.
func ValidateModelID(model string) error {
	if model == "" {
		return errors.New("model id must not be empty")
	}
	if len(model) > MaxModelIDBytes {
		return fmt.Errorf("model id must be at most %d bytes", MaxModelIDBytes)
	}
	for i := 0; i < len(model); i++ {
		if c := model[i]; c <= ' ' || c > '~' {
			return errors.New("model id must be printable ASCII without spaces or control characters")
		}
	}
	if model[0] == '-' {
		return errors.New(`model id must not start with "-"`)
	}
	return nil
}

// ValidateModelDefaults checks the shape of default_model and caller_models. An empty default_model
// means unset. Caller keys must be canonical, like caller_defaults keys.
func (c *Config) ValidateModelDefaults() error {
	if c.DefaultModel != "" {
		if err := ValidateModelID(c.DefaultModel); err != nil {
			return fmt.Errorf("default_model: %w", err)
		}
	}
	if len(c.CallerModels) > maxCallerModels {
		return fmt.Errorf("caller_models: at most %d callers", maxCallerModels)
	}
	for _, caller := range sortedKeys(c.CallerModels) {
		if n, err := NormalizeCallerDefaultKey(caller); err != nil || n != caller {
			return fmt.Errorf("caller_models: invalid caller %q (want canonical lowercase [a-z0-9][a-z0-9._-]{0,63})", shortKey(caller))
		}
		if err := ValidateModelID(c.CallerModels[caller]); err != nil {
			return fmt.Errorf("caller_models[%q]: %w", caller, err)
		}
	}
	return nil
}

func shortKey(s string) string {
	if r := []rune(s); len(r) > 64 {
		return string(r[:64]) + "…"
	}
	return s
}

// ModelFor returns the model id a new run uses for caller: the caller's own mapping first, then the
// global default_model, and "" when neither is set. An empty caller or the synthetic "unspecified"
// never matches a mapping, so untagged runs get the global default. The id is returned as stored.
func (c *Config) ModelFor(caller string) string {
	if c == nil {
		return ""
	}
	if caller != "" && caller != history.CallerUnspecified {
		if m := c.CallerModels[caller]; m != "" {
			return m
		}
	}
	return c.DefaultModel
}

// SetModelDefault saves the model for one caller, or the global default_model when caller is empty.
// An empty model clears the selection, and clearing an unset selection succeeds without touching the
// file. Legacy profile defaults and mappings, other fields and unknown JSON are preserved, so legacy
// readers keep working until a model is selected. The id is opaque and is validated, together with
// the resulting caller_models, before anything is written.
func SetModelDefault(path, caller, model string) error {
	key := ""
	if caller != "" {
		var err error
		if key, err = NormalizeCallerDefaultKey(caller); err != nil {
			if strings.EqualFold(caller, history.CallerUnspecified) {
				return errors.New(`caller "unspecified" cannot have a default model`)
			}
			return err
		}
	}
	if model != "" {
		if model = strings.TrimSpace(model); model == "" {
			return errors.New("model id must not be blank; pass an empty model to clear")
		}
		if err := ValidateModelID(model); err != nil {
			return err
		}
	}
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	if key == "" {
		return setGlobalModel(path, fields, model)
	}
	models := map[string]string{}
	if raw, ok := fields["caller_models"]; ok {
		if err := json.Unmarshal(raw, &models); err != nil {
			return errors.New("caller_models must be a JSON object of model ids")
		}
		if models == nil {
			models = map[string]string{}
		}
	}
	current, exists := models[key]
	switch {
	case model == "" && !exists:
		return nil
	case model != "" && exists && current == model:
		return nil
	case model == "":
		delete(models, key)
	default:
		models[key] = model
	}
	if err := (&Config{CallerModels: models}).ValidateModelDefaults(); err != nil {
		return err
	}
	if len(models) == 0 {
		delete(fields, "caller_models")
	} else if fields["caller_models"], err = json.Marshal(models); err != nil {
		return err
	}
	return writeSettings(path, fields)
}

func setGlobalModel(path string, fields map[string]json.RawMessage, model string) error {
	var current string
	raw, exists := fields["default_model"]
	if exists && string(raw) != "null" && json.Unmarshal(raw, &current) != nil {
		return errors.New("default_model must be a JSON string")
	}
	if model == "" {
		if !exists {
			return nil
		}
		delete(fields, "default_model")
		return writeSettings(path, fields)
	}
	if exists && current == model {
		return nil
	}
	var err error
	if fields["default_model"], err = json.Marshal(model); err != nil {
		return err
	}
	return writeSettings(path, fields)
}
