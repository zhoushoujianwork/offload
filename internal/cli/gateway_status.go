package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/worker"
	"github.com/zhoushoujianwork/offload/pkg/execution"
)

const gatewayStatusSubdir = "gateway-status"

// gatewayEvidence stores only non-secret verification metadata for one third-party Claude gateway
// profile keyed to its canonical name and execution.ProfileFingerprint.
type gatewayEvidence struct {
	Profile            string `json:"profile"`
	ProfileFingerprint string `json:"profile_fingerprint"`
	LastSuccessAt      string `json:"last_success_at"`
}

func isThirdPartyClaudeGateway(p config.Profile) bool {
	return p.BackendName() == "claude" && !p.UsesNativeAuth()
}

func profileFingerprint(name string, p config.Profile) string {
	return execution.ProfileFingerprint(publicExecutionConfig(worker.Opts{ProfileName: name, Profile: p}))
}

func gatewayStatusBaseDir(configPath string) string {
	if configPath != "" {
		return filepath.Dir(configPath)
	}
	return config.Dir()
}

func gatewayStatusPath(configPath, name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(gatewayStatusBaseDir(configPath), gatewayStatusSubdir, hex.EncodeToString(sum[:16])+".json")
}

func readGatewaySuccess(configPath, name string, p config.Profile) string {
	if name == "" || !isThirdPartyClaudeGateway(p) {
		return ""
	}
	wantFP := profileFingerprint(name, p)
	raw, err := os.ReadFile(gatewayStatusPath(configPath, name))
	if err != nil {
		return ""
	}
	var ev gatewayEvidence
	if err := json.Unmarshal(raw, &ev); err != nil {
		return ""
	}
	if ev.Profile != name || ev.ProfileFingerprint != wantFP || ev.LastSuccessAt == "" {
		return ""
	}
	if _, err := time.Parse(time.RFC3339, ev.LastSuccessAt); err != nil {
		return ""
	}
	return ev.LastSuccessAt
}

func writeGatewaySuccess(configPath, name, fingerprint string, at time.Time) error {
	if name == "" || fingerprint == "" {
		return nil
	}
	dir := filepath.Join(gatewayStatusBaseDir(configPath), gatewayStatusSubdir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	payload, err := json.Marshal(gatewayEvidence{
		Profile:            name,
		ProfileFingerprint: fingerprint,
		LastSuccessAt:      at.UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	f, err := os.CreateTemp(dir, ".gateway-status-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(payload); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, gatewayStatusPath(configPath, name))
}

// recordRunSuccess persists verification evidence for an unchanged third-party Claude gateway
// profile after a confirmed successful normal CLI run without a differing model override, and
// clears any prior unavailable state without rewriting already-healthy configs.
func recordRunSuccess(path string, o worker.Opts, at time.Time) {
	if o.ProfileName == "" || !isThirdPartyClaudeGateway(o.Profile) {
		return
	}
	if o.Model != o.Profile.Model {
		return
	}
	runFP := execution.ProfileFingerprint(publicExecutionConfig(o))
	cfgNow, err := config.Load(path)
	if err != nil {
		return
	}
	saved, ok := cfgNow.Profiles[o.ProfileName]
	if !ok || !isThirdPartyClaudeGateway(saved) || o.Model != saved.Model {
		return
	}
	if profileFingerprint(o.ProfileName, saved) != runFP {
		return
	}
	_ = writeGatewaySuccess(path, o.ProfileName, runFP, at)
	if saved.Unavailable != nil {
		_ = config.MarkAvailable(path, o.ProfileName)
	}
}

// recordRetestSuccess persists verification evidence for an unchanged third-party Claude gateway
// profile after a confirmed successful retest and clears any prior unavailable state while
// avoiding redundant config rewrites when already healthy.
func recordRetestSuccess(path, canonical string, probed config.Profile, probedFP string, at time.Time) error {
	cfgNow, err := config.Load(path)
	if err != nil {
		return err
	}
	saved, ok := cfgNow.Profiles[canonical]
	if isThirdPartyClaudeGateway(probed) {
		if !ok || !isThirdPartyClaudeGateway(saved) || profileFingerprint(canonical, saved) != probedFP {
			return nil
		}
		if err := writeGatewaySuccess(path, canonical, probedFP, at); err != nil {
			return err
		}
		if saved.Unavailable != nil {
			return config.MarkAvailable(path, canonical)
		}
		return nil
	}
	if ok && saved.Unavailable == nil {
		return nil
	}
	return config.MarkAvailable(path, canonical)
}

func isUnverifiedThirdPartyGateway(name string, p config.Profile) bool {
	return isThirdPartyClaudeGateway(p) && readGatewaySuccess("", name, p) == ""
}
