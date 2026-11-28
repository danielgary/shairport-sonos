// Package stream serves a bounded, generation-specific live audio stream.
package stream

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

var (
	ErrRetired         = errors.New("stream generation retired")
	ErrSlowConsumer    = errors.New("HTTP consumer exceeded retained audio window")
	ErrRestartRequired = errors.New("audio header no longer retained; fresh generation required")
	ErrDisconnected    = errors.New("HTTP reader disconnected while encoded audio continues")
)

type Stats struct {
	RetainedBytes  int    `json:"retained_bytes"`
	UnreadBytes    int    `json:"unread_bytes"`
	HighWaterBytes int    `json:"high_water_bytes"`
	ProducedBytes  uint64 `json:"produced_bytes"`
	HTTPBytes      uint64 `json:"http_bytes"`
	Clients        int    `json:"clients"`
	Reconnects     uint64 `json:"reconnects"`
	Overruns       uint64 `json:"overruns"`
	Disconnections uint64 `json:"disconnections"`
}

type Server struct {
	mu          sync.Mutex
	generations map[string]*Generation
}

func NewServer() *Server { return &Server{generations: make(map[string]*Generation)} }

type Generation struct {
	mu                 sync.Mutex
	server             *Server
	path               string
	buf                []byte
	start, end         uint64
	changed            chan struct{}
	errors             chan error
	closed             bool
	err                error
	writeTimeout       time.Duration
	clients            map[uint64]uint64
	nextClient         uint64
	disconnectAt       time.Time
	disconnectEnd      uint64
	disconnectReported bool
	disconnectTimer    *time.Timer
	stats              Stats
}

func (s *Server) NewGeneration(capacityBytes int, writeTimeout time.Duration) (*Generation, error) {
	if capacityBytes < 1 || writeTimeout <= 0 {
		return nil, errors.New("positive stream capacity and write timeout required")
	}
	var token [24]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	g := &Generation{server: s, path: "/stream/" + hex.EncodeToString(token[:]) + ".flac", buf: make([]byte, capacityBytes), changed: make(chan struct{}), errors: make(chan error, 1), writeTimeout: writeTimeout, clients: make(map[uint64]uint64)}
	s.mu.Lock()
	s.generations[g.path] = g
	s.mu.Unlock()
	return g, nil
}
func (g *Generation) Path() string         { return g.path }
func (g *Generation) Errors() <-chan error { return g.errors }
func (g *Generation) signal()              { close(g.changed); g.changed = make(chan struct{}) }
func (g *Generation) report(err error) {
	select {
	case g.errors <- err:
	default:
	}
}
func (g *Generation) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		if g.err != nil {
			return 0, g.err
		}
		return 0, io.ErrClosedPipe
	}
	newEnd := g.end + uint64(len(p))
	newStart := g.start
	if newEnd-newStart > uint64(len(g.buf)) {
		newStart = newEnd - uint64(len(g.buf))
	}
	for _, cursor := range g.clients {
		if cursor < newStart {
			g.stats.Overruns++
			g.report(ErrSlowConsumer)
			return 0, ErrSlowConsumer
		}
	}
	// Before the first reader, losing byte zero makes this audio undecodable.
	if g.nextClient == 0 && newStart != 0 {
		g.stats.Overruns++
		g.report(ErrRestartRequired)
		return 0, ErrRestartRequired
	}
	// Copy at most two contiguous slices. If no reader is attached, a write
	// larger than the ring retains its final capacity bytes.
	retained := p
	writeAt := g.end
	if len(retained) > len(g.buf) {
		writeAt += uint64(len(retained) - len(g.buf))
		retained = retained[len(retained)-len(g.buf):]
	}
	position := int(writeAt % uint64(len(g.buf)))
	n := copy(g.buf[position:], retained)
	copy(g.buf, retained[n:])
	g.start, g.end = newStart, newEnd
	g.stats.ProducedBytes = newEnd
	g.stats.RetainedBytes = int(newEnd - newStart)
	if g.stats.RetainedBytes > g.stats.HighWaterBytes {
		g.stats.HighWaterBytes = g.stats.RetainedBytes
	}
	g.signal()
	g.checkDisconnectedLocked()
	return len(p), nil
}

// A reader can reconnect during the grace period without forcing a reset.
// No audio progress means idle, which does not trigger automatic recovery.
func (g *Generation) checkDisconnectedLocked() {
	if !g.closed && len(g.clients) == 0 && !g.disconnectAt.IsZero() && !g.disconnectReported && g.end > g.disconnectEnd && time.Since(g.disconnectAt) >= g.writeTimeout {
		g.disconnectReported = true
		g.report(ErrDisconnected)
	}
}

// Close(nil) drains retained data to an existing reader. Close(error) immediately
// retires active readers. Both remove this generation from future requests.
func (g *Generation) Close(err error) {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed, g.err = true, err
	if g.disconnectTimer != nil {
		g.disconnectTimer.Stop()
	}
	g.signal()
	g.mu.Unlock()
	g.server.mu.Lock()
	delete(g.server.generations, g.path)
	g.server.mu.Unlock()
}
func (g *Generation) Snapshot() Stats {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.stats
	s.Clients = len(g.clients)
	if g.nextClient == 0 {
		s.UnreadBytes = int(g.end - g.start)
	}
	for _, cursor := range g.clients {
		if pending := int(g.end - cursor); pending > s.UnreadBytes {
			s.UnreadBytes = pending
		}
	}
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	g := s.generations[r.URL.Path]
	s.mu.Unlock()
	if g == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", 405)
		return
	}
	w.Header().Set("Content-Type", "audio/flac")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Accept-Ranges", "none")
	// A zero-offset range is safely ignored and returns the full representation.
	// Nonzero ranges cannot be served as an independently decodable audio stream.
	if v := r.Header.Get("Range"); v != "" && v != "bytes=0-" {
		http.Error(w, "seeking is not supported", 416)
		return
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(200)
		return
	}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		http.Error(w, "generation retired", 410)
		return
	}
	if g.start != 0 {
		g.report(ErrRestartRequired)
		g.mu.Unlock()
		http.Error(w, "fresh stream generation required", 409)
		return
	}
	// One active renderer request prevents probes from multiplying memory and
	// makes the slowest-client policy deterministic.
	if len(g.clients) != 0 {
		g.mu.Unlock()
		http.Error(w, "stream already has a reader", 409)
		return
	}
	g.nextClient++
	id := g.nextClient
	if g.disconnectTimer != nil {
		g.disconnectTimer.Stop()
	}
	g.disconnectAt = time.Time{}
	g.disconnectReported = false
	if id > 1 {
		g.stats.Reconnects++
	}
	g.clients[id] = 0
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.clients, id)
		if g.closed {
			return
		}
		g.stats.Disconnections++
		g.disconnectAt = time.Now()
		g.disconnectEnd = g.end
		g.disconnectReported = false
		g.disconnectTimer = time.AfterFunc(g.writeTimeout, func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.nextClient == id {
				g.checkDisconnectedLocked()
			}
		})
	}()
	rc := http.NewResponseController(w)
	var cursor uint64
	chunk := make([]byte, 32*1024)
	for {
		g.mu.Lock()
		if g.closed && g.err != nil {
			g.mu.Unlock()
			panic(http.ErrAbortHandler)
		}
		if cursor < g.start {
			g.report(ErrSlowConsumer)
			g.mu.Unlock()
			panic(http.ErrAbortHandler)
		}
		n := int(g.end - cursor)
		if n > len(chunk) {
			n = len(chunk)
		}
		position := int(cursor % uint64(len(g.buf)))
		first := copy(chunk[:n], g.buf[position:])
		copy(chunk[first:n], g.buf[:n-first])
		closed, changed := g.closed, g.changed
		g.mu.Unlock()
		if n == 0 {
			if closed {
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-changed:
				continue
			}
		}
		_ = rc.SetWriteDeadline(time.Now().Add(g.writeTimeout))
		written, err := w.Write(chunk[:n])
		if err == nil && written != n {
			err = io.ErrShortWrite
		}
		if err == nil {
			err = rc.Flush()
			if errors.Is(err, http.ErrNotSupported) {
				err = nil
			}
		}
		if err != nil {
			// Sonos may close an initial probe while Write or Flush is in
			// progress. Treat that like request cancellation: release this
			// reader and let the deferred disconnect timer permit a reconnect.
			// A socket deadline still identifies a slow consumer immediately.
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				g.report(err)
			}
			return
		}
		cursor += uint64(written)
		g.mu.Lock()
		g.clients[id] = cursor
		g.stats.HTTPBytes += uint64(written)
		g.mu.Unlock()
	}
}
