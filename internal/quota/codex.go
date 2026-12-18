package quota

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
)

const (
	codexCacheFile  = ".offload-quota.json"
	codexCacheLimit = 16384
)

// CodexCachedFor reads the limit windows that the account check stored for a managed Codex
// account and evaluates them at now with the same freshness rule as AGY balances: data older than
// MaxAge, or a window past its reset, yields status "stale", which never excludes an account.
//
// The bool is false when the account name is invalid or no regular, size-bounded cache exists.
// It does not check the account's sign-in state; callers that act on the balance must do that.
// It reads one local file and never contacts Codex.
func CodexCachedFor(account string, now time.Time) (Info, bool) {
	home, err := config.AccountHome("codex", account, false)
	if err != nil {
		return Info{}, false
	}
	path := filepath.Join(home, codexCacheFile)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > codexCacheLimit {
		return Info{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) > codexCacheLimit {
		return Info{}, false
	}
	var s Snapshot
	if json.Unmarshal(data, &s) != nil {
		return Info{}, false
	}
	return s.For("codex", now), true
}
