# cli_radio_player

A terminal-based internet radio player inspired by the GNOME Shortwave app.

Search and play from the community [Radio Browser](https://www.radio-browser.info/) database of 50,000+ stations, keep a local favorites library, and stream audio with `mpv` or `ffplay`.

## Features

- Single-page dashboard with three panes: Popular, Favorites and Now Playing
- Browse popular stations or search by name/tag/country/codec; results replace the Popular pane
- Favorites library stored in `~/.config/cli_radio_player/favorites.json`
  (respects `$XDG_CONFIG_HOME`)
- Session state (last station, query, volume) in `~/.config/cli_radio_player/session.json`
  (respects `$XDG_CONFIG_HOME`)
- Playback via `mpv` (preferred) or `ffplay`; the active backend is shown in the UI
- Automatic reconnect with backoff after a stream drops
- Live ICY track titles in the Now Playing pane (mpv IPC)
- Volume and pause controls (mpv IPC)
- Detects when a stream ends or fails and reports it in the status bar
- Details view with full station metadata, plus copy/open shortcuts
- Reports clicks back to Radio Browser
- Clean Bubble Tea TUI
- Failover and caching across Radio Browser servers

If you upgrade from `longwave` or `shortwave-term`, the player looks for favorites
and session settings in the previous config directories. Existing files in
`cli_radio_player` take precedence, and future saves use that directory.

## Requirements

- Go 1.22+
- `mpv` or `ffplay` (from ffmpeg) in your PATH

### Install player

```bash
# Debian/Ubuntu
sudo apt install mpv

# Fedora
sudo dnf install mpv

# macOS
brew install mpv

# Arch
sudo pacman -S mpv
```

## Build & Run

```bash
git clone https://github.com/gary21828/radio-player.git
cd radio-player
go build -o cli_radio_player .
./cli_radio_player
```

Or run directly:

```bash
go run .
```

## Keyboard shortcuts

| Key       | Action                                      |
|-----------|---------------------------------------------|
| Tab       | Switch between Popular and Favorites panes  |
| Shift+Tab | Switch panes in the other direction         |
| ↑ / ↓     | Navigate stations in the focused pane       |
| Enter     | Play selected station                       |
| f         | Add/remove the selected station as favorite |
| r         | Replay / retry the last station             |
| /         | Search; results appear in the Popular pane  |
| p         | Focus Popular and reload popular stations   |
| l         | Focus the Favorites pane                    |
| d         | Show station details (↑ / ↓ to scroll, d or Esc to close)    |
| c         | Copy the stream URL                         |
| u         | Open the station homepage                   |
| + / =     | Volume up                                   |
| - / _     | Volume down                                 |
| Space     | Pause / resume (mpv only)                   |
| s         | Stop playback                               |
| q         | Quit                                        |
| Esc       | Cancel search or close details              |

The Now Playing pane shows the active station, backend and available mpv
track and volume information. Narrow terminals stack the panes. Very small
terminals show the focused selection and playback status in a compact view.

### Search syntax

Plain words search station names. Prefixes search other fields:

```text
jazz
jazz tag:smooth
tag:jazz cc:de
codec:MP3 language:english
```

Supported prefixes: `name:`, `tag:`, `country:`, `cc:` (country code),
`codec:`, and `language:` / `lang:`.

## Notes

- Stations come from radio-browser.info. You can add custom streams by extending the favorites format or the code.
- The popular list is cached in memory for five minutes to avoid repeat API calls.
- Volume, pause and live track metadata require mpv. With the ffplay fallback, playback still works but those controls are unavailable.
- Stream playback and homepage shortcuts support HTTP and HTTPS URLs.
- System volume still affects the output; mpv's volume is an additional software gain.
- Click reporting uses Radio Browser's `/json/url/{uuid}` endpoint.

Inspired by [Shortwave](https://apps.gnome.org/Shortwave/).
