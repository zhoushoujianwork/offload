package config

import (
	"encoding/json"
	"errors"
	"reflect"
	"time"
)

type ModelChange struct {
	ObservedModel string    `json:"observed_model,omitempty"`
	From          string    `json:"from"`
	To            string    `json:"to"`
	At            time.Time `json:"at"`
	Rollback      bool      `json:"rollback,omitempty"`
}

type ModelPolicy struct {
	Mode    string        `json:"mode"`
	Checked *time.Time    `json:"checked,omitempty"`
	Status  string        `json:"status,omitempty"`
	Blocked string        `json:"blocked,omitempty"`
	History []ModelChange `json:"history,omitempty"`
}

func (p Profile) Policy() ModelPolicy {
	if p.ModelPolicy != nil && p.ModelPolicy.Mode != "" {
		return *p.ModelPolicy
	}
	if p.AccountID() != "" && (p.BackendName() != "claude" || p.UsesNativeAuth()) {
		return ModelPolicy{Mode: "family"}
	}
	return ModelPolicy{Mode: "fixed"}
}

func (p ModelPolicy) Previous(model string) string {
	if n := len(p.History); n > 0 {
		c := p.History[n-1]
		if c.To == model && !c.Rollback {
			return c.From
		}
	}
	return ""
}

// Update only the two owned fields, and discard results of a stale probe.
func StoreModel(path, name string, original Profile, model string, policy ModelPolicy) error {
	fields, err := modeSettings(path)
	if err != nil {
		return err
	}
	var profiles map[string]json.RawMessage
	if err = json.Unmarshal(fields["profiles"], &profiles); err != nil {
		return err
	}
	var current Profile
	var entry map[string]json.RawMessage
	if json.Unmarshal(profiles[name], &current) != nil || !reflect.DeepEqual(current, original) || json.Unmarshal(profiles[name], &entry) != nil {
		return errors.New("profile changed during model check")
	}
	entry["model_policy"], err = json.Marshal(policy)
	if err != nil {
		return err
	}
	if model != current.Model {
		if current.GatewayAccount {
			return errAccountStoresNoModel(name)
		}
		entry["model"], _ = json.Marshal(model)
	}
	profiles[name], err = json.Marshal(entry)
	if err != nil {
		return err
	}
	fields["profiles"], err = json.Marshal(profiles)
	if err != nil {
		return err
	}
	return writeSettings(path, fields)
}
