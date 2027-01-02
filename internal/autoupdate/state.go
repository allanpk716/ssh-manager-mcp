package autoupdate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type persistedState struct {
	TargetVersion string    `json:"target_version"`
	Count         int       `json:"count"`
	LastAttempt   time.Time `json:"last_attempt"`
	Status        Status    `json:"status"`
}

var backoffSteps = []time.Duration{10 * time.Minute, 30 * time.Minute, 2 * time.Hour}

const fixedBackoff = 6 * time.Hour

func readState(path string) (*persistedState, error) {
	if path == "" {
		return nil, errors.New("automatic update state path is empty")
	}
	blob, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state persistedState
	if err := json.Unmarshal(blob, &state); err != nil {
		return nil, nil
	}
	return &state, nil
}

func writeState(path string, state persistedState) error {
	if path == "" {
		return errors.New("automatic update state path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	blob, err := json.Marshal(state)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".auto-update-state-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(blob); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("atomic write automatic update state: %w", err)
	}
	return nil
}

func backoffElapsed(state persistedState, now time.Time) bool {
	if state.Status == StatusNoPermission {
		return now.Sub(state.LastAttempt) >= fixedBackoff
	}
	index := state.Count - 1
	if index < 0 {
		return true
	}
	if index >= len(backoffSteps) {
		return now.Sub(state.LastAttempt) >= fixedBackoff
	}
	return now.Sub(state.LastAttempt) >= backoffSteps[index]
}
