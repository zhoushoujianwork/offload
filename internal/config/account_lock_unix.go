//go:build unix

package config

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// Existing calls share a lease. Credential changes need an exclusive lease.
func LockAccount(backend, name string, exclusive bool) (func(), error) {
	home, err := AccountHome(backend, name, false)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(home, ".offload.lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, ErrAccount
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	if syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, errors.New("account busy; retry after the current operation")
	}
	return func() { f.Close() }, nil
}
