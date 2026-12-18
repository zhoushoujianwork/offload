package modelpool

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/zhoushoujianwork/offload/internal/config"
	"github.com/zhoushoujianwork/offload/internal/worker"
)

const maxCacheBytes = 2 << 20

type cachedCatalog struct {
	Checked time.Time            `json:"checked_at"`
	Models  []worker.ModelChoice `json:"models"`
	Stale   bool                 `json:"stale,omitempty"`
	Unsafe  bool                 `json:"unsafe,omitempty"`
}

func cacheFile(configPath string, p Provider) string {
	data, _ := json.Marshal([]string{p.ID, p.Profile.BaseURL, p.Profile.Token, p.Profile.TokenCmd,
		p.Profile.AuthMode, p.Profile.AccountID()})
	if p.Kind == KindAccount {
		state := config.ReadAccount(p.Backend, p.Profile.AccountID())
		data = append(data, state.CheckedAt...)
	}
	digest := sha256.Sum256(data)
	return filepath.Join(filepath.Dir(configPath), "model-catalogs", hex.EncodeToString(digest[:])+".json")
}

func readCatalogCache(path string) cachedCatalog {
	saved := readStoredCatalog(path)
	if time.Since(saved.Checked) > catalogMaxAge {
		return cachedCatalog{}
	}
	return saved
}

// A legacy catalog can seed selections even when its data is too old to route.
func readStoredCatalog(path string) cachedCatalog {
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 {
		return cachedCatalog{}
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > maxCacheBytes {
		return cachedCatalog{}
	}
	var saved cachedCatalog
	data, err := os.ReadFile(path)
	if err != nil || len(data) > maxCacheBytes || json.Unmarshal(data, &saved) != nil {
		return cachedCatalog{}
	}
	if saved.Checked.IsZero() || time.Since(saved.Checked) < 0 {
		return cachedCatalog{}
	}
	return saved
}

func writeCatalogCache(path string, saved cachedCatalog) {
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return
	}
	data, err := json.Marshal(saved)
	if err != nil || len(data) > maxCacheBytes {
		return
	}
	file, err := os.CreateTemp(dir, ".catalog-")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr == nil && closeErr == nil {
		_ = os.Rename(file.Name(), path)
	}
}
