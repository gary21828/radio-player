package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// SessionState holds small bits of UI state that should survive a restart.
// It lives next to favorites.json so a single config directory is enough.
type SessionState struct {
	LastStation *Station `json:"last_station,omitempty"`
	LastQuery   string   `json:"last_query,omitempty"`
	Volume      float64  `json:"volume"`
	Backend     string   `json:"backend,omitempty"`
}

func sessionPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "session.json"), nil
}

func LoadSession() SessionState {
	defaults := SessionState{Volume: 1}
	path, err := sessionPath()
	if err != nil {
		return defaults
	}
	state, err := readSessionFile(path)
	if err == nil {
		return state
	}

	// Restore old settings only when the current file has not been created.
	if errors.Is(err, os.ErrNotExist) {
		for _, previous := range legacyConfigPaths(path) {
			state, err := readSessionFile(previous)
			if err == nil {
				return state
			}
			if !errors.Is(err, os.ErrNotExist) {
				break
			}
		}
	}
	return defaults
}

func readSessionFile(path string) (SessionState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return SessionState{}, err
	}
	state := SessionState{Volume: 1}
	if err := json.Unmarshal(data, &state); err != nil {
		return SessionState{}, err
	}
	if state.Volume < 0 || state.Volume > 1 {
		state.Volume = 1
	}
	return state, nil
}

func (s SessionState) Save() error {
	path, err := sessionPath()
	if err != nil {
		return err
	}
	return atomicWriteJSON(path, s)
}

func (s *SessionState) remember(station Station) {
	s.LastStation = &station
}

func (s SessionState) summary() string {
	if s.LastStation == nil {
		return ""
	}
	return fmt.Sprintf("Last played: %s (press r to resume)", s.LastStation.DisplayName())
}
