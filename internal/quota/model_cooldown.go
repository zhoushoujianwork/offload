package quota

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/history"
)

const modelQuotaCooldown = 5 * time.Minute

func modelCooldownPath(provider, model string, profile config.Profile) string {
	identity, _ := json.Marshal([]string{provider, model, profile.BaseURL, profile.Token, profile.TokenCmd})
	return filepath.Join(filepath.Dir(history.Path()), "model-quota", fmt.Sprintf("%x", sha256.Sum256(identity)))
}

// ModelRetryAt returns a temporary hold from a recent explicit quota rejection.
// Native quota windows are read separately and can outlast this hold.
func ModelRetryAt(provider, model string, profile config.Profile, now time.Time) time.Time {
	path := modelCooldownPath(provider, model, profile)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 128 {
		return time.Time{}
	}
	data, err := os.ReadFile(path)
	until, parseErr := time.Parse(time.RFC3339Nano, string(data))
	if err != nil || parseErr != nil || !until.After(now) || until.After(now.Add(modelQuotaCooldown)) {
		return time.Time{}
	}
	return until
}

// NoteModelQuota records a bounded retry delay without marking the entire
// gateway unavailable or guessing the provider's actual reset time.
func NoteModelQuota(provider, model string, profile config.Profile, now time.Time) {
	path := modelCooldownPath(provider, model, profile)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return
	}
	file, err := os.CreateTemp(dir, ".quota-")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	_, writeErr := file.WriteString(now.Add(modelQuotaCooldown).UTC().Format(time.RFC3339Nano))
	if closeErr := file.Close(); closeErr == nil && writeErr == nil {
		_ = os.Rename(file.Name(), path)
	}
}
