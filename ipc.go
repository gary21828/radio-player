package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ipcClient is a thin, concurrency-safe JSON-lines client for mpv's IPC
// socket. Replies are intentionally ignored; property-change events are
// handled by the reader that owns the connection.
type ipcClient struct {
	conn   net.Conn
	mu     sync.Mutex
	closed atomic.Bool
}

func newIPCClient(conn net.Conn) *ipcClient {
	return &ipcClient{conn: conn}
}

func (c *ipcClient) send(command interface{}) error {
	if c == nil || c.conn == nil {
		return fmt.Errorf("mpv IPC is not connected")
	}
	data, err := json.Marshal(map[string]interface{}{"command": command})
	if err != nil {
		return err
	}
	data = append(data, '\n')

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed.Load() {
		return fmt.Errorf("mpv IPC is closed")
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
		return err
	}
	if _, err := c.conn.Write(data); err != nil {
		return err
	}
	return c.conn.SetWriteDeadline(time.Time{})
}

func (c *ipcClient) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed.Swap(true) {
		return
	}
	_ = c.conn.Close()
}

type mpvEvent struct {
	Event string          `json:"event"`
	Name  string          `json:"name"`
	Data  json.RawMessage `json:"data"`
}

// parseMPVLine handles metadata updates, including clearing a stale title.
func parseMPVLine(line string) (track string, ok bool) {
	var ev mpvEvent
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		return "", false
	}
	if ev.Event != "property-change" || ev.Name != "metadata" {
		return "", false
	}
	return shorten(sanitizeText(metadataTitle(ev.Data)), 160), true
}

func (p *Player) watchIPC(ctx context.Context, pb *playback, attempt *playbackAttempt, path string) {
	connectCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	dialer := net.Dialer{Timeout: 200 * time.Millisecond}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	var conn net.Conn
	for {
		var err error
		conn, err = dialer.DialContext(connectCtx, "unix", path)
		if err == nil {
			break
		}
		select {
		case <-connectCtx.Done():
			return
		case <-ticker.C:
		}
	}
	ticker.Stop()
	cancel()

	client := newIPCClient(conn)
	defer client.close()

	p.mu.Lock()
	if p.active != pb || pb.attempt != attempt || ctx.Err() != nil {
		p.mu.Unlock()
		return
	}
	// Apply changes requested while the socket was coming up before exposing
	// the connection to playback controls.
	for _, command := range [][]any{
		{"set_property", "volume", p.volume * 100},
		{"set_property", "pause", p.paused},
		{"observe_property", 1, "metadata"},
	} {
		if err := client.send(command); err != nil {
			p.mu.Unlock()
			return
		}
	}
	attempt.ipc = client
	p.mu.Unlock()

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4<<10), 256<<10)
	for scanner.Scan() {
		track, ok := parseMPVLine(scanner.Text())
		if !ok {
			continue
		}
		p.mu.Lock()
		if p.active == pb && pb.attempt == attempt && attempt.track != track {
			attempt.track = track
			select {
			case p.metadata <- MetadataEvent{Station: pb.station, Generation: pb.generation, Track: track}:
			default: // A queued notification already causes the UI to read the latest track.
			}
		}
		p.mu.Unlock()
	}

	p.mu.Lock()
	if attempt.ipc == client {
		attempt.ipc = nil
	}
	p.mu.Unlock()
}

func metadataTitle(data json.RawMessage) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return ""
	}
	titles := make(map[string]string, len(fields))
	for key, raw := range fields {
		var value string
		if err := json.Unmarshal(raw, &value); err == nil {
			titles[strings.ToLower(key)] = strings.TrimSpace(value)
		}
	}
	if title := titles["icy-title"]; title != "" {
		return title
	}
	return titles["title"]
}
