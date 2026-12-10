package main

import (
	"encoding/json"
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
	path, err := sessionPath()
	if err != nil {
		return SessionState{Volume: 1}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return SessionState{Volume: 1}
	}
	state := SessionState{Volume: 1}
	if err := json.Unmarshal(data, &state); err != nil {
		return SessionState{Volume: 1}
	}
	if state.Volume < 0 || state.Volume > 1 {
		state.Volume = 1
	}
	return state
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
