package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

const (
	userAgent      = "cli_radio_player/1.0"
	requestTimeout = 15 * time.Second
	serverTimeout  = 6 * time.Second
	maxBodyBytes   = 8 << 20
)

// all.api.radio-browser.info is the load-balanced endpoint recommended by the
// project; the rest are explicit fallbacks.
var servers = []string{
	"https://all.api.radio-browser.info",
	"https://de1.api.radio-browser.info",
	"https://nl1.api.radio-browser.info",
	"https://at1.api.radio-browser.info",
}

var httpClient = &http.Client{Timeout: requestTimeout}

type Station struct {
	StationUUID string `json:"stationuuid"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	URLResolved string `json:"url_resolved"`
	Homepage    string `json:"homepage"`
	Favicon     string `json:"favicon"`
	Tags        string `json:"tags"`
	Country     string `json:"country"`
	CountryCode string `json:"countrycode"`
	State       string `json:"state"`
	Language    string `json:"language"`
	Codec       string `json:"codec"`
	Bitrate     int    `json:"bitrate"`
	Votes       int    `json:"votes"`
	ClickCount  int    `json:"clickcount"`
	LastCheckOK int    `json:"lastcheckok"`
	HLS         int    `json:"hls"`
}

func (s Station) StreamURL() string {
	if strings.TrimSpace(s.URLResolved) != "" {
		return strings.TrimSpace(s.URLResolved)
	}
	return strings.TrimSpace(s.URL)
}

// DisplayName is safe to render in a terminal: upstream station names are
// community-edited and can contain control characters or ANSI escapes.
func (s Station) DisplayName() string {
	name := sanitizeText(s.Name)
	if name == "" {
		return "Unknown station"
	}
	return shorten(name, 120)
}

func (s Station) Description() string {
	parts := make([]string, 0, 4)
	if country := sanitizeText(s.Country); country != "" {
		parts = append(parts, country)
	}
	if tags := summarizeTags(s.Tags, 3); tags != "" {
		parts = append(parts, tags)
	}
	if s.Bitrate > 0 {
		parts = append(parts, fmt.Sprintf("%d kbps", s.Bitrate))
	}
	if codec := sanitizeText(s.Codec); codec != "" {
		parts = append(parts, codec)
	}
	return shorten(strings.Join(parts, " · "), 160)
}

func summarizeTags(raw string, max int) string {
	tags := make([]string, 0, max)
	for _, tag := range strings.Split(raw, ",") {
		tag = sanitizeText(tag)
		if tag == "" {
			continue
		}
		tags = append(tags, tag)
		if len(tags) == max {
			break
		}
	}
	return strings.Join(tags, ", ")
}

// sanitizeText strips ANSI escape sequences and control characters, then
// collapses runs of whitespace so values cannot break the TUI layout.
func sanitizeText(s string) string {
	s = ansi.Strip(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteRune(' ')
		case unicode.IsControl(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func shorten(s string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(s, width, "…")
}

func fetchJSON(ctx context.Context, path string, dest interface{}) error {
	if ctx == nil {
		ctx = context.Background()
	}

	var lastErr error
	for _, base := range servers {
		if err := ctx.Err(); err != nil {
			return err
		}
		attemptCtx, cancel := context.WithTimeout(ctx, serverTimeout)
		err := fetchFrom(attemptCtx, base, path, dest)
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if lastErr == nil {
		lastErr = errors.New("no servers configured")
	}
	return fmt.Errorf("all servers failed: %w", lastErr)
}

func fetchFrom(ctx context.Context, base, path string, dest interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Drain a little so the connection can be reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return fmt.Errorf("status %d from %s", resp.StatusCode, base)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxBodyBytes {
		return fmt.Errorf("response from %s exceeds %d bytes", base, maxBodyBytes)
	}
	if err := json.Unmarshal(body, dest); err != nil {
		return fmt.Errorf("decode response from %s: %w", base, err)
	}
	return nil
}

// searchFilters maps short prefixes to Radio Browser search parameters.
// Anything without a prefix is treated as part of the station name.
var searchFilters = map[string]string{
	"name":     "name",
	"tag":      "tag",
	"country":  "country",
	"cc":       "countrycode",
	"codec":    "codec",
	"language": "language",
	"lang":     "language",
}

// applySearchQuery fills in q from a query such as
// `jazz tag:smooth country:de`. It returns the portion used as the name.
func applySearchQuery(q url.Values, query string) string {
	var nameWords []string
	for _, word := range strings.Fields(query) {
		key, value, found := strings.Cut(word, ":")
		if !found || value == "" {
			nameWords = append(nameWords, word)
			continue
		}
		param, ok := searchFilters[strings.ToLower(key)]
		if !ok {
			nameWords = append(nameWords, word)
			continue
		}
		if param == "name" {
			nameWords = append(nameWords, value)
		} else {
			q.Set(param, value)
		}
	}
	name := strings.Join(nameWords, " ")
	if name != "" {
		q.Set("name", name)
	}
	return name
}

func SearchStations(ctx context.Context, query string, limit int) ([]Station, error) {
	if limit <= 0 {
		limit = 50
	}
	q := url.Values{}
	applySearchQuery(q, query)
	q.Set("limit", fmt.Sprintf("%d", limit))
	q.Set("hidebroken", "true")
	q.Set("order", "votes")
	q.Set("reverse", "true")

	var stations []Station
	err := fetchJSON(ctx, "/json/stations/search?"+q.Encode(), &stations)
	return stations, err
}

var topCache = struct {
	sync.Mutex
	entries map[int]topCacheEntry
}{entries: make(map[int]topCacheEntry)}

type topCacheEntry struct {
	stations []Station
	at       time.Time
}

const topCacheTTL = 5 * time.Minute

func resetTopCache() {
	topCache.Lock()
	defer topCache.Unlock()
	topCache.entries = make(map[int]topCacheEntry)
}

func TopStations(ctx context.Context, limit int) ([]Station, error) {
	if limit <= 0 {
		limit = 30
	}

	topCache.Lock()
	if entry, ok := topCache.entries[limit]; ok && time.Since(entry.at) < topCacheTTL {
		stations := append([]Station(nil), entry.stations...)
		topCache.Unlock()
		return stations, nil
	}
	topCache.Unlock()

	path := fmt.Sprintf("/json/stations/topvote/%d?hidebroken=true", limit)
	var stations []Station
	if err := fetchJSON(ctx, path, &stations); err != nil {
		return nil, err
	}

	topCache.Lock()
	topCache.entries[limit] = topCacheEntry{
		stations: append([]Station(nil), stations...),
		at:       time.Now(),
	}
	topCache.Unlock()

	return stations, nil
}

func ClickStation(uuid string) {
	if uuid == "" {
		return
	}
	// Fire and forget: reporting a click must never affect playback.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		for _, base := range servers {
			if ctx.Err() != nil {
				return
			}
			attemptCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, base+"/json/url/"+url.PathEscape(uuid), nil)
			if err != nil {
				cancel()
				continue
			}
			req.Header.Set("User-Agent", userAgent)

			resp, err := httpClient.Do(req)
			if err != nil {
				cancel()
				continue
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
			resp.Body.Close()
			cancel()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
	}()
}
