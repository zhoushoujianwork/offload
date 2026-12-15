//go:build !unix

package config

func LockAccount(backend, name string, exclusive bool) (func(), error) { return nil, ErrAccount }
