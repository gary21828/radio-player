package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestSessionPersistsMute(t *testing.T) {
	useTempConfig(t)
	path, err := sessionPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteJSON(path, map[string]string{"last_query": "jazz"}); err != nil {
		t.Fatal(err)
	}
	if state := LoadSession(); state.Volume != 1 || state.LastQuery != "jazz" {
		t.Fatalf("legacy session: %+v", state)
	}
	if err := (SessionState{Volume: 0}).Save(); err != nil {
		t.Fatal(err)
	}
	if state := LoadSession(); state.Volume != 0 {
		t.Fatalf("mute was not restored: %+v", state)
	}
}

func TestSessionRestoredAfterRename(t *testing.T) {
	useTempConfig(t)
	root := os.Getenv("XDG_CONFIG_HOME")
	older := filepath.Join(root, "longwave", "session.json")
	if err := atomicWriteJSON(older, SessionState{LastQuery: "older", Volume: 1}); err != nil {
		t.Fatal(err)
	}
	if state := LoadSession(); state.LastQuery != "older" {
		t.Fatalf("older session was not restored: %+v", state)
	}
	previous := filepath.Join(root, "cli_radio_player", "session.json")
	migrated := SessionState{
		LastStation: &Station{Name: "Jazz Radio", URL: "https://example.org/jazz"},
		LastQuery:   "jazz",
		Volume:      0,
	}
	if err := atomicWriteJSON(previous, migrated); err != nil {
		t.Fatal(err)
	}

	restored := LoadSession()
	if restored.LastStation == nil || *restored.LastStation != *migrated.LastStation ||
		restored.LastQuery != migrated.LastQuery || restored.Volume != migrated.Volume {
		t.Fatalf("previous session was not restored: %+v", restored)
	}

	restored.LastQuery = "classical"
	if err := restored.Save(); err != nil {
		t.Fatal(err)
	}
	if current := LoadSession(); current.LastQuery != "classical" {
		t.Fatalf("current session did not take precedence: %+v", current)
	}
	if previousState, err := readSessionFile(previous); err != nil || previousState.LastQuery != "jazz" {
		t.Fatalf("previous session changed: %+v, %v", previousState, err)
	}
}

func TestFavoritesRestoredAfterRename(t *testing.T) {
	useTempConfig(t)
	root := os.Getenv("XDG_CONFIG_HOME")
	station := Station{URL: "https://example.org/radio"}
	previous := filepath.Join(root, "cli_radio_player", "favorites.json")
	if err := atomicWriteJSON(previous, Favorites{Stations: []Station{station}}); err != nil {
		t.Fatal(err)
	}
	favorites, err := LoadFavorites()
	if err != nil || !favorites.Has(station) {
		t.Fatalf("previous favorites were not restored: %+v, %v", favorites, err)
	}
	current := filepath.Join(root, "radio-player", "favorites.json")
	stored, err := readFavoritesFile(current)
	if err != nil || !stored.Has(station) {
		t.Fatalf("favorites were not saved under the new name: %+v, %v", stored, err)
	}
}

func TestUnreadableFavoritesArePreserved(t *testing.T) {
	useTempConfig(t)
	path, err := favoritesPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const original = `{"stations":[`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	favorites, err := LoadFavorites()
	if err == nil {
		t.Fatal("expected a load error")
	}
	favorites.Add(Station{URL: "https://example.org/stream"})
	if err := favorites.Save(); err == nil {
		t.Fatal("saved over unreadable favorites")
	}
	stored, err := os.ReadFile(path)
	if err != nil || string(stored) != original {
		t.Fatalf("favorites changed: %q, %v", stored, err)
	}
}

func useTempConfig(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("requires support for XDG_CONFIG_HOME")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func TestSearchCombinesExplicitAndUnprefixedName(t *testing.T) {
	params := url.Values{}
	applySearchQuery(params, "name:Radio Nova cc:fr tag:jazz")
	if params.Get("name") != "Radio Nova" || params.Get("countrycode") != "fr" || params.Get("tag") != "jazz" {
		t.Fatalf("unexpected query: %v", params)
	}
}

func TestDetailsActionsUseDisplayedStation(t *testing.T) {
	m := model{
		player:         NewPlayer(),
		showDetails:    true,
		detailsStation: Station{URL: "https://example.org/radio"},
	}
	previous := clipboardWrite
	t.Cleanup(func() { clipboardWrite = previous })
	var copied string
	clipboardWrite = func(text string) error {
		copied = text
		return nil
	}
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	if cmd == nil {
		t.Fatal("details did not handle copy")
	}
	next, _ = next.Update(cmd())
	if copied != m.detailsStation.URL || next.(model).detailsStatus != "Stream URL copied" {
		t.Fatalf("copied %q, status %q", copied, next.(model).detailsStatus)
	}
}

func TestViewsFitTerminal(t *testing.T) {
	useTempConfig(t)
	m := initialModel()
	defer m.cancelPending()
	m.stations = []Station{{Name: "ラジオ Example", URL: "https://example.org/" + strings.Repeat("long-path", 30)}}
	m.refreshPopular()
	m.detailsStation = m.stations[0]

	for _, size := range []tea.WindowSizeMsg{{Width: 80, Height: 24}, {Width: 72, Height: 8}, {Width: 40, Height: 16}, {Width: 20, Height: 8}, {Width: 3, Height: 3}} {
		for _, details := range []bool{false, true} {
			t.Run(fmt.Sprintf("%dx%d/details=%v", size.Width, size.Height, details), func(t *testing.T) {
				next, _ := m.Update(size)
				resized := next.(model)
				resized.showDetails = details
				lines := strings.Split(resized.View(), "\n")
				if len(lines) > size.Height {
					t.Errorf("view has %d rows", len(lines))
				}
				for _, line := range lines {
					if width := ansi.StringWidth(line); width > size.Width {
						t.Errorf("view has a %d-column line: %q", width, line)
					}
				}
			})
		}
	}
}

func TestStopCancelsReconnect(t *testing.T) {
	useTestBackend(t, "mpv", "exit 1")
	p := NewPlayer()
	p.SetRetryPolicy(2, 150*time.Millisecond)
	if err := p.Play(Station{URL: "https://example.org/radio"}); err != nil {
		t.Fatal(err)
	}
	if event := nextPlaybackEvent(t, p); event.Kind != PlaybackRetrying {
		t.Fatalf("expected retry, got %+v", event)
	}
	p.Stop()
	select {
	case event := <-p.Events():
		t.Fatalf("event after stop: %+v", event)
	case <-time.After(300 * time.Millisecond):
	}
	if p.IsPlaying() {
		t.Fatal("stopped stream is active")
	}
}

func TestConcurrentPlaybackCleansUpAttempts(t *testing.T) {
	useTestBackend(t, "mpv", "exec /bin/sleep 10")
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	p := NewPlayer()
	defer p.Stop()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := p.Play(Station{URL: "https://example.org/radio"}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			p.Stop()
		}()
	}
	wg.Wait()
	p.Stop()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("leftover mpv socket directories: %v, %v", entries, err)
	}
}

func TestFFplayReportsInputFailureOnSuccessfulExit(t *testing.T) {
	useTestBackend(t, "ffplay", "echo 'input failed' >&2; exit 0")
	p := NewPlayer()
	p.SetRetryPolicy(0, 0)
	if err := p.Play(Station{URL: "https://example.org/radio"}); err != nil {
		t.Fatal(err)
	}
	event := nextPlaybackEvent(t, p)
	if event.Kind != PlaybackFailed || event.Err == nil || !strings.Contains(event.Err.Error(), "input failed") {
		t.Fatalf("expected input failure, got %+v", event)
	}
}

func useTestBackend(t *testing.T, name, script string) {
	t.Helper()
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		t.Skip("requires a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func nextPlaybackEvent(t *testing.T, p *Player) PlaybackEvent {
	t.Helper()
	select {
	case event := <-p.Events():
		return event
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for playback event")
		return PlaybackEvent{}
	}
}
