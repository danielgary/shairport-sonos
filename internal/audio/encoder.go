// Package audio owns bounded decoded audio and a supervised FLAC encoder.
package audio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const SampleRate = 44100
const FrameBytes = 4
const BytesPerSecond = SampleRate * FrameBytes

var ErrOverflow = errors.New("decoded PCM queue overflow")
var ErrStalled = errors.New("encoder stopped making progress")
var ErrClosed = errors.New("encoder input closed")

type Options struct {
	Binary string
	// Verbatim uses the reference FLAC encoder with constant, fixed-predictor,
	// and LPC subframes disabled. PCM samples are unchanged.
	Verbatim     bool
	FLACBinary   string
	QueueBytes   int
	StallTimeout time.Duration
	// HeaderPaddingBytes is FLAC metadata padding, never audio samples. The
	// configuration default is 8192; qualified devices can require 65536 bytes
	// to complete their initial HTTP probe promptly on highly compressed audio.
	HeaderPaddingBytes int
}
type Stats struct {
	QueueBytes        int     `json:"queue_bytes"`
	HighWaterBytes    int     `json:"high_water_bytes"`
	QueueSeconds      float64 `json:"queue_seconds"`
	SubmittedBytes    uint64  `json:"submitted_bytes"`
	EncodedBytes      uint64  `json:"encoded_bytes"`
	Overruns          uint64  `json:"overruns"`
	FirstOutputMillis int64   `json:"first_output_millis"`
}
type Encoder struct {
	mu                  sync.Mutex
	cancel              context.CancelFunc
	queue               chan []byte
	done                chan struct{}
	inputClosed         bool
	err                 error
	stats               Stats
	limit               int
	started, lastOutput time.Time
	submittedAtOutput   uint64
}

func Start(ctx context.Context, o Options, sink io.Writer) (*Encoder, error) {
	if o.Binary == "" {
		o.Binary = "ffmpeg"
	}
	if o.FLACBinary == "" {
		o.FLACBinary = "flac"
	}
	return start(ctx, o, sink, func(ctx context.Context) *exec.Cmd {
		if o.Verbatim {
			return exec.CommandContext(ctx, o.FLACBinary, "--silent", "--force-raw-format", "--endian=little", "--sign=signed", "--channels=2", "--bps=16", "--sample-rate=44100", "--no-seektable", "--padding="+strconv.Itoa(o.HeaderPaddingBytes), "--no-mid-side", "--blocksize=1152", "--max-lpc-order=0", "--disable-constant-subframes", "--disable-fixed-subframes", "--stdout", "-")
		}
		return exec.CommandContext(ctx, o.Binary, "-hide_banner", "-loglevel", "warning", "-nostdin", "-probesize", "32", "-analyzeduration", "0", "-f", "s16le", "-ar", "44100", "-ac", "2", "-i", "pipe:0", "-map", "0:a:0", "-c:a", "flac", "-compression_level", "0", "-f", "flac", "-metadata_header_padding", strconv.Itoa(o.HeaderPaddingBytes), "-flush_packets", "1", "pipe:1")
	})
}

func start(parent context.Context, o Options, sink io.Writer, command func(context.Context) *exec.Cmd) (*Encoder, error) {
	if o.HeaderPaddingBytes < 0 || o.HeaderPaddingBytes > 65536 {
		return nil, errors.New("FLAC header padding must be 0..65536 bytes")
	}
	if o.QueueBytes < FrameBytes || o.StallTimeout <= 0 || sink == nil {
		return nil, errors.New("positive encoder queue and stall timeout and output writer required")
	}
	ctx, cancel := context.WithCancel(parent)
	now := time.Now()
	e := &Encoder{cancel: cancel, queue: make(chan []byte, 256), done: make(chan struct{}), limit: o.QueueBytes, started: now, lastOutput: now}
	cmd := command(ctx)
	cmd.WaitDelay = 2 * time.Second
	stderr := &tailWriter{limit: 8192}
	cmd.Stdout = &progressWriter{encoder: e, sink: sink}
	cmd.Stderr = stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		cancel()
		return nil, fmt.Errorf("start encoder: %w", err)
	}
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		defer input.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case p, ok := <-e.queue:
				if !ok {
					return
				}
				n, writeErr := input.Write(p)
				e.mu.Lock()
				e.stats.QueueBytes -= len(p)
				e.mu.Unlock()
				if writeErr == nil && n != len(p) {
					writeErr = io.ErrShortWrite
				}
				if writeErr != nil {
					e.fail(fmt.Errorf("encoder input: %w", writeErr))
					return
				}
			}
		}
	}()
	go func() {
		err := cmd.Wait()
		cancel()
		input.Close()
		<-writerDone
		e.mu.Lock()
		// No producer can enqueue after err/inputClosed is recorded below. Drop
		// remaining copied blocks so a retained Encoder does not retain its queue.
		if e.err == nil && err != nil {
			e.err = fmt.Errorf("encoder exit: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		if e.err == nil && !e.inputClosed {
			e.err = errors.New("encoder exited before input closed")
		}
		for len(e.queue) > 0 {
			<-e.queue
		}
		e.stats.QueueBytes = 0
		e.mu.Unlock()
		close(e.done)
	}()
	go e.watch(ctx, o.StallTimeout)
	return e, nil
}

// Submit copies a whole stereo PCM block and never waits for downstream work.
func (e *Encoder) Submit(p []byte) error {
	if len(p) == 0 || len(p)%FrameBytes != 0 {
		return errors.New("PCM must contain whole 16-bit stereo frames")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return e.err
	}
	select {
	case <-e.done:
		return ErrClosed
	default:
	}
	if e.inputClosed {
		return ErrClosed
	}
	if len(p) > e.limit-e.stats.QueueBytes || len(e.queue) == cap(e.queue) {
		e.stats.Overruns++
		e.err = ErrOverflow
		e.cancel()
		return ErrOverflow
	}
	copyOfPCM := append([]byte(nil), p...)
	// An idle encoder has no progress obligation. Give its next block a fresh
	// deadline instead of treating the preceding idle time as an encoder stall.
	if e.stats.QueueBytes == 0 && e.stats.SubmittedBytes-e.submittedAtOutput < 32768 {
		e.lastOutput = time.Now()
	}
	e.stats.QueueBytes += len(p)
	e.stats.SubmittedBytes += uint64(len(p))
	if e.stats.QueueBytes > e.stats.HighWaterBytes {
		e.stats.HighWaterBytes = e.stats.QueueBytes
	}
	e.queue <- copyOfPCM
	return nil
}
func (e *Encoder) CloseInput() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.inputClosed {
		e.inputClosed = true
		e.lastOutput = time.Now()
		close(e.queue)
	}
}
func (e *Encoder) Stop()                 { e.cancel(); <-e.done }
func (e *Encoder) Done() <-chan struct{} { return e.done }
func (e *Encoder) Err() error            { e.mu.Lock(); defer e.mu.Unlock(); return e.err }
func (e *Encoder) Snapshot() Stats {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.stats
	s.QueueSeconds = float64(s.QueueBytes) / BytesPerSecond
	return s
}
func (e *Encoder) fail(err error) {
	e.mu.Lock()
	if e.err == nil {
		e.err = err
	}
	e.mu.Unlock()
	e.cancel()
}
func (e *Encoder) watch(ctx context.Context, timeout time.Duration) {
	interval := timeout / 4
	if interval > time.Second {
		interval = time.Second
	}
	if interval < time.Millisecond {
		interval = time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			e.mu.Lock()
			// Either FLAC encoder may hold an incomplete codec block during idle.
			pending := e.inputClosed || e.stats.QueueBytes > 0 || e.stats.SubmittedBytes-e.submittedAtOutput >= 32768
			stalled := pending && now.Sub(e.lastOutput) > timeout
			e.mu.Unlock()
			if stalled {
				e.fail(ErrStalled)
				return
			}
		}
	}
}

type progressWriter struct {
	encoder *Encoder
	sink    io.Writer
}

func (w *progressWriter) Write(p []byte) (int, error) {
	n, err := w.sink.Write(p)
	e := w.encoder
	e.mu.Lock()
	if n > 0 {
		if e.stats.EncodedBytes == 0 {
			e.stats.FirstOutputMillis = time.Since(e.started).Milliseconds()
		}
		e.stats.EncodedBytes += uint64(n)
		e.lastOutput = time.Now()
		e.submittedAtOutput = e.stats.SubmittedBytes
	}
	e.mu.Unlock()
	if err != nil {
		e.fail(fmt.Errorf("encoder output: %w", err))
	}
	return n, err
}

type tailWriter struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if len(p) >= w.limit {
		w.data = append(w.data[:0], p[len(p)-w.limit:]...)
		return n, nil
	}
	if excess := len(w.data) + len(p) - w.limit; excess > 0 {
		copy(w.data, w.data[excess:])
		w.data = w.data[:len(w.data)-excess]
	}
	w.data = append(w.data, p...)
	return n, nil
}
func (w *tailWriter) String() string { w.mu.Lock(); defer w.mu.Unlock(); return string(w.data) }
