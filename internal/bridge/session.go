package bridge

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime"
	"sync"
	"time"

	"github.com/danielgary/shairport-sonos/internal/audio"
	"github.com/danielgary/shairport-sonos/internal/config"
	"github.com/danielgary/shairport-sonos/internal/ipc"
	"github.com/danielgary/shairport-sonos/internal/sonos"
	"github.com/danielgary/shairport-sonos/internal/stream"
)

type Status struct {
	State               string       `json:"state"`
	Mode                string       `json:"receiver_mode"`
	FLACEncoding        string       `json:"flac_encoding"`
	Ready               bool         `json:"ready"`
	ReceiverConnected   bool         `json:"receiver_connected"`
	TargetAvailable     bool         `json:"target_available"`
	Session             uint64       `json:"session"`
	Generation          uint64       `json:"generation"`
	PCMFrames           uint64       `json:"pcm_frames"`
	Resets              uint64       `json:"resets"`
	Recoveries          uint64       `json:"recoveries"`
	OwnershipLosses     uint64       `json:"ownership_losses"`
	Retries             uint64       `json:"retries"`
	SonosTransportState string       `json:"sonos_transport_state"`
	LastError           string       `json:"last_error,omitempty"`
	Encoder             audio.Stats  `json:"encoder"`
	Stream              stream.Stats `json:"stream"`
	StartedAt           time.Time    `json:"started_at"`
	HeapBytes           uint64       `json:"heap_bytes"`
	Goroutines          int          `json:"goroutines"`
	IPCQueueHighWater   int          `json:"ipc_queue_high_water_bytes"`
	LastPCMAt           time.Time    `json:"last_pcm_at"`
	FirstPCMAt          time.Time    `json:"generation_first_pcm_at"`
	StartupReadyAt      time.Time    `json:"generation_startup_ready_at"`
	PlayAcknowledgedAt  time.Time    `json:"generation_play_acknowledged_at"`
}
type Controller interface {
	Start(context.Context, uint64, string, bool) error
	ResetWithRetire(context.Context, uint64, func()) error
	StopWithRetire(context.Context, uint64, func()) error
	Observe(context.Context, uint64) (sonos.Observation, error)
	Volume(context.Context, uint64, float64) error
	AcquisitionAttempted(uint64) bool
	Forget()
}
type Service struct {
	config     config.Config
	controller Controller
	Streams    *stream.Server
	mu         sync.Mutex
	status     Status
	active     *generation
	next       uint64
}
type generation struct {
	id        uint64
	fresh     bool
	created   time.Time
	firstPCM  time.Time // written before ready is closed, then immutable
	ctx       context.Context
	cancel    context.CancelFunc
	encoder   *audio.Encoder
	stream    *stream.Generation
	ready     chan struct{}
	done      chan struct{}
	fault     chan error
	volume    chan float64
	frames    uint64
	readySent bool
}

// One reset can outlive several source flushes. All replacement generations
// share its completion barrier; only the latest may acquire playback afterward.
type resetBarrier struct {
	done     chan struct{}
	err      error // published by closing done
	previous *generation
}

func New(c config.Config, controller Controller) *Service {
	return &Service{config: c, controller: controller, Streams: stream.NewServer(), status: Status{State: "idle", Mode: c.Receiver.Mode, FLACEncoding: c.Audio.FLACEncoding, StartedAt: time.Now()}}
}
func (s *Service) Snapshot() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.status
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	v.HeapBytes = memory.HeapAlloc
	v.Goroutines = runtime.NumGoroutine()
	if s.active != nil {
		v.Encoder = s.active.encoder.Snapshot()
		v.Stream = s.active.stream.Snapshot()
	}
	return v
}
func (s *Service) Ready(v bool)     { s.mu.Lock(); s.status.Ready = v; s.mu.Unlock() }
func (s *Service) Available(v bool) { s.mu.Lock(); s.status.TargetAvailable = v; s.mu.Unlock() }
func (s *Service) transition(id uint64, state string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != 0 && s.status.Generation != id {
		return
	}
	old := s.status.State
	s.status.State = state
	if err != nil {
		s.status.LastError = err.Error()
	}
	if old != state || err != nil {
		slog.Info("session transition", "component", "session", "logical_target", s.config.Target.UUID, "session", s.status.Session, "generation", id, "transition", old+" -> "+state, "elapsed_ms", time.Since(s.status.StartedAt).Milliseconds(), "error", err)
	}
}
func (s *Service) newGeneration(ctx context.Context, fresh bool, reset *resetBarrier) (*generation, error) {
	s.next++
	ctx, cancel := context.WithCancel(ctx)
	g := &generation{id: s.next, fresh: fresh, created: time.Now(), ctx: ctx, cancel: cancel, ready: make(chan struct{}), done: make(chan struct{}), fault: make(chan error, 1), volume: make(chan float64, 1)}
	var e error
	g.stream, e = s.Streams.NewGeneration(s.config.Audio.EncodedBytes, time.Duration(s.config.Audio.StallSeconds)*time.Second)
	if e != nil {
		cancel()
		return nil, e
	}
	g.encoder, e = audio.Start(ctx, audio.Options{Binary: s.config.Runtime.FFmpeg, FLACBinary: s.config.Runtime.FLAC, Verbatim: s.config.Audio.FLACEncoding == "verbatim", QueueBytes: int(s.config.Audio.PCMQueueSeconds * audio.BytesPerSecond), StallTimeout: time.Duration(s.config.Audio.StallSeconds) * time.Second, HeaderPaddingBytes: s.config.Audio.FLACHeaderPaddingBytes}, g.stream)
	if e != nil {
		g.stream.Close(e)
		cancel()
		return nil, e
	}
	s.mu.Lock()
	s.active = g
	s.status.Generation = g.id
	s.status.FirstPCMAt = time.Time{}
	s.status.StartupReadyAt = time.Time{}
	s.status.PlayAcknowledgedAt = time.Time{}
	s.mu.Unlock()
	s.transition(g.id, "prebuffering", nil)
	go s.control(g, fresh, reset)
	return g, nil
}
func (s *Service) control(g *generation, fresh bool, reset *resetBarrier) {
	defer close(g.done)
	fail := func(e error) {
		select {
		case g.fault <- e:
		default:
		}
	}
	if reset != nil {
		select {
		case <-g.ctx.Done():
			return
		case <-reset.done:
			if reset.err != nil {
				fail(reset.err)
				return
			}
		}
	}
	select {
	case <-g.ctx.Done():
		return
	case <-g.ready:
	}
	// g.ready establishes the submitted PCM budget. Also require encoder output
	// before exposing this generation. That output can include metadata; this
	// check does not establish decoded frames or audible renderer playback.
	outputDeadline := time.Now().Add(time.Duration(s.config.Audio.StallSeconds) * time.Second)
	for g.encoder.Snapshot().EncodedBytes == 0 {
		if time.Now().After(outputDeadline) {
			fail(errors.New("no encoded audio before startup deadline"))
			return
		}
		select {
		case <-g.ctx.Done():
			return
		case <-g.encoder.Done():
			fail(g.encoder.Err())
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
	s.transition(g.id, "starting", nil)
	startupReady := time.Now()
	s.mu.Lock()
	s.status.StartupReadyAt = startupReady
	s.mu.Unlock()
	slog.Info("startup buffer ready", "component", "session", "generation", g.id, "elapsed_ms", startupReady.Sub(g.created).Milliseconds(), "since_first_pcm_ms", startupReady.Sub(g.firstPCM).Milliseconds(), "startup_target_seconds", s.config.Audio.StartupSeconds)
	deadline := time.Now().Add(s.config.RecoveryBudget())
	retry := 0
	for {
		attemptDeadline := time.Now().Add(8 * time.Second)
		if deadline.Before(attemptDeadline) {
			attemptDeadline = deadline
		}
		ctx, cancel := context.WithDeadline(g.ctx, attemptDeadline)
		e := s.controller.Start(ctx, g.id, "http://"+s.config.AudioAddress()+g.stream.Path(), fresh && !s.controller.AcquisitionAttempted(g.id))
		cancel()
		if g.ctx.Err() != nil {
			return
		}
		if e == nil {
			break
		}
		if terminal(e) || time.Now().After(deadline) {
			fail(e)
			return
		}
		s.Available(false)
		s.transition(g.id, "recovering", e)
		retry++
		s.mu.Lock()
		s.status.Retries++
		s.mu.Unlock()
		slog.Warn("retry transport start", "component", "sonos", "generation", g.id, "retry_count", retry, "error_category", "transport", "error", e)
		if !wait(g.ctx, backoff(retry)) {
			return
		}
	}
	s.Available(true)
	s.mu.Lock()
	s.status.PlayAcknowledgedAt = time.Now()
	s.mu.Unlock()
	slog.Info("play acknowledged", "component", "session", "generation", g.id, "since_startup_ready_ms", time.Since(startupReady).Milliseconds(), "since_first_pcm_ms", time.Since(g.firstPCM).Milliseconds())
	if retry > 0 {
		s.mu.Lock()
		s.status.Recoveries++
		s.mu.Unlock()
	}
	s.transition(g.id, "playing", nil)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var unavailableSince time.Time
	initialVolume := fresh
	for {
		select {
		case <-g.ctx.Done():
			return
		case db := <-g.volume:
			if initialVolume && db > -12 {
				db = -12
			}
			initialVolume = false
			ctx, cancel := context.WithTimeout(g.ctx, 8*time.Second)
			e := s.controller.Volume(ctx, g.id, db)
			cancel()
			if e != nil && g.ctx.Err() == nil {
				if terminal(e) {
					fail(e)
					return
				}
				slog.Warn("volume control failed", "component", "sonos", "generation", g.id, "error", e)
			}
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(g.ctx, 8*time.Second)
			o, e := s.controller.Observe(ctx, g.id)
			cancel()
			s.mu.Lock()
			if s.status.Generation == g.id {
				s.status.SonosTransportState = o.State
			}
			s.mu.Unlock()
			if g.ctx.Err() != nil {
				return
			}
			if e != nil {
				if terminal(e) {
					if o.State == "PAUSED_PLAYBACK" || o.State == "STOPPED" {
						s.transition(g.id, "paused", e)
					}
					fail(e)
					return
				}
				s.Available(false)
				if unavailableSince.IsZero() {
					unavailableSince = time.Now()
				}
				s.transition(g.id, "recovering", e)
				if time.Since(unavailableSince) > s.config.RecoveryBudget() {
					fail(fmt.Errorf("destination recovery budget exhausted: %w", e))
					return
				}
				continue
			}
			s.Available(true)
			if !unavailableSince.IsZero() {
				s.mu.Lock()
				s.status.Recoveries++
				s.mu.Unlock()
				unavailableSince = time.Time{}
				s.transition(g.id, "playing", nil)
			}
		}
	}
}
func terminal(e error) bool {
	return errors.Is(e, sonos.ErrOwnershipLost) || errors.Is(e, sonos.ErrGroupDisabled) || errors.Is(e, sonos.ErrStaleGeneration)
}
func backoff(retry int) time.Duration {
	if retry > 4 {
		retry = 4
	}
	return time.Duration(1<<uint(retry-1)) * 250 * time.Millisecond
}
func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func (s *Service) quiesce(g *generation) {
	if g == nil {
		return
	}
	g.cancel()
	g.encoder.Stop()
	<-g.done
}
func (s *Service) retire(g *generation) {
	if g == nil {
		return
	}
	g.stream.Close(stream.ErrRetired)
	s.mu.Lock()
	if s.active == g {
		s.status.Encoder = g.encoder.Snapshot()
		s.status.Stream = g.stream.Snapshot()
		s.active = nil
	}
	s.mu.Unlock()
}
func (s *Service) stop(parent context.Context, g *generation, preserve bool) (result error) {
	started := time.Now()
	if g != nil {
		defer func() {
			slog.Info("transport stop completed", "component", "session", "generation", g.id, "reset", preserve, "elapsed_ms", time.Since(started).Milliseconds(), "error", result)
		}()
	}
	s.quiesce(g)
	defer s.retire(g)
	if g == nil {
		return nil
	}
	if !s.controller.AcquisitionAttempted(g.id) {
		return nil
	}
	budget := s.config.RecoveryBudget()
	if !preserve && budget > 5*time.Second {
		budget = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	deadline := time.Now().Add(budget)
	retry := 0
	retireStream := func() { g.stream.Close(stream.ErrRetired) }
	for {
		var e error
		if preserve {
			e = s.controller.ResetWithRetire(ctx, g.id, retireStream)
		} else {
			e = s.controller.StopWithRetire(ctx, g.id, retireStream)
		}
		if e == nil {
			return nil
		}
		if terminal(e) || time.Now().After(deadline) || ctx.Err() != nil {
			return e
		}
		retry++
		if !wait(ctx, backoff(retry)) {
			return ctx.Err()
		}
	}
}

// ServeConnection accepts one receiver session at a time. The bounded reader
// queue decouples network parsing from ordered stop/reset completion.
func (s *Service) ServeConnection(parent context.Context, conn net.Conn) (result error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer conn.Close()
	type readResult struct {
		record ipc.Record
		err    error
	}
	// Each record can hold at most 64KiB. Total queued PCM bytes are separately
	// bounded to the configured duration, even with a malicious sender.
	records := make(chan readResult, 256)
	readDone := make(chan struct{})
	var queueMu sync.Mutex
	queued := 0
	limit := int(s.config.Audio.PCMQueueSeconds * audio.BytesPerSecond)
	go func() {
		defer close(readDone)
		for {
			r, e := ipc.Read(conn)
			queueMu.Lock()
			if e == nil && queued+len(r.Payload) > limit {
				e = errors.New("receiver IPC queue overflow")
			}
			if e == nil {
				queued += len(r.Payload)
				s.mu.Lock()
				if queued > s.status.IPCQueueHighWater {
					s.status.IPCQueueHighWater = queued
				}
				s.mu.Unlock()
			}
			queueMu.Unlock()
			select {
			case records <- readResult{r, e}:
			case <-ctx.Done():
				return
			}
			if e != nil {
				return
			}
		}
	}()
	defer func() { cancel(); conn.Close(); <-readDone }()
	s.mu.Lock()
	s.status.ReceiverConnected = true
	s.mu.Unlock()
	var g *generation
	var order ipc.Order
	var latestVolume float64 = -18
	var sourceVolume float64 = -18
	seenSourceVolume := false
	playedOnce := false
	var recoverSince time.Time
	var resetting *resetBarrier
	defer func() {
		// Stop a pending transport reset before cleaning up its owned target.
		// A replacement waiting at the barrier has not acquired that target yet.
		cancel()
		s.quiesce(g)
		cleanup := g
		if resetting != nil {
			<-resetting.done
			if g == nil || !s.controller.AcquisitionAttempted(g.id) {
				s.quiesce(g)
				s.retire(g)
				cleanup = resetting.previous
			}
		}
		if errors.Is(result, context.Canceled) {
			s.transition(0, "stopping", nil)
		} else {
			s.transition(0, "stopping", result)
		}
		if e := s.stop(context.Background(), cleanup, false); e != nil && !errors.Is(e, sonos.ErrOwnershipLost) {
			slog.Warn("session cleanup", "component", "session", "error", e)
		}
		s.controller.Forget()
		s.mu.Lock()
		s.status.ReceiverConnected = false
		s.mu.Unlock()
		s.transition(0, "idle", nil)
	}()
	replace := func(fresh bool) error {
		var e error
		g, e = s.newGeneration(ctx, fresh, resetting)
		if e == nil {
			g.volume <- latestVolume
		}
		return e
	}
	reset := func() error {
		s.quiesce(g)
		if resetting != nil {
			select {
			case <-resetting.done:
				if resetting.err != nil {
					return resetting.err
				}
				resetting = nil
			default:
			}
		}
		attempted := g != nil && s.controller.AcquisitionAttempted(g.id)
		fresh := g == nil || (g.fresh && !attempted)
		if resetting == nil {
			barrier := &resetBarrier{done: make(chan struct{}), previous: g}
			resetting = barrier
			go func() {
				barrier.err = s.stop(ctx, barrier.previous, true)
				close(barrier.done)
			}()
		} else {
			// This generation never passed the existing Stop barrier. Its audio
			// is superseded, but the original owned Stop must keep running.
			s.retire(g)
		}
		s.mu.Lock()
		s.status.Resets++
		s.mu.Unlock()
		return replace(fresh)
	}
	recoverStream := func(e error) error {
		if recoverSince.IsZero() {
			recoverSince = time.Now()
		}
		if time.Since(recoverSince) > s.config.RecoveryBudget() {
			return fmt.Errorf("HTTP recovery budget exhausted: %w", e)
		}
		s.transition(g.id, "recovering", e)
		s.mu.Lock()
		s.status.Recoveries++
		s.mu.Unlock()
		return reset()
	}
	for {
		var streamErrors <-chan error
		var encoderDone <-chan struct{}
		var faults <-chan error
		var resetDone <-chan struct{}
		if resetting != nil {
			resetDone = resetting.done
		}
		if g != nil {
			streamErrors = g.stream.Errors()
			encoderDone = g.encoder.Done()
			faults = g.fault
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-resetDone:
			if resetting.err != nil {
				return resetting.err
			}
			resetting = nil
		case e := <-faults:
			if errors.Is(e, sonos.ErrOwnershipLost) {
				s.mu.Lock()
				s.status.OwnershipLosses++
				s.mu.Unlock()
			}
			s.transition(g.id, "stopping", e)
			return e
		case <-encoderDone:
			e := g.encoder.Err()
			if errors.Is(e, stream.ErrSlowConsumer) || errors.Is(e, stream.ErrRestartRequired) {
				if e = recoverStream(e); e != nil {
					return e
				}
				continue
			}
			if e == nil {
				e = errors.New("encoder unexpectedly stopped")
			}
			s.transition(g.id, "recovering", e)
			return e
		case e := <-streamErrors:
			if e = recoverStream(e); e != nil {
				return e
			}
		case rr := <-records:
			queueMu.Lock()
			queued -= len(rr.record.Payload)
			queueMu.Unlock()
			if rr.err != nil {
				if errors.Is(rr.err, io.EOF) {
					return nil
				}
				return rr.err
			}
			r := rr.record
			if e := order.Accept(r); e != nil {
				return e
			}
			switch r.Type {
			case ipc.Prepare:
				if g != nil {
					return errors.New("receiver prepare before previous stop")
				}
				s.mu.Lock()
				s.status.Session = r.Session
				s.mu.Unlock()
			case ipc.Start:
				if g == nil {
					if e := replace(true); e != nil {
						return e
					}
				}
			case ipc.PCM:
				if g == nil {
					return errors.New("PCM without generation")
				}
				if g.firstPCM.IsZero() {
					g.firstPCM = time.Now()
					s.mu.Lock()
					s.status.FirstPCMAt = g.firstPCM
					s.mu.Unlock()
					slog.Info("first PCM received", "component", "session", "generation", g.id, "since_generation_created_ms", g.firstPCM.Sub(g.created).Milliseconds())
				}
				if e := g.encoder.Submit(r.Payload); e != nil {
					return e
				}
				g.frames += uint64(r.Frames)
				s.mu.Lock()
				s.status.PCMFrames += uint64(r.Frames)
				s.status.LastPCMAt = time.Now()
				s.mu.Unlock()
				if !g.readySent && float64(g.frames) >= s.config.Audio.StartupSeconds*44100 {
					g.readySent = true
					close(g.ready)
				}
				if g.stream.Snapshot().HTTPBytes > 0 && time.Since(g.created) > s.config.RecoveryBudget() {
					recoverSince = time.Time{}
				}
			case ipc.Flush:
				slog.Info("receiver flush received", "component", "session", "session", r.Session, "source_generation", r.Generation)
				if e := reset(); e != nil {
					return e
				}
			case ipc.Stop:
				slog.Info("receiver stop received", "component", "session", "session", r.Session, "source_generation", r.Generation)
				return nil
			case ipc.Failure:
				return fmt.Errorf("receiver discontinuity: %s", string(r.Payload))
			case ipc.Volume:
				db := float64(int32(binary.BigEndian.Uint32(r.Payload[:4]))) / 100
				if binary.BigEndian.Uint32(r.Payload[4:]) != 0 {
					db = -144
				}
				if db > 0 || (db < -30 && db != -144) {
					return errors.New("invalid source volume")
				}
				if s.Snapshot().State == "playing" {
					playedOnce = true
				}
				// A callback repeated by prepare/flush is not a fresh user volume
				// change. Retain the effective startup cap through every reset.
				if !seenSourceVolume || db != sourceVolume {
					latestVolume = db
					if (!seenSourceVolume || !playedOnce) && latestVolume > -12 {
						latestVolume = -12
					}
				}
				sourceVolume = db
				seenSourceVolume = true
				if g != nil {
					select {
					case <-g.volume:
					default:
					}
					g.volume <- latestVolume
				}
			}
		}
	}
}
