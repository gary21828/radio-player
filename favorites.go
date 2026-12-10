package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const appName = "cli_radio_player"

// Previous config directory names, newest first. Favorites are migrated
// from the first one found on first run.
var legacyAppNames = []string{"longwave", "shortwave-term"}

type Favorites struct {
	Stations []Station `json:"stations"`
	loadErr  error
}

func configDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err == nil && dir != "" {
		return filepath.Join(dir, appName), nil
	}
	home, herr := os.UserHomeDir()
	if herr != nil {
		return "", herr
	}
	return filepath.Join(home, ".config", appName), nil
}

func favoritesPath() (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "favorites.json"), nil
}

func legacyFavoritesPaths() ([]string, error) {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return nil, herr
		}
		dir = filepath.Join(home, ".config")
	}
	paths := make([]string, 0, len(legacyAppNames))
	for _, name := range legacyAppNames {
		paths = append(paths, filepath.Join(dir, name, "favorites.json"))
	}
	return paths, nil
}

func readFavoritesFile(path string) (*Favorites, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fav Favorites
	if err := json.Unmarshal(data, &fav); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if fav.Stations == nil {
		fav.Stations = []Station{}
	}
	return &fav, nil
}

// LoadFavorites never returns a nil Favorites. If the file is corrupt or
// unreadable it returns an empty library alongside the error so the UI can
// keep running and show a warning.
func LoadFavorites() (*Favorites, error) {
	path, err := favoritesPath()
	if err != nil {
		return &Favorites{Stations: []Station{}}, err
	}

	fav, err := readFavoritesFile(path)
	if err == nil {
		return fav, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		err = fmt.Errorf("load favorites: %w", err)
		return &Favorites{loadErr: err}, err
	}

	// First run after a rename: migrate the old libraries, newest first.
	legacyPaths, err := legacyFavoritesPaths()
	if err != nil {
		return &Favorites{loadErr: err}, err
	}
	for _, legacyPath := range legacyPaths {
		legacy, err := readFavoritesFile(legacyPath)
		if err == nil {
			if len(legacy.Stations) > 0 {
				if err := legacy.Save(); err != nil {
					return legacy, fmt.Errorf("migrate favorites: %w", err)
				}
			}
			return legacy, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			err = fmt.Errorf("load legacy favorites: %w", err)
			return &Favorites{loadErr: err}, err
		}
	}

	return &Favorites{Stations: []Station{}}, nil
}

// Save writes atomically: a crash mid-write can never leave a truncated
// favorites file behind.
func (f *Favorites) Save() error {
	if f == nil {
		return nil
	}
	if f.loadErr != nil {
		return f.loadErr
	}
	if f.Stations == nil {
		f.Stations = []Station{}
	}
	path, err := favoritesPath()
	if err != nil {
		return err
	}
	return atomicWriteJSON(path, f)
}

// atomicWriteJSON writes to a temporary file in the same directory, syncs it,
// then renames it over the target. Readers therefore see either the old file
// or the complete new one, never a partial write.
func atomicWriteJSON(path string, value interface{}) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".cli_radio_player-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op once renamed

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func favoriteKey(s Station) string {
	if s.StationUUID != "" {
		return "uuid:" + s.StationUUID
	}
	if stream := s.StreamURL(); stream != "" {
		return "url:" + stream
	}
	return ""
}

func (f *Favorites) Add(s Station) {
	if favoriteKey(s) == "" || f.Has(s) {
		return
	}
	f.Stations = append(f.Stations, s)
}

func (f *Favorites) Remove(station Station) {
	key := favoriteKey(station)
	filtered := make([]Station, 0, len(f.Stations))
	for _, s := range f.Stations {
		if favoriteKey(s) != key {
			filtered = append(filtered, s)
		}
	}
	f.Stations = filtered
}

func (f *Favorites) Has(station Station) bool {
	key := favoriteKey(station)
	if key == "" {
		return false
	}
	for _, s := range f.Stations {
		if favoriteKey(s) == key {
			return true
		}
	}
	return false
}
