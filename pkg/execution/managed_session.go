//go:build darwin || linux

package execution

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// ManagedSession serializes turns and keeps model history in a private SDK
// directory. Use a different directory for each conversation.
type ManagedSession struct {
	directory string
	pool      *ManagedModelPool
}

func OpenManagedSession(directory string, pool *ManagedModelPool) (*ManagedSession, error) {
	if pool == nil {
		return nil, errors.New("a managed model pool is required")
	}
	store, err := OpenContextStore(directory)
	if err != nil {
		return nil, err
	}
	return &ManagedSession{directory: store.root, pool: pool}, nil
}

type managedSessionRecord struct {
	Selection ManagedModelSelection `json:"selection"`
	History   []ManagedMessage      `json:"history"`
}

// Run appends a user message and persists a completed turn. If a model or a
// tool may have started but did not complete, the session is kept as evidence
// and subsequent requests fail closed. The caller can start a new session
// after checking whether any interrupted operation had an effect.
func (s *ManagedSession) Run(ctx context.Context, prompt string, turn ManagedTurn) (ManagedTurnResult, error) {
	return s.run(ctx, prompt, turn, s.pool.client.Message)
}

func (s *ManagedSession) run(ctx context.Context, prompt string, turn ManagedTurn, invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error)) (ManagedTurnResult, error) {
	var empty ManagedTurnResult
	if prompt == "" || len(turn.Messages) != 0 {
		return empty, errors.New("provide a user message and let the managed session load its own history")
	}
	lock, err := os.OpenFile(filepath.Join(s.directory, "lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return empty, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return empty, errors.New("the managed session is busy")
	}
	path := filepath.Join(s.directory, "history.json")
	var state managedSessionRecord
	if err := loadManagedSession(path, &state); err != nil && !errors.Is(err, os.ErrNotExist) {
		return empty, err
	}
	account, model := turn.Selection.Account, turn.Selection.Model
	if state.Selection.Account != "" {
		if account != "" && account != state.Selection.Account || model != "" && model != state.Selection.Model {
			return empty, errors.New("a managed session must continue with its original account and model")
		}
		turn.Selection = state.Selection
	}
	selection, err := s.pool.Select(turn.Selection)
	if err != nil {
		return empty, err
	}
	content, err := json.Marshal(prompt)
	if err != nil {
		return empty, err
	}
	turn.Messages = append(state.History, ManagedMessage{Role: "user", Content: content})
	pending := filepath.Join(s.directory, "pending")
	file, err := os.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return empty, errors.New("an earlier managed turn may have executed; review it before starting another session")
		}
		return empty, err
	}
	if err := file.Close(); err != nil {
		return empty, err
	}
	result, err := runManagedTurn(ctx, selection, turn, invoke)
	if err != nil {
		return result, err
	}
	if err := saveManagedSession(path, managedSessionRecord{Selection: selection, History: result.Messages}); err != nil {
		return result, err
	}
	return result, os.Remove(pending)
}

func loadManagedSession(path string, dest *managedSessionRecord) error {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 4<<20 {
		return errors.New("managed session history is not a private, bounded file")
	}
	decoder := json.NewDecoder(io.LimitReader(file, 4<<20))
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF || dest.Selection.Account == "" || dest.Selection.Model == "" {
		return errors.New("invalid managed session history")
	}
	return nil
}

func saveManagedSession(path string, value managedSessionRecord) error {
	body, err := json.Marshal(value)
	if err != nil || len(body) > 4<<20 {
		return errors.New("managed session history exceeds the supported size")
	}
	file, err := os.CreateTemp(filepath.Dir(path), "history-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(body); err != nil {
		_ = file.Close()
		return err
	}
	err = file.Sync()
	closeErr := file.Close()
	if err := errors.Join(err, closeErr); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
