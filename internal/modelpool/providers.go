package modelpool

import (
	"os"
	"slices"
	"sort"

	"github.com/zhoushoujianwork/offload/internal/config"
)

// Providers builds a stable account roster without contacting any provider.
func Providers(cfg *config.Config) []Provider {
	if cfg == nil {
		cfg = &config.Config{}
	}
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	var providers []Provider
	accountIndex := make(map[string]int)
	for _, name := range names {
		p := cfg.Profiles[name]
		if !p.ValidBackend() || p.ValidateAuthMode() != nil {
			continue
		}
		if p.IsClaudeGateway() {
			if p.BaseURL == "" || p.Token == "" && p.TokenCmd == "" {
				continue
			}
			index := slices.IndexFunc(providers, func(candidate Provider) bool {
				return candidate.Kind == KindGateway && candidate.Profile.SameGatewayAccount(p)
			})
			if index < 0 {
				providers = append(providers, makeProvider("gateway:"+name, name, name, KindGateway, p))
			} else if p.Available() && !providers[index].Profile.Available() {
				providers[index] = makeProvider(providers[index].ID, name, name, KindGateway, p)
			}
			continue
		}
		backend, account := p.BackendName(), p.AccountID()
		key, label, kind := backend+":local", "local session", KindLocal
		if account != "" {
			key, label, kind = backend+":account:"+account, account, KindAccount
		}
		index, exists := accountIndex[key]
		switch {
		case !exists:
			accountIndex[key] = len(providers)
			providers = append(providers, makeProvider(key, label, name, kind, p))
		case p.Available() && !providers[index].Profile.Available():
			providers[index] = makeProvider(key, label, name, kind, p)
		}
	}
	for _, backend := range []string{"agy", "claude", "codex"} {
		root, err := config.AccountRoot(backend)
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			account := entry.Name()
			key := backend + ":account:" + account
			if _, exists := accountIndex[key]; exists || !entry.IsDir() {
				continue
			}
			if _, err := config.AccountHome(backend, account, false); err != nil {
				continue
			}
			p := config.Profile{Backend: backend, Account: account}
			switch backend {
			case "codex":
				p.Account, p.CodexAccount = "", account
			case "claude":
				p.AuthMode = config.AuthModeNative
			}
			providers = append(providers, makeProvider(key, account, "", KindAccount, p))
		}
	}
	sort.Slice(providers, func(i, j int) bool { return providers[i].ID < providers[j].ID })
	return providers
}

func makeProvider(id, label, profileName, kind string, p config.Profile) Provider {
	source := Provider{ID: id, Name: label, ProfileName: profileName, Kind: kind, Backend: p.BackendName(), Profile: p, Status: StatusPending}
	switch {
	case p.Disabled || p.AccountDisabled():
		source.Disabled = true
		source.Status = StatusDisabled
	case !p.Available():
		source.Status = StatusUnavailable
		source.Reason = "account or gateway is unavailable"
	}
	return source
}
