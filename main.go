package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	statusStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#AAAAAA")).
			Padding(0, 1)

	playingStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#50FA7B")).
			Bold(true).
			Padding(0, 1)

	helpStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#6272A4"))

	emptyStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#6272A4")).
			Italic(true)

	paneStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#44475A"))

	focusedPaneStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color("#FF7F50"))

	livePaneStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#50FA7B"))

	paneTitleDimStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("#8BE9FD"))

	paneTitleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#FF7F50"))

	liveTitleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#50FA7B"))
)

type focusPane int

const (
	focusPopular focusPane = iota
	focusFavorites
)

type item struct {
	station Station
	fav     bool
}

func (i item) FilterValue() string { return i.station.DisplayName() }
func (i item) Title() string {
	prefix := "  "
	if i.fav {
		prefix = "★ "
	}
	return prefix + i.station.DisplayName()
}
func (i item) Description() string { return i.station.Description() }

type model struct {
	popular       list.Model
	favoritesList list.Model
	input         textinput.Model
	spinner       spinner.Model
	searching     bool
	loading       bool
	player        *Player
	favorites     *Favorites
	stations      []Station
	focus         focusPane
	popularQuery  string
	popularSearch bool
	initialLoad   tea.Cmd
	status        string
	err           error
	width         int
	height        int

	// Session and playback controls.
	session        SessionState
	showDetails    bool
	detailsStation Station
	detailsOffset  int
	detailsStatus  string

	reqSeq int
	cancel context.CancelFunc
}

func stationDelegate(active bool) list.DefaultDelegate {
	delegate := list.NewDefaultDelegate()
	// The pane border already frames the list, so drop the delegate's own
	// left border. The focused pane gets the accent colour; the unfocused one
	// stays dim so only one selection looks active.
	colour := lipgloss.Color("#8BE9FD")
	if active {
		colour = lipgloss.Color("#FF7F50")
	}
	title := lipgloss.NewStyle().
		Foreground(colour).
		Padding(0, 0, 0, 2)
	if active {
		title = title.Bold(true)
	}
	delegate.Styles.SelectedTitle = title
	delegate.Styles.SelectedDesc = lipgloss.NewStyle().
		Foreground(colour).
		Padding(0, 0, 0, 2)
	return delegate
}

func newStationList() list.Model {
	l := list.New(nil, stationDelegate(false), 0, 0)
	l.SetShowTitle(false)
	l.SetShowStatusBar(false)
	l.SetShowHelp(false)
	l.SetFilteringEnabled(false)
	return l
}

func (m *model) setFocus(pane focusPane) {
	m.focus = pane
	m.popular.SetDelegate(stationDelegate(pane == focusPopular))
	m.favoritesList.SetDelegate(stationDelegate(pane == focusFavorites))
}

func initialModel() model {
	ti := textinput.New()
	ti.Placeholder = "name, tag:jazz, country:de, codec:MP3"
	ti.CharLimit = 64
	ti.Width = 40

	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("#FF7F50"))

	fav, favErr := LoadFavorites()
	if fav == nil {
		fav = &Favorites{Stations: []Station{}}
	}
	player := NewPlayer()
	session := LoadSession()
	_ = player.SetVolume(session.Volume)
	ti.SetValue(session.LastQuery)

	status := "Loading popular stations..."
	if summary := session.summary(); summary != "" {
		status = summary + " · " + status
	}

	m := model{
		popular:       newStationList(),
		favoritesList: newStationList(),
		input:         ti,
		spinner:       sp,
		player:        player,
		favorites:     fav,
		session:       session,
		loading:       true,
		status:        status,
		width:         80,
		height:        24,
	}

	m.setFocus(focusPopular)

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	m.cancel = cancel
	m.reqSeq = 1
	seq := m.reqSeq
	m.initialLoad = func() tea.Msg {
		stations, err := TopStations(ctx, 40)
		return stationsLoaded{stations: stations, err: err, fromSearch: false, seq: seq}
	}

	m.refreshFavorites()
	if favErr != nil {
		m.status = "Favorites warning: " + favErr.Error() + " · " + status
	}
	m.resizeLists()
	return m
}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.waitForPlayback(), m.waitForMetadata(), m.spinner.Tick, m.initialLoad)
}

type stationsLoaded struct {
	stations   []Station
	err        error
	fromSearch bool
	query      string
	seq        int
}

type playbackFinished struct {
	event PlaybackEvent
}

type metadataReceived struct{}

type externalActionResult string

func (m model) waitForPlayback() tea.Cmd {
	return func() tea.Msg {
		event, ok := <-m.player.Events()
		if !ok {
			return nil
		}
		return playbackFinished{event: event}
	}
}

func (m model) waitForMetadata() tea.Cmd {
	return func() tea.Msg {
		_, ok := <-m.player.Metadata()
		if !ok {
			return nil
		}
		return metadataReceived{}
	}
}

func (m *model) cancelPending() {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.loading = false
	m.reqSeq++
}

func (m *model) startLoad(fromSearch bool, query, status string, fetch func(context.Context) ([]Station, error)) tea.Cmd {
	m.cancelPending()
	m.err = nil
	m.loading = true
	m.status = status

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	m.cancel = cancel
	seq := m.reqSeq

	return tea.Batch(m.spinner.Tick, func() tea.Msg {
		stations, err := fetch(ctx)
		return stationsLoaded{
			stations:   stations,
			err:        err,
			fromSearch: fromSearch,
			query:      query,
			seq:        seq,
		}
	})
}

func setItemsPreserveSelection(l *list.Model, items []list.Item) {
	index := l.Index()
	l.SetItems(items)
	if len(items) == 0 {
		return
	}
	if index >= len(items) {
		index = len(items) - 1
	}
	if index < 0 {
		index = 0
	}
	l.Select(index)
}

func (m *model) refreshPopular() {
	items := make([]list.Item, 0, len(m.stations))
	for _, s := range m.stations {
		items = append(items, item{station: s, fav: m.favorites.Has(s)})
	}
	setItemsPreserveSelection(&m.popular, items)
}

func (m *model) refreshFavorites() {
	items := make([]list.Item, 0, len(m.favorites.Stations))
	for _, s := range m.favorites.Stations {
		items = append(items, item{station: s, fav: true})
	}
	setItemsPreserveSelection(&m.favoritesList, items)
}

func (m *model) toggleFavorite(s Station) {
	if favoriteKey(s) == "" {
		m.status = "Station has no ID or stream URL"
		return
	}
	previous := m.favorites.Stations
	had := m.favorites.Has(s)
	if had {
		m.favorites.Remove(s)
	} else {
		m.favorites.Add(s)
	}

	if err := m.favorites.Save(); err != nil {
		m.favorites.Stations = previous
		m.status = "Could not save favorites: " + err.Error()
	} else if had {
		m.status = "Removed from favorites"
	} else {
		m.status = "Added to favorites ★"
	}

	m.refreshPopular()
	m.refreshFavorites()
}

func (m *model) selectedStation() (Station, bool) {
	var l *list.Model
	if m.focus == focusFavorites {
		l = &m.favoritesList
	} else {
		l = &m.popular
	}
	if selected, ok := l.SelectedItem().(item); ok {
		return selected.station, true
	}
	return Station{}, false
}

// currentOrSelected prefers the playing station, then the focused pane.
func (m *model) currentOrSelected() (Station, bool) {
	if current := m.player.Current(); current != nil {
		return *current, true
	}
	return m.selectedStation()
}

func (m *model) startPlay(s Station) {
	if err := m.player.Play(s); err != nil {
		m.status = "Play error: " + err.Error()
		return
	}

	m.err = nil
	m.session.remember(s)
	m.session.Volume = m.player.Volume()
	m.session.Backend = m.player.Backend()
	if err := m.session.Save(); err != nil {
		m.status = fmt.Sprintf("▶ Playing: %s  ·  session not saved: %v", s.DisplayName(), err)
		return
	}
	m.status = fmt.Sprintf("▶ Playing: %s  ·  s stop · d details · r retry", s.DisplayName())
}

func (m *model) retryStation() {
	if m.session.LastStation != nil {
		m.startPlay(*m.session.LastStation)
		return
	}
	station, ok := m.selectedStation()
	if !ok {
		m.status = "Nothing to retry"
		return
	}
	m.startPlay(station)
}

func (m *model) changeVolume(delta float64) {
	next := m.player.Volume() + delta
	if err := m.player.SetVolume(next); err != nil {
		m.status = err.Error()
		return
	}
	m.session.Volume = m.player.Volume()
	if err := m.session.Save(); err != nil {
		m.status = fmt.Sprintf("Volume %.0f%%  ·  session not saved: %v", m.session.Volume*100, err)
		return
	}
	m.status = fmt.Sprintf("Volume %.0f%%", m.session.Volume*100)
}

func (m *model) togglePause() {
	if !m.player.IsPlaying() {
		m.status = "Nothing playing"
		return
	}
	paused := !m.player.Paused()
	if err := m.player.SetPaused(paused); err != nil {
		m.status = err.Error()
		return
	}
	if paused {
		m.status = "Paused"
	} else {
		m.status = "Resumed"
	}
}

func copyStreamURL(station Station) tea.Cmd {
	return func() tea.Msg {
		target, err := checkHTTPURL(station.StreamURL())
		if err == nil {
			err = clipboardWrite(target)
		}
		if err != nil {
			return externalActionResult("Could not copy URL: " + err.Error())
		}
		return externalActionResult("Stream URL copied")
	}
}

func openStationHomepage(station Station) tea.Cmd {
	return func() tea.Msg {
		if strings.TrimSpace(station.Homepage) == "" {
			return externalActionResult("Station has no homepage")
		}
		if err := openURL(station.Homepage); err != nil {
			return externalActionResult("Could not open homepage: " + err.Error())
		}
		return externalActionResult("Homepage opened")
	}
}

func (m *model) resizeLists() {
	widths, heights, _ := m.layout()
	m.popular.SetShowPagination(heights[0] >= 8)
	m.favoritesList.SetShowPagination(heights[1] >= 8)
	m.popular.SetSize(max(1, widths[0]-2), max(1, heights[0]-3))
	m.favoritesList.SetSize(max(1, widths[1]-2), max(1, heights[1]-3))
}

// layout divides the screen into Popular, Favorites and Now Playing panes.
// Wide terminals get three columns; narrow terminals get three stacked rows.
func (m model) layout() (widths [3]int, heights [3]int, stacked bool) {
	w, h := m.width, m.height
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}

	totalHeight := h - 2 // status + help
	if totalHeight < 3 {
		totalHeight = 3
	}

	if w < 72 {
		stacked = true
		widths = [3]int{w, w, w}
		if totalHeight >= 12 {
			h1 := totalHeight * 40 / 100
			h2 := totalHeight * 32 / 100
			if h1 < 4 {
				h1 = 4
			}
			if h2 < 4 {
				h2 = 4
			}
			h3 := totalHeight - h1 - h2
			if h3 < 4 {
				h3 = 4
				h2 = totalHeight - h1 - h3
				if h2 < 4 {
					h2 = 4
				}
			}
			heights = [3]int{h1, h2, h3}
		} else {
			h1 := totalHeight / 3
			h2 := totalHeight / 3
			heights = [3]int{h1, h2, totalHeight - h1 - h2}
		}
		return widths, heights, stacked
	}

	available := w - 2 // two one-column gaps
	w1 := available * 40 / 100
	w2 := available * 32 / 100
	w3 := available - w1 - w2
	widths = [3]int{w1, w2, w3}
	heights = [3]int{totalHeight, totalHeight, totalHeight}
	return widths, heights, false
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeLists()

		m.input.Width = min(60, max(1, msg.Width-5))
		return m, nil

	case stationsLoaded:
		// A newer request has superseded this one.
		if msg.seq != m.reqSeq {
			return m, nil
		}
		if m.cancel != nil {
			m.cancel()
			m.cancel = nil
		}
		m.loading = false

		if msg.err != nil {
			m.err = msg.err
			m.status = "Error loading stations: " + msg.err.Error()
			return m, nil
		}

		m.err = nil
		m.stations = msg.stations
		m.popularSearch = msg.fromSearch
		m.popularQuery = msg.query
		if !msg.fromSearch {
			m.popularQuery = ""
		}
		m.refreshPopular()
		if len(m.stations) > 0 {
			m.popular.Select(0)
		}

		if msg.fromSearch {
			m.status = fmt.Sprintf("Search results for %q (%d stations)", msg.query, len(msg.stations))
		} else {
			m.status = fmt.Sprintf("Popular stations (%d)", len(msg.stations))
		}
		return m, nil

	case playbackFinished:
		ev := msg.event
		// An old stream's event may still be queued when a new station starts.
		if ev.Generation != m.player.Generation() {
			return m, m.waitForPlayback()
		}
		switch ev.Kind {
		case PlaybackRetrying:
			m.status = fmt.Sprintf("Reconnecting to %s (attempt %d)...", ev.Station.DisplayName(), ev.Attempt+1)
			if ev.Err != nil {
				m.status += " " + ev.Err.Error()
			}
		case PlaybackRestarted:
			m.status = "▶ Playing: " + ev.Station.DisplayName()
		case PlaybackFailed:
			m.status = fmt.Sprintf("Playback failed: %s: %v", ev.Station.DisplayName(), ev.Err)
		case PlaybackEnded:
			m.status = "Stream ended: " + ev.Station.DisplayName()
		}
		return m, m.waitForPlayback()

	case metadataReceived:
		return m, m.waitForMetadata()

	case externalActionResult:
		m.status = string(msg)
		if m.showDetails {
			m.detailsStatus = m.status
		}
		return m, nil

	case spinner.TickMsg:
		if !m.loading {
			return m, nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case tea.KeyMsg:
		// Ctrl+C always quits, including while the search field has focus.
		if msg.String() == "ctrl+c" {
			m.cancelPending()
			m.player.Stop()
			return m, tea.Quit
		}

		if m.showDetails {
			switch msg.String() {
			case "d", "esc":
				m.showDetails = false
			case "up", "k":
				m.detailsOffset = max(0, m.detailsOffset-1)
			case "down", "j":
				_, visible, lines := m.detailsContent()
				m.detailsOffset = min(max(0, len(lines)-visible), m.detailsOffset+1)
			case "c":
				return m, copyStreamURL(m.detailsStation)
			case "u":
				return m, openStationHomepage(m.detailsStation)
			case "q":
				m.cancelPending()
				m.player.Stop()
				return m, tea.Quit
			}
			return m, nil
		}

		if m.searching {
			switch msg.String() {
			case "enter":
				query := strings.TrimSpace(m.input.Value())
				m.searching = false
				m.input.Blur()
				m.setFocus(focusPopular)
				if query == "" {
					return m, nil
				}
				m.session.LastQuery = query
				_ = m.session.Save()
				return m, m.startLoad(true, query, fmt.Sprintf("Searching for %q...", query), func(ctx context.Context) ([]Station, error) {
					return SearchStations(ctx, query, 60)
				})
			case "esc":
				m.searching = false
				m.input.Blur()
				return m, nil
			default:
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(msg)
				return m, cmd
			}
		}

		switch msg.String() {
		case "q":
			m.cancelPending()
			m.player.Stop()
			return m, tea.Quit

		case "/":
			m.searching = true
			m.setFocus(focusPopular)
			m.input.SetValue(m.session.LastQuery)
			m.input.CursorEnd()
			cmd := m.input.Focus()
			return m, cmd

		case "tab", "shift+tab":
			if m.focus == focusPopular {
				m.setFocus(focusFavorites)
			} else {
				m.setFocus(focusPopular)
			}
			return m, nil

		case "p":
			m.setFocus(focusPopular)
			return m, m.startLoad(false, "", "Loading popular stations...", func(ctx context.Context) ([]Station, error) {
				return TopStations(ctx, 40)
			})

		case "l":
			m.setFocus(focusFavorites)
			return m, nil

		case "enter":
			if selected, ok := m.selectedStation(); ok {
				m.startPlay(selected)
			} else {
				m.status = "No station selected"
			}
			return m, nil

		case "r":
			m.retryStation()
			return m, nil

		case "s":
			m.player.Stop()
			m.status = "Stopped"
			return m, nil

		case "f":
			if selected, ok := m.selectedStation(); ok {
				m.toggleFavorite(selected)
			} else {
				m.status = "No station selected"
			}
			return m, nil

		case "+", "=":
			m.changeVolume(0.05)
			return m, nil

		case "-", "_":
			m.changeVolume(-0.05)
			return m, nil

		case " ":
			m.togglePause()
			return m, nil

		case "d":
			if station, ok := m.currentOrSelected(); ok {
				m.detailsStation = station
				m.detailsOffset = 0
				m.detailsStatus = ""
				m.showDetails = true
			} else {
				m.status = "No station selected"
			}
			return m, nil

		case "c", "u":
			station, ok := m.currentOrSelected()
			if !ok {
				m.status = "No station selected"
				return m, nil
			}
			if msg.String() == "c" {
				return m, copyStreamURL(station)
			}
			return m, openStationHomepage(station)
		}
	}

	if m.searching {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}

	var cmd tea.Cmd
	if m.focus == focusFavorites {
		m.favoritesList, cmd = m.favoritesList.Update(msg)
	} else {
		m.popular, cmd = m.popular.Update(msg)
	}
	return m, cmd
}

func (m model) View() string {
	if m.showDetails {
		return m.renderDetails()
	}

	if m.width < 30 || m.height < 8 || m.width < 72 && m.height < 16 {
		return m.renderCompact()
	}
	widths, heights, stacked := m.layout()

	popular := m.renderListPane(
		m.popularTitle(),
		&m.popular,
		widths[0],
		heights[0],
		m.focus == focusPopular,
		m.popularEmptyMessage(),
	)
	favorites := m.renderListPane(
		fmt.Sprintf("Favorites (%d)", len(m.favorites.Stations)),
		&m.favoritesList,
		widths[1],
		heights[1],
		m.focus == focusFavorites,
		emptyStyle.Render("No favorites yet.\nPress f on a station to add it."),
	)
	state := m.player.state()
	playing := m.renderPlayingPane(widths[2], heights[2], state)

	var main string
	if stacked {
		main = lipgloss.JoinVertical(lipgloss.Left, popular, favorites, playing)
	} else {
		main = lipgloss.JoinHorizontal(lipgloss.Top, popular, " ", favorites, " ", playing)
	}

	width := m.width
	if width <= 0 {
		width = 80
	}

	var bottom string
	if m.searching {
		search := "/ " + m.input.View()
		bottom = ansi.Truncate(search, width, "…") + "\n" +
			helpStyle.Render(ansi.Truncate("Enter to search · Esc to cancel", width, "…"))
	} else {
		status := sanitizeText(m.status)
		if m.loading {
			status = m.spinner.View() + " " + status
		}
		if width > 2 {
			status = ansi.Truncate(status, width-2, "…")
		}
		style := statusStyle
		if state.station != nil {
			style = playingStyle
		}
		bottom = style.Render(status) + "\n" +
			helpStyle.Render(ansi.Truncate(m.helpText(), width, "…"))
	}

	return main + "\n" + bottom
}

func (m model) renderCompact() string {
	pane := "Popular"
	if m.focus == focusFavorites {
		pane = "Favorites"
	} else if m.popularSearch {
		pane = "Search"
	}
	selected := pane + " · No station selected"
	if station, ok := m.selectedStation(); ok {
		selected = pane + " · " + station.DisplayName()
	}
	status := sanitizeText(m.status)
	state := m.player.state()
	playing := "Not playing"
	if state.station != nil {
		playing = state.station.DisplayName()
		if state.reconnecting {
			playing = "Reconnecting · " + playing
		} else if state.paused {
			playing = "Paused · " + playing
		} else {
			playing = "▶ " + playing
		}
	}
	lines := []string{selected, playing, status, "Tab panes · ↑↓ navigate · / search · q quit"}
	if m.searching {
		lines = []string{"/ " + m.input.View(), "Enter to search · Esc to cancel"}
	}
	return block(strings.Join(lines, "\n"), min(m.height, len(lines)), m.width)
}

func (m model) popularTitle() string {
	if m.popularSearch {
		return fmt.Sprintf("Search %q (%d)", m.popularQuery, len(m.stations))
	}
	return fmt.Sprintf("Popular (%d)", len(m.stations))
}

func (m model) popularEmptyMessage() string {
	if len(m.stations) > 0 {
		return ""
	}
	if m.loading {
		return emptyStyle.Render("Loading stations...")
	}
	if m.err != nil {
		return emptyStyle.Render("Could not load stations.")
	}
	if m.popularSearch {
		return emptyStyle.Render("No stations found.")
	}
	return emptyStyle.Render("No stations available.")
}

func (m model) renderListPane(title string, l *list.Model, width, height int, focused bool, empty string) string {
	contentWidth := width - 2
	contentHeight := height - 2
	if contentWidth < 1 {
		contentWidth = 1
	}
	if contentHeight < 1 {
		contentHeight = 1
	}

	bodyHeight := contentHeight - 1
	var body string
	if len(l.Items()) == 0 {
		body = empty
	} else {
		body = l.View()
	}
	body = block(body, bodyHeight, contentWidth)

	borderStyle := paneStyle
	titleStyle := paneTitleDimStyle
	if focused {
		borderStyle = focusedPaneStyle
		titleStyle = paneTitleStyle
	}

	return renderPane(title, body, contentWidth, contentHeight, borderStyle, titleStyle)
}

func (m model) renderPlayingPane(width, height int, state playbackState) string {
	contentWidth := width - 2
	contentHeight := height - 2
	if contentWidth < 1 {
		contentWidth = 1
	}
	if contentHeight < 1 {
		contentHeight = 1
	}

	var lines []string
	station := state.station
	if station == nil {
		lines = []string{
			paneTitleDimStyle.Render("● Not playing"),
			"",
			emptyStyle.Render("Select a station and press Enter."),
		}
		if summary := m.session.summary(); summary != "" {
			lines = append(lines, "", helpStyle.Render(summary))
		}
		lines = append(lines, "", helpStyle.Render(fmt.Sprintf("%s · vol %.0f%%", backendName(m.session.Backend), state.volume*100)))
	} else {
		status := "▶ PLAYING"
		if state.reconnecting {
			status = "RECONNECTING"
		} else if state.paused {
			status = "❚❚ PAUSED"
		}
		lines = append(lines, liveTitleStyle.Render(status))
		lines = append(lines, lipgloss.NewStyle().Bold(true).Render(
			ansi.Truncate(station.DisplayName(), contentWidth, "…"),
		))
		if state.track != "" {
			lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color("#F1FA8C")).Render("♪ "+state.track))
		}
		controls := fmt.Sprintf("%s · vol %.0f%%", state.backend, state.volume*100)
		if state.backend == "ffplay" {
			controls = state.backend
		}
		lines = append(lines, helpStyle.Render(controls))
		if description := station.Description(); description != "" {
			lines = append(lines, wrapText(description, contentWidth)...)
		}
		if m.favorites.Has(*station) {
			lines = append(lines, "★ Favorite")
		}
	}

	body := block(strings.Join(lines, "\n"), contentHeight-1, contentWidth)
	borderStyle := paneStyle
	titleStyle := paneTitleDimStyle
	if station != nil {
		borderStyle = livePaneStyle
		titleStyle = liveTitleStyle
	}
	return renderPane("Now Playing", body, contentWidth, contentHeight, borderStyle, titleStyle)
}

func renderPane(title, body string, contentWidth, contentHeight int, borderStyle, titleStyle lipgloss.Style) string {
	header := titleStyle.Render(ansi.Truncate(title, contentWidth, "…"))
	content := header
	if contentHeight > 1 {
		content += "\n" + body
	}
	return borderStyle.Width(contentWidth).Height(contentHeight).Render(content)
}

func block(s string, height, width int) string {
	if height <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > height {
		lines = lines[:height]
	}
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

func wrapText(s string, width int) []string {
	return strings.Split(ansi.Hardwrap(ansi.Wordwrap(s, width, ""), width, false), "\n")
}

func (m model) detailsContent() (width, visible int, lines []string) {
	s := m.detailsStation
	width = max(1, min(92, m.width)-2)
	visible = max(0, m.height-4)

	lastCheck := "unknown"
	switch s.LastCheckOK {
	case 1:
		lastCheck = "OK"
	case 0:
		lastCheck = "reported offline"
	}

	add := func(label, value string) {
		if value == "" {
			value = "—"
		}
		lines = append(lines, wrapText(label+": "+sanitizeText(value), width)...)
	}
	add("Name", s.DisplayName())
	add("Country", strings.TrimSpace(s.Country+" "+s.CountryCode))
	add("State", s.State)
	add("Language", s.Language)
	add("Tags", s.Tags)
	codec := sanitizeText(s.Codec)
	if s.Bitrate > 0 {
		bitrate := fmt.Sprintf("%d kbps", s.Bitrate)
		if codec == "" {
			codec = bitrate
		} else {
			codec += " · " + bitrate
		}
	}
	add("Codec", codec)
	add("Votes", fmt.Sprintf("%d", s.Votes))
	add("Clicks", fmt.Sprintf("%d", s.ClickCount))
	add("Last check", lastCheck)
	add("Stream URL", s.StreamURL())
	add("Homepage", s.Homepage)
	return width, visible, lines
}

func (m model) renderDetails() string {
	if m.height < 4 || m.width < 3 {
		return block("Station details · Esc to close", min(1, m.height), m.width)
	}
	width, visible, lines := m.detailsContent()
	offset := min(m.detailsOffset, max(0, len(lines)-visible))
	header := paneTitleStyle.Render("Station details")
	footer := m.detailsStatus
	if footer == "" {
		footer = "↑↓ scroll · c copy · u open · Esc close"
	}
	lines = append([]string{header}, lines[offset:min(len(lines), offset+visible)]...)
	lines = append(lines, helpStyle.Render(sanitizeText(footer)))
	return focusedPaneStyle.Width(width).Render(block(strings.Join(lines, "\n"), len(lines), width))
}

func backendName(backend string) string {
	if backend == "" {
		return "auto"
	}
	return backend
}

func (m model) helpText() string {
	if m.width > 0 && m.width < 132 {
		return "Tab panes · ↑↓ navigate · Enter play · f fav · r retry · d details · / search · q quit"
	}
	return "Tab panes · ↑↓ navigate · Enter play · f favorite · r retry · d details · c copy · u open · +/- volume · space pause · / search · p popular · l favorites · s stop · q quit"
}

func run() error {
	m := initialModel()
	defer m.cancelPending()
	defer m.player.Stop()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()

	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx), tea.WithoutSignalHandler())
	_, err := p.Run()
	if ctx.Err() != nil && errors.Is(err, tea.ErrProgramKilled) {
		return nil
	}
	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
