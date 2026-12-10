package main

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxStderrBytes = 8 << 10
	defaultRetries = 2
	defaultBackoff = 1500 * time.Millisecond
)

type PlaybackKind int

const (
	PlaybackEnded PlaybackKind = iota
	PlaybackRetrying
	PlaybackFailed
	PlaybackRestarted
)

// PlaybackEvent is emitted when a stream fails, ends, or enters a retry.
// Intentional stops are not reported.
type PlaybackEvent struct {
	Kind       PlaybackKind
	Station    Station
	Err        error
	Generation uint64
	Attempt    int
}

// MetadataEvent carries an ICY track title received over mpv's IPC socket.
type MetadataEvent struct {
	Station    Station
	Generation uint64
	Track      string
}

type playback struct {
	station     Station
	backend     string
	backendPath string
	generation  uint64
	stopCh      chan struct{}
	retriesLeft int
	retryDelay  time.Duration
	attempts    int
	attempt     *playbackAttempt
}

type playbackAttempt struct {
	cmd       *exec.Cmd
	cancel    context.CancelFunc
	done      chan struct{}
	socketDir string
	ipc       *ipcClient
	track     string
}

func (pb *playback) wait(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-pb.stopCh:
		return false
	case <-timer.C:
		return true
	}
}

type Player struct {
	mu         sync.Mutex
	active     *playback
	generation uint64
	events     chan PlaybackEvent
	metadata   chan MetadataEvent

	// maxRetries is the number of automatic reconnects after the first
	// attempt. retryDelay is multiplied by the attempt number.
	maxRetries int
	retryDelay time.Duration
	volume     float64
	paused     bool
}

func NewPlayer() *Player {
	return &Player{
		events:     make(chan PlaybackEvent, 8),
		metadata:   make(chan MetadataEvent, 8),
		maxRetries: defaultRetries,
		retryDelay: defaultBackoff,
		volume:     1,
	}
}

// Events delivers playback-end notifications. The channel is never closed.
func (p *Player) Events() <-chan PlaybackEvent { return p.events }

// Metadata delivers ICY track titles from mpv. The channel is never closed.
func (p *Player) Metadata() <-chan MetadataEvent { return p.metadata }

func (p *Player) SetRetryPolicy(maxRetries int, delay time.Duration) {
	if maxRetries < 0 {
		maxRetries = 0
	}
	if delay < 0 {
		delay = 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxRetries = maxRetries
	p.retryDelay = delay
}

func (p *Player) Play(s Station) error {
	stream, err := checkHTTPURL(s.StreamURL())
	if err != nil {
		return fmt.Errorf("invalid stream URL: %w", err)
	}

	pb := &playback{station: s, stopCh: make(chan struct{})}
	if path, err := exec.LookPath("mpv"); err == nil {
		pb.backend, pb.backendPath = "mpv", path
	} else if path, err := exec.LookPath("ffplay"); err == nil {
		pb.backend, pb.backendPath = "ffplay", path
	} else {
		return fmt.Errorf("neither mpv nor ffplay found in PATH")
	}

	stderr := &limitedBuffer{}
	p.mu.Lock()
	pb.generation = p.generation + 1
	pb.retriesLeft = p.maxRetries
	pb.retryDelay = p.retryDelay
	attempt, err := p.startLocked(pb, stream, stderr, false)
	if err != nil {
		p.mu.Unlock()
		return err
	}
	previous := p.stopLocked()
	p.generation = pb.generation
	p.active = pb
	p.paused = false
	p.mu.Unlock()

	go p.reap(pb, attempt, stream, stderr)
	if previous != nil {
		<-previous.done
	}
	ClickStation(s.StationUUID)
	return nil
}

// startLocked publishes the process under the same lock that serializes Stop
// and reconnects. The reaper owns Wait and cleans up the attempt.
func (p *Player) startLocked(pb *playback, stream string, stderr *limitedBuffer, paused bool) (*playbackAttempt, error) {
	attempt := &playbackAttempt{done: make(chan struct{})}
	var args []string
	var socket string
	if pb.backend == "mpv" {
		dir, err := os.MkdirTemp("", "cli_radio_player-")
		if err != nil {
			return nil, fmt.Errorf("create mpv socket directory: %w", err)
		}
		attempt.socketDir = dir
		socket = filepath.Join(dir, "mpv.sock")
		pauseFlag := "--pause=no"
		if paused {
			pauseFlag = "--pause=yes"
		}
		args = []string{
			"--no-video",
			"--force-window=no",
			"--quiet",
			"--network-timeout=15",
			fmt.Sprintf("--volume=%.0f", p.volume*100),
			pauseFlag,
			"--input-ipc-server=" + socket,
			"--", stream,
		}
	} else {
		args = []string{"-nodisp", "-vn", "-autoexit", "-nostats", "-loglevel", "error", "-rw_timeout", "15000000", "-i", stream}
	}

	attempt.cmd = exec.Command(pb.backendPath, args...)
	// Bound Wait if a descendant inherits the stderr pipe.
	attempt.cmd.WaitDelay = 750 * time.Millisecond
	attempt.cmd.Stderr = stderr
	if err := attempt.cmd.Start(); err != nil {
		if attempt.socketDir != "" {
			_ = os.RemoveAll(attempt.socketDir)
		}
		return nil, fmt.Errorf("start %s: %w", pb.backend, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	attempt.cancel = cancel
	pb.attempts++
	pb.attempt = attempt
	if socket != "" {
		go p.watchIPC(ctx, pb, attempt, socket)
	}
	return attempt, nil
}

func (p *Player) reap(pb *playback, attempt *playbackAttempt, stream string, stderr *limitedBuffer) {
	for {
		err := attempt.cmd.Wait()
		attempt.cancel()
		// ffplay can exit successfully after reporting an input failure.
		if err == nil && pb.backend == "ffplay" && stderr.String() != "" {
			err = fmt.Errorf("ffplay reported an error")
		}

		p.mu.Lock()
		attempt.ipc.close()
		if attempt.socketDir != "" {
			_ = os.RemoveAll(attempt.socketDir)
		}
		close(attempt.done)
		pb.attempt = nil
		if p.active != pb {
			p.mu.Unlock()
			return
		}

		if pb.retriesLeft == 0 {
			p.finishLocked(pb, err, stderr)
			p.mu.Unlock()
			return
		}
		pb.retriesLeft--
		p.emitPlayback(PlaybackEvent{
			Kind: PlaybackRetrying, Station: pb.station, Generation: pb.generation,
			Attempt: pb.attempts, Err: err,
		})
		delay := pb.retryDelay * time.Duration(pb.attempts)
		p.mu.Unlock()

		if !pb.wait(delay) {
			return
		}
		p.mu.Lock()
		if p.active != pb {
			p.mu.Unlock()
			return
		}
		stderr.Reset()
		var startErr error
		attempt, startErr = p.startLocked(pb, stream, stderr, p.paused)
		if startErr != nil {
			p.finishLocked(pb, fmt.Errorf("reconnect failed: %w", startErr), stderr)
			p.mu.Unlock()
			return
		}
		p.emitPlayback(PlaybackEvent{
			Kind: PlaybackRestarted, Station: pb.station, Generation: pb.generation, Attempt: pb.attempts,
		})
		p.mu.Unlock()
	}
}

func (p *Player) emitPlayback(event PlaybackEvent) {
	select {
	case p.events <- event:
		return
	default:
	}
	// Keep the newest notification when the UI falls behind.
	select {
	case <-p.events:
	default:
	}
	p.events <- event
}

func (p *Player) finishLocked(pb *playback, err error, stderr *limitedBuffer) {
	kind := PlaybackEnded
	if err != nil {
		kind = PlaybackFailed
		if detail := sanitizeText(stderr.String()); detail != "" {
			err = fmt.Errorf("%w: %s", err, shorten(detail, 300))
		}
	}
	p.active = nil
	p.paused = false
	p.emitPlayback(PlaybackEvent{
		Kind: kind, Station: pb.station, Err: err, Generation: pb.generation, Attempt: pb.attempts,
	})
}

func (p *Player) Stop() {
	p.mu.Lock()
	p.generation++
	attempt := p.stopLocked()
	p.mu.Unlock()
	if attempt != nil {
		<-attempt.done
	}
}

// stopLocked prevents a stopped session from launching another attempt.
func (p *Player) stopLocked() *playbackAttempt {
	pb := p.active
	p.active = nil
	p.paused = false
	if pb == nil {
		return nil
	}
	close(pb.stopCh)
	attempt := pb.attempt
	if attempt != nil {
		attempt.cancel()
		_ = attempt.cmd.Process.Kill()
	}
	return attempt
}

func (p *Player) SetVolume(v float64) error {
	if math.IsNaN(v) {
		return fmt.Errorf("invalid volume")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	v = min(1, max(0, v))
	if pb := p.active; pb != nil {
		if pb.backend != "mpv" {
			return fmt.Errorf("volume control requires mpv")
		}
		if attempt := pb.attempt; attempt != nil && attempt.ipc != nil {
			if err := attempt.ipc.send([]any{"set_property", "volume", v * 100}); err != nil {
				return err
			}
		}
	}
	p.volume = v
	return nil
}

func (p *Player) SetPaused(paused bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pb := p.active
	if pb == nil {
		return nil
	}
	if pb.backend != "mpv" {
		return fmt.Errorf("pause requires mpv")
	}
	if attempt := pb.attempt; attempt != nil && attempt.ipc != nil {
		if err := attempt.ipc.send([]any{"set_property", "pause", paused}); err != nil {
			return err
		}
	}
	p.paused = paused
	return nil
}

type playbackState struct {
	station      *Station
	backend      string
	track        string
	volume       float64
	paused       bool
	reconnecting bool
}

func (p *Player) state() playbackState {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := playbackState{volume: p.volume, paused: p.paused}
	if pb := p.active; pb != nil {
		station := pb.station
		state.station = &station
		state.backend = pb.backend
		state.reconnecting = pb.attempt == nil
		if pb.attempt != nil {
			state.track = pb.attempt.track
		}
	}
	return state
}

func (p *Player) Volume() float64   { return p.state().volume }
func (p *Player) Paused() bool      { return p.state().paused }
func (p *Player) Backend() string   { return p.state().backend }
func (p *Player) Current() *Station { return p.state().station }
func (p *Player) IsPlaying() bool   { return p.Current() != nil }

func (p *Player) Generation() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.generation
}

// limitedBuffer keeps the first maxStderrBytes written to it. It is written
// from exec's output-copying goroutine and read after Wait returns.
type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	if remaining := maxStderrBytes - b.buf.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = b.buf.Write(p)
	}
	return n, nil
}

func (b *limitedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(b.buf.String())
}
