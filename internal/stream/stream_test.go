package stream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"

	"sync"
	"syscall"
	"testing"
	"time"
)

func generation(t *testing.T, capacity int) (*Server, *Generation) {
	t.Helper()
	s := NewServer()
	g, err := s.NewGeneration(capacity, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close(ErrRetired) })
	return s, g
}
func TestHTTPHeadersAndRetirement(t *testing.T) {
	s, g := generation(t, 1024)
	for _, tc := range []struct {
		method, ranges string
		code           int
	}{{"HEAD", "", 200}, {"POST", "", 405}, {"GET", "bytes=20-", 416}, {"HEAD", "bytes=0-", 200}} {
		r := httptest.NewRequest(tc.method, g.Path(), nil)
		r.Header.Set("Range", tc.ranges)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("%s %s: %d", tc.method, tc.ranges, w.Code)
		}
		if tc.method == "HEAD" && w.Header().Get("Accept-Ranges") != "none" {
			t.Fatal("claimed range support")
		}
	}
	if g.Snapshot().Clients != 0 {
		t.Fatal("probe consumed client slot")
	}
	g.Close(ErrRetired)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", g.Path(), nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	g2, err := s.NewGeneration(1024, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer g2.Close(nil)
	if g.Path() == g2.Path() {
		t.Fatal("reused path")
	}
}

func TestInitialOverflowIsExplicit(t *testing.T) {
	_, g := generation(t, 8)
	if _, err := g.Write(make([]byte, 9)); !errors.Is(err, ErrRestartRequired) {
		t.Fatal(err)
	}
	if g.Snapshot().RetainedBytes != 0 {
		t.Fatal("partial mutation on overflow")
	}
	select {
	case err := <-g.Errors():
		if !errors.Is(err, ErrRestartRequired) {
			t.Fatal(err)
		}
	default:
		t.Fatal("missing error event")
	}
}
func TestContinuousPrimaryEvictsWithoutGrowing(t *testing.T) {
	s, g := generation(t, 1024)
	ts := httptest.NewServer(s)
	defer ts.Close()
	initial := bytes.Repeat([]byte{1}, 512)
	if _, err := g.Write(initial); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(ts.URL + g.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Length") != "" {
		t.Fatal("live stream claims finite length")
	}
	buf := make([]byte, 512)
	const transfers = 1000
	for i := 0; i < transfers; i++ {
		if _, err = io.ReadFull(resp.Body, buf); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buf, bytes.Repeat([]byte{byte(i + 1)}, 512)) {
			t.Fatal("stream discontinuity")
		}
		want := uint64((i + 1) * 512)
		deadline := time.Now().Add(time.Second)
		for g.Snapshot().HTTPBytes < want && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if i < transfers-1 {
			if _, err = g.Write(bytes.Repeat([]byte{byte(i + 2)}, 512)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if st := g.Snapshot(); st.RetainedBytes != 1024 || st.HighWaterBytes != 1024 {
		t.Fatalf("%+v", st)
	}
	resp.Body.Close()
	deadline := time.Now().Add(time.Second)
	for g.Snapshot().Clients != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	resp, err = http.Get(ts.URL + g.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("late reconnect returned %d", resp.StatusCode)
	}
	select {
	case err := <-g.Errors():
		if !errors.Is(err, ErrRestartRequired) {
			t.Fatal(err)
		}
	default:
		t.Fatal("missing reconnect error")
	}
}

func TestHTTPWriteDeadlineReleasesBlockedSocket(t *testing.T) {
	s := NewServer()
	g, err := s.NewGeneration(8*1024*1024, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close(ErrRetired)
	if _, err = g.Write(make([]byte, 8*1024*1024)); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	defer ts.Close()
	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err = tcp.SetReadBuffer(1024); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = io.WriteString(conn, "GET "+g.Path()+" HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// A peer that never reads must not retain a handler forever.
	select {
	case err = <-g.Errors():
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			t.Fatalf("expected socket timeout, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("HTTP write deadline did not terminate blocked socket")
	}
}
func TestReconnectBeforeEvictionRestartsAtHeader(t *testing.T) {
	s, g := generation(t, 1024)
	ts := httptest.NewServer(s)
	defer ts.Close()
	p := []byte("fLaC-test-header-and-frame")
	g.Write(p)
	for i := 0; i < 2; i++ {
		resp, err := http.Get(ts.URL + g.Path())
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(p))
		_, err = io.ReadFull(resp.Body, buf)
		resp.Body.Close()
		if err != nil || !bytes.Equal(buf, p) {
			t.Fatalf("%q %v", buf, err)
		}
		deadline := time.Now().Add(time.Second)
		for g.Snapshot().Clients != 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	if g.Snapshot().Reconnects != 1 {
		t.Fatal("missing reconnect count")
	}
}

type blockedWriter struct {
	header           http.Header
	once             sync.Once
	entered, release chan struct{}
}

func (w *blockedWriter) Header() http.Header { return w.header }
func (w *blockedWriter) WriteHeader(int)     {}
func (w *blockedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}
func TestSlowConsumerFailsWithoutGrowing(t *testing.T) {
	s, g := generation(t, 16)
	g.Write(make([]byte, 16))
	w := &blockedWriter{header: make(http.Header), entered: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); s.ServeHTTP(w, httptest.NewRequest("GET", g.Path(), nil).WithContext(ctx)) }()
	<-w.entered
	if _, err := g.Write([]byte{1}); !errors.Is(err, ErrSlowConsumer) {
		t.Fatal(err)
	}
	if g.Snapshot().RetainedBytes != 16 {
		t.Fatal("grew buffer")
	}
	cancel()
	close(w.release)
	<-done
}
func TestResetAbortsOldRequest(t *testing.T) {
	s, g := generation(t, 1024)
	ts := httptest.NewServer(s)
	defer ts.Close()
	g.Write([]byte("fLaC"))
	resp, err := http.Get(ts.URL + g.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 4)
	if _, err = io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}
	g.Close(ErrRetired)
	if _, err = resp.Body.Read(buf); err == nil {
		t.Fatal("retired request kept running")
	}
	if _, err = g.Write(buf); !errors.Is(err, ErrRetired) {
		t.Fatal(err)
	}
}

func attachReader(t *testing.T, s *Server, g *Generation) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if v := recover(); v != nil && v != http.ErrAbortHandler {
				panic(v)
			}
		}()
		s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", g.Path(), nil).WithContext(ctx))
	}()
	deadline := time.Now().Add(time.Second)
	for g.Snapshot().Clients == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if g.Snapshot().Clients != 1 {
		cancel()
		t.Fatal("reader failed to attach")
	}
	return cancel, done
}

func TestDisconnectedReaderGraceAndRecovery(t *testing.T) {
	s := NewServer()
	g, err := s.NewGeneration(1024, 80*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close(ErrRetired)
	g.Write([]byte("fLaC"))
	cancel, done := attachReader(t, s, g)
	cancel()
	<-done
	g.Write([]byte("frame"))
	select {
	case err := <-g.Errors():
		t.Fatalf("did not allow reconnect grace: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	select {
	case err := <-g.Errors():
		if !errors.Is(err, ErrDisconnected) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("lost disconnected-reader recovery event")
	}
	g.Write([]byte("more"))
	select {
	case err := <-g.Errors():
		t.Fatalf("duplicate disconnect event: %v", err)
	default:
	}
}

func TestQuickReconnectCancelsDisconnectTimer(t *testing.T) {
	s := NewServer()
	g, err := s.NewGeneration(1024, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close(ErrRetired)
	g.Write([]byte("fLaC"))
	cancel, done := attachReader(t, s, g)
	cancel()
	<-done
	g.Write([]byte("frame"))
	cancel, done = attachReader(t, s, g)
	defer func() { cancel(); <-done }()
	select {
	case err := <-g.Errors():
		t.Fatalf("quick reconnect triggered recovery: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	if g.Snapshot().Reconnects != 1 {
		t.Fatal("reconnect missing")
	}
}

func TestIdleDisconnectAndRetiredTimer(t *testing.T) {
	s := NewServer()
	g, err := s.NewGeneration(1024, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close(ErrRetired)
	g.Write([]byte("fLaC"))
	cancel, done := attachReader(t, s, g)
	cancel()
	<-done
	select {
	case err := <-g.Errors():
		t.Fatalf("idle disconnect triggered recovery: %v", err)
	case <-time.After(80 * time.Millisecond):
	}
	// New production after an idle grace period must still expose the lost reader.
	g.Write([]byte("resumed frame"))
	select {
	case err := <-g.Errors():
		if !errors.Is(err, ErrDisconnected) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("lost deferred disconnect event")
	}
	cancel, done = attachReader(t, s, g)
	cancel()
	<-done
	g.Write([]byte("another frame"))
	g.Close(ErrRetired)
	select {
	case err := <-g.Errors():
		t.Fatalf("retired timer raised error: %v", err)
	case <-time.After(80 * time.Millisecond):
	}
}

type disconnectWriter struct {
	*httptest.ResponseRecorder
	err     error
	onFlush bool
}

func (w *disconnectWriter) Write(p []byte) (int, error) {
	if !w.onFlush {
		return 0, w.err
	}
	return w.ResponseRecorder.Write(p)
}
func (w *disconnectWriter) FlushError() error { return w.err }

func TestProbeSocketFailureAllowsReconnect(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		flush bool
	}{
		{"write_broken_pipe", syscall.EPIPE, false},
		{"write_reset", syscall.ECONNRESET, false},
		{"flush_broken_pipe", syscall.EPIPE, true},
		{"flush_reset", syscall.ECONNRESET, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServer()
			g, err := s.NewGeneration(1024, 80*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			defer g.Close(ErrRetired)
			header := []byte("fLaC-test-header-and-frame")
			g.Write(header)
			w := &disconnectWriter{httptest.NewRecorder(), &net.OpError{Op: "write", Net: "tcp", Err: tc.err}, tc.flush}
			s.ServeHTTP(w, httptest.NewRequest("GET", g.Path(), nil))
			if g.Snapshot().Clients != 0 {
				t.Fatal("failed probe retained reader slot")
			}
			select {
			case err := <-g.Errors():
				t.Fatalf("probe prematurely triggered recovery: %v", err)
			default:
			}
			g.Write([]byte("next-frame"))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reconnected := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				s.ServeHTTP(reconnected, httptest.NewRequest("GET", g.Path(), nil).WithContext(ctx))
			}()
			deadline := time.Now().Add(time.Second)
			for g.Snapshot().Clients != 1 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if g.Snapshot().Clients != 1 {
				t.Fatal("reconnect did not attach")
			}
			second := httptest.NewRecorder()
			s.ServeHTTP(second, httptest.NewRequest("GET", g.Path(), nil))
			if second.Code != http.StatusConflict {
				t.Fatalf("concurrent reader accepted: %d", second.Code)
			}
			select {
			case err := <-g.Errors():
				t.Fatalf("reconnect triggered recovery: %v", err)
			case <-time.After(120 * time.Millisecond):
			}
			cancel()
			<-done
			if !bytes.Equal(reconnected.Body.Bytes(), append(header, []byte("next-frame")...)) {
				t.Fatal("reconnect did not replay retained header and frames")
			}
			if g.Snapshot().Reconnects != 1 {
				t.Fatal("missing reconnect count")
			}
		})
	}
}

func TestProbeSocketFailureWithoutReconnectReportsProgressLoss(t *testing.T) {
	s := NewServer()
	g, err := s.NewGeneration(1024, 80*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close(ErrRetired)
	g.Write([]byte("fLaC"))
	w := &disconnectWriter{httptest.NewRecorder(), syscall.ECONNRESET, true}
	s.ServeHTTP(w, httptest.NewRequest("GET", g.Path(), nil))
	g.Write([]byte("continued-encoded-audio"))
	select {
	case err := <-g.Errors():
		t.Fatalf("skipped reconnect grace: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	select {
	case err := <-g.Errors():
		if !errors.Is(err, ErrDisconnected) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("missing bounded disconnect failure")
	}
	g.Write([]byte("more-audio"))
	select {
	case err := <-g.Errors():
		t.Fatalf("duplicate failure: %v", err)
	default:
	}
}
