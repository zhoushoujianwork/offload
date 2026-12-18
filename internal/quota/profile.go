package quota

import (
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
)

// ForProfile reads only fresh quota that can be attributed to this account
// and model. An unknown balance is represented independently of exhaustion.
func ForProfile(p config.Profile, model string, now time.Time) Info {
	return ModelsForProfile(p, now)(model)
}

// ModelsForProfile reads the account cache once for a set of model lookups.
func ModelsForProfile(p config.Profile, now time.Time) func(string) Info {
	unknown := Info{Status: "unknown"}
	switch p.BackendName() {
	case "agy":
		snapshot := CachedFor(p.Account)
		return func(model string) Info { return snapshot.For(model, now) }
	case "codex":
		if p.CodexAccount != "" && config.ReadAccount("codex", p.CodexAccount).Status == "ready" {
			q, ok := CodexCachedFor(p.CodexAccount, now)
			if ok {
				return func(string) Info { return q }
			}
		}
	}
	return func(string) Info { return unknown }
}
