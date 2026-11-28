package bridge

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgary/shairport-sonos/internal/config"
	"github.com/danielgary/shairport-sonos/internal/ipc"
	"github.com/danielgary/shairport-sonos/internal/sonos"
)

type stubController struct {
	mu           sync.Mutex
	attempted    uint64
	uris         map[uint64]string
	events       []string
	volumes      []float64
	takeover     bool
	blockFirst   bool
	failStart    bool
	canceled     chan struct{}
	resetEntered chan struct{}
	resetRelease chan struct{}
}

func (f *stubController) Start(ctx context.Context, g uint64, uri string, fresh bool) error {
	f.mu.Lock()
	if f.failStart {
		f.events = append(f.events, "unavailable")
		f.mu.Unlock()
		return errors.New("simulated destination unavailable")
	}
	if f.takeover && !fresh {
		f.mu.Unlock()
		return sonos.ErrOwnershipLost
	}
	f.attempted = g
	f.uris[g] = uri
	f.events = append(f.events, fmt.Sprintf("start:%d:%t", g, fresh))
	block := f.blockFirst && g == 1
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		close(f.canceled)
		return ctx.Err()
	}
	return nil
}

func TestSessionUnavailableDestinationExhaustsBudget(t *testing.T) {
	h := newSessionHarness(t, false)
	h.controller.mu.Lock()
	h.controller.failStart = true
	h.controller.mu.Unlock()
	started := time.Now()
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	if e := h.finish(t); e == nil || !strings.Contains(e.Error(), "unavailable") {
		t.Fatalf("expected bounded availability failure, got %v", e)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("recovery exceeded bound: %v", elapsed)
	}
	events, _ := h.controller.snapshot()
	if len(events) < 2 || len(events) > 5 {
		t.Fatalf("unexpected retry count: %v", events)
	}
	status := h.service.Snapshot()
	if status.State != "idle" || status.ReceiverConnected || status.Retries == 0 {
		t.Fatalf("unclean failed session: %+v", status)
	}
}
func (f *stubController) stop(ctx context.Context, g uint64, action string, retire func()) error {
	f.mu.Lock()
	if f.takeover {
		f.mu.Unlock()
		return sonos.ErrOwnershipLost
	}
	uri := f.uris[g]
	f.mu.Unlock()
	// The stream must remain registered during the ownership check, then close
	// before SOAP Stop so a renderer waiting for HTTP data can finish stopping.
	req, _ := http.NewRequestWithContext(ctx, "HEAD", uri, nil)
	res, e := http.DefaultClient.Do(req)
	if e != nil {
		return e
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		// A canceled controlled reset can already have retired the stream.
		if action != "stop" || res.StatusCode != 404 {
			return fmt.Errorf("stream retired before owned %s: HTTP %d", action, res.StatusCode)
		}
	}
	retire()
	if action == "reset" && f.resetEntered != nil {
		select {
		case f.resetEntered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.resetRelease:
		}
	}
	f.mu.Lock()
	f.events = append(f.events, fmt.Sprintf("%s:%d", action, g))
	f.mu.Unlock()
	return nil
}
func (f *stubController) ResetWithRetire(ctx context.Context, g uint64, retire func()) error {
	return f.stop(ctx, g, "reset", retire)
}
func (f *stubController) StopWithRetire(ctx context.Context, g uint64, retire func()) error {
	return f.stop(ctx, g, "stop", retire)
}
func (f *stubController) Observe(_ context.Context, g uint64) (sonos.Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.takeover {
		return sonos.Observation{State: "PAUSED_PLAYBACK"}, sonos.ErrOwnershipLost
	}
	return sonos.Observation{Owned: true, URI: f.uris[g], State: "PLAYING"}, nil
}
func (f *stubController) Volume(_ context.Context, _ uint64, db float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes = append(f.volumes, db)
	return nil
}
func (f *stubController) AcquisitionAttempted(g uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempted >= g
}
func (f *stubController) Forget() {}
func (f *stubController) snapshot() ([]string, []float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...), append([]float64(nil), f.volumes...)
}

type sessionHarness struct {
	service    *Service
	controller *stubController
	conn       net.Conn
	record     ipc.Record
	result     chan error
	done       chan struct{}
}

func newSessionHarness(t *testing.T, block bool) *sessionHarness {
	t.Helper()
	ffmpeg, e := exec.LookPath("ffmpeg")
	if e != nil {
		t.Skip("FFmpeg required; Docker test target supplies the pinned encoder")
	}
	cfg := config.Defaults()
	cfg.Audio.StartupSeconds = 0.1
	cfg.Runtime.FFmpeg = ffmpeg
	cfg.Runtime.RecoverySeconds = 1
	fake := &stubController{uris: map[uint64]string{}, blockFirst: block, canceled: make(chan struct{})}
	service := New(cfg, fake)
	server := httptest.NewServer(service.Streams)
	u, _ := url.Parse(server.URL)
	host, port, _ := net.SplitHostPort(u.Host)
	service.config.Network.LANAddress = host
	service.config.Network.AudioPort, _ = strconv.Atoi(port)
	client, receiver := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	h := &sessionHarness{service: service, controller: fake, conn: client, result: make(chan error, 1), done: make(chan struct{}), record: ipc.Record{Session: 101, Generation: 1, Rate: 44100, Channels: 2, Bits: 16}}
	go func() { defer close(h.done); h.result <- service.ServeConnection(ctx, receiver) }()
	t.Cleanup(func() {
		cancel()
		client.Close()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Error("session leaked on cleanup")
		}
		server.Close()
	})
	return h
}
func (h *sessionHarness) send(t *testing.T, kind uint16) {
	t.Helper()
	h.record.Type = kind
	h.record.Payload = nil
	h.record.Frames = 0
	switch kind {
	case ipc.Prepare:
		h.record.Sequence = 0
	case ipc.Flush:
		h.record.Generation++
		h.record.Sequence = 0
	default:
		h.record.Sequence++
	}
	if kind == ipc.PCM {
		h.record.Frames = 8192
		h.record.Payload = make([]byte, 8192*4)
	}
	if kind == ipc.Volume {
		h.record.Payload = make([]byte, 8)
		binary.BigEndian.PutUint32(h.record.Payload, 0)
	}
	_ = h.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if e := ipc.Write(h.conn, h.record); e != nil {
		t.Fatal(e)
	}
}
func (h *sessionHarness) sendVolume(t *testing.T, centidB int32) {
	t.Helper()
	h.record.Type = ipc.Volume
	h.record.Sequence++
	h.record.Frames = 0
	h.record.Payload = make([]byte, 8)
	binary.BigEndian.PutUint32(h.record.Payload, uint32(centidB))
	_ = h.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if e := ipc.Write(h.conn, h.record); e != nil {
		t.Fatal(e)
	}
}
func waitFor(t *testing.T, predicate func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for !predicate() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for session condition")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
func (h *sessionHarness) waitEvent(t *testing.T, event string) {
	t.Helper()
	waitFor(t, func() bool {
		events, _ := h.controller.snapshot()
		for _, e := range events {
			if e == event {
				return true
			}
		}
		return false
	})
}
func (h *sessionHarness) finish(t *testing.T) error {
	t.Helper()
	select {
	case e := <-h.result:
		return e
	case <-time.After(4 * time.Second):
		t.Fatal("session did not finish")
		return nil
	}
}

func TestSessionFlushChecksOwnershipBeforeRetiringAndStopsBeforeRestart(t *testing.T) {
	h := newSessionHarness(t, false)
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:1:true")
	h.controller.mu.Lock()
	firstURI := h.controller.uris[1]
	h.controller.mu.Unlock()
	h.send(t, ipc.Flush)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:2:false")
	h.controller.mu.Lock()
	secondURI := h.controller.uris[2]
	h.controller.mu.Unlock()
	if firstURI == secondURI {
		t.Fatal("reset reused stream URL")
	}
	res, e := http.Head(firstURI)
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("retired generation returned HTTP %d", res.StatusCode)
	}
	h.send(t, ipc.Stop)
	if e = h.finish(t); e != nil {
		t.Fatal(e)
	}
	events, _ := h.controller.snapshot()
	if got := strings.Join(events, ","); got != "start:1:true,reset:1,start:2:false,stop:2" {
		t.Fatalf("transport ordering: %s", got)
	}
	if v := h.service.Snapshot(); v.State != "idle" || v.ReceiverConnected || v.Resets != 1 {
		t.Fatalf("final state %+v", v)
	}
}

func TestSessionFlushCancelsPendingTransportBeforeNewGeneration(t *testing.T) {
	h := newSessionHarness(t, true)
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:1:true")
	h.send(t, ipc.Flush)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:2:false")
	select {
	case <-h.controller.canceled:
	default:
		t.Fatal("pending old start was not canceled")
	}
	h.send(t, ipc.Stop)
	if e := h.finish(t); e != nil {
		t.Fatal(e)
	}
	events, _ := h.controller.snapshot()
	if got := strings.Join(events, ","); got != "start:1:true,reset:1,start:2:false,stop:2" {
		t.Fatalf("stale operation ordering: %s", got)
	}
}

// A source pause can send FLUSH without any following PCM. It must stop the
// renderer promptly even with retained audio, and never start a silent session.
func TestSourceFlushStopsWithoutWaitingForMorePCM(t *testing.T) {
	h := newSessionHarness(t, false)
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:1:true")
	h.send(t, ipc.Flush)
	h.send(t, ipc.Start)
	h.waitEvent(t, "reset:1")
	waitFor(t, func() bool { return h.service.Snapshot().Generation == 2 })
	events, _ := h.controller.snapshot()
	if got := strings.Join(events, ","); got != "start:1:true,reset:1" {
		t.Fatalf("pause restarted transport without source audio: %s", got)
	}
	h.send(t, ipc.Stop)
	if err := h.finish(t); err != nil {
		t.Fatal(err)
	}
}

func TestSlowResetEncodesAudioAndStartsOnlyLatestGeneration(t *testing.T) {
	h := newSessionHarness(t, false)
	h.service.config.Runtime.RecoverySeconds = 10
	h.controller.resetEntered = make(chan struct{}, 1)
	h.controller.resetRelease = make(chan struct{})
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:1:true")
	h.send(t, ipc.Flush)
	h.send(t, ipc.Start)
	select {
	case <-h.controller.resetEntered:
	case <-time.After(time.Second):
		t.Fatal("reset not started")
	}
	// More records than the former 256-record IPC backlog. The old synchronous
	// reset stopped draining here, eventually disconnecting the receiver.
	for i := 0; i < 320; i++ {
		h.record.Type = ipc.PCM
		h.record.Sequence++
		h.record.Frames = 352
		h.record.Payload = make([]byte, 352*4)
		_ = h.conn.SetWriteDeadline(time.Now().Add(time.Second))
		if err := ipc.Write(h.conn, h.record); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Millisecond)
	}
	waitFor(t, func() bool { return h.service.Snapshot().PCMFrames == 8192+320*352 })
	if v := h.service.Snapshot(); v.State != "prebuffering" || v.Encoder.EncodedBytes == 0 || v.Encoder.Overruns != 0 {
		t.Fatalf("audio did not progress behind Stop barrier: %+v", v)
	}
	// A second skip supersedes the encoded replacement without canceling or
	// duplicating the original Stop. It must never resurrect generation two.
	h.send(t, ipc.Flush)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	waitFor(t, func() bool { return h.service.Snapshot().Generation == 3 })
	events, _ := h.controller.snapshot()
	if got := strings.Join(events, ","); got != "start:1:true" {
		t.Fatalf("played before Stop completed: %s", got)
	}
	close(h.controller.resetRelease)
	h.waitEvent(t, "start:3:false")
	h.send(t, ipc.Stop)
	if err := h.finish(t); err != nil {
		t.Fatal(err)
	}
	events, _ = h.controller.snapshot()
	if got := strings.Join(events, ","); got != "start:1:true,reset:1,start:3:false,stop:3" {
		t.Fatalf("stale transport after slow reset: %s", got)
	}
}

func TestSourceStopCancelsPendingReset(t *testing.T) {
	h := newSessionHarness(t, false)
	h.service.config.Runtime.RecoverySeconds = 30
	h.controller.resetEntered = make(chan struct{}, 1)
	h.controller.resetRelease = make(chan struct{})
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:1:true")
	h.send(t, ipc.Flush)
	select {
	case <-h.controller.resetEntered:
	case <-time.After(time.Second):
		t.Fatal("reset not started")
	}
	h.send(t, ipc.Stop)
	if err := h.finish(t); err != nil {
		t.Fatal(err)
	}
	events, _ := h.controller.snapshot()
	if got := strings.Join(events, ","); got != "start:1:true,stop:1" {
		t.Fatalf("pending reset cleanup lost original ownership: %s", got)
	}
}

func TestRapidFlushPreservesAcquisitionAuthorization(t *testing.T) {
	for _, acquired := range []bool{false, true} {
		t.Run(fmt.Sprintf("acquired=%t", acquired), func(t *testing.T) {
			h := newSessionHarness(t, false)
			h.send(t, ipc.Prepare)
			h.send(t, ipc.Start)
			if acquired {
				h.send(t, ipc.PCM)
				h.waitEvent(t, "start:1:true")
			}
			h.send(t, ipc.Flush)
			h.send(t, ipc.Start)
			// Generation two never reaches its startup buffer and must not turn
			// an owned reset into a fresh acquisition authorization.
			h.send(t, ipc.Flush)
			h.send(t, ipc.Start)
			h.send(t, ipc.PCM)
			h.waitEvent(t, fmt.Sprintf("start:3:%t", !acquired))
			h.send(t, ipc.Stop)
			if e := h.finish(t); e != nil {
				t.Fatal(e)
			}
			events, _ := h.controller.snapshot()
			want := "start:3:true,stop:3"
			if acquired {
				want = "start:1:true,reset:1,start:3:false,stop:3"
			}
			if got := strings.Join(events, ","); got != want {
				t.Fatalf("rapid reset authorization: %s; want %s", got, want)
			}
		})
	}
}

func TestRapidFlushDoesNotReacquireTakenOverDestination(t *testing.T) {
	h := newSessionHarness(t, false)
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:1:true")
	h.send(t, ipc.Flush)
	h.send(t, ipc.Start)
	waitFor(t, func() bool { return h.service.Snapshot().Generation == 2 })
	h.controller.mu.Lock()
	h.controller.takeover = true
	h.controller.mu.Unlock()
	h.send(t, ipc.Flush)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	if e := h.finish(t); !errors.Is(e, sonos.ErrOwnershipLost) {
		t.Fatalf("takeover after rapid reset: %v", e)
	}
	events, _ := h.controller.snapshot()
	if got := strings.Join(events, ","); got != "start:1:true,reset:1" {
		t.Fatalf("rapid reset overwrote takeover: %s", got)
	}
}

func TestSessionTakeoverCancelsWithoutTransportMutation(t *testing.T) {
	h := newSessionHarness(t, false)
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:1:true")
	h.controller.mu.Lock()
	h.controller.takeover = true
	h.controller.mu.Unlock()
	if e := h.finish(t); !errors.Is(e, sonos.ErrOwnershipLost) {
		t.Fatalf("takeover: %v", e)
	}
	events, _ := h.controller.snapshot()
	if len(events) != 1 {
		t.Fatalf("takeover caused transport mutation: %v", events)
	}
	if h.service.Snapshot().OwnershipLosses != 1 {
		t.Fatal("ownership loss was not recorded")
	}
}

func TestSessionClampsInitialVolumeThenAcceptsExplicitChange(t *testing.T) {
	h := newSessionHarness(t, false)
	h.send(t, ipc.Prepare)
	h.send(t, ipc.Volume)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	waitFor(t, func() bool { _, v := h.controller.snapshot(); return len(v) > 0 })
	_, v := h.controller.snapshot()
	if v[0] > -12 {
		t.Fatalf("unsafe initial source volume %v", v)
	}
	h.sendVolume(t, -600)
	waitFor(t, func() bool { _, v := h.controller.snapshot(); return len(v) > 1 })
	_, v = h.controller.snapshot()
	if v[1] != -6 {
		t.Fatalf("explicit volume change not honored: %v", v)
	}
	h.send(t, ipc.Stop)
	if e := h.finish(t); e != nil {
		t.Fatal(e)
	}
}

func TestSessionVolumeCapSurvivesResetAndRepeatedCallback(t *testing.T) {
	h := newSessionHarness(t, false)
	h.send(t, ipc.Prepare)
	h.sendVolume(t, 0)
	h.send(t, ipc.Start)
	h.send(t, ipc.PCM)
	waitFor(t, func() bool { _, v := h.controller.snapshot(); return len(v) == 1 })
	h.send(t, ipc.Flush)
	h.send(t, ipc.Start)
	h.sendVolume(t, 0)
	h.send(t, ipc.PCM)
	h.waitEvent(t, "start:2:false")
	waitFor(t, func() bool { _, v := h.controller.snapshot(); return len(v) == 2 })
	h.sendVolume(t, 0)
	waitFor(t, func() bool { _, v := h.controller.snapshot(); return len(v) == 3 })
	_, v := h.controller.snapshot()
	for _, db := range v {
		if db > -12 {
			t.Fatalf("reset or duplicate callback raised initial cap: %v", v)
		}
	}
	h.sendVolume(t, -600)
	waitFor(t, func() bool { _, v := h.controller.snapshot(); return len(v) == 4 })
	_, v = h.controller.snapshot()
	if v[3] != -6 {
		t.Fatalf("changed source volume was not honored: %v", v)
	}
	h.send(t, ipc.Stop)
	if e := h.finish(t); e != nil {
		t.Fatal(e)
	}
}
