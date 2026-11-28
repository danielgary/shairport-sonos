package audio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestEncoderHelper(t *testing.T) {
	switch os.Getenv("AUDIO_TEST_HELPER") {
	case "echo":
		io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	case "fail":
		os.Stderr.Write(bytes.Repeat([]byte("encoder failure\n"), 10000))
		os.Exit(12)
	case "stall":
		time.Sleep(time.Hour)
		os.Exit(0)
	}
}
func helper(t *testing.T, mode string, limit int, timeout time.Duration, sink io.Writer) *Encoder {
	t.Helper()
	e, err := start(context.Background(), Options{QueueBytes: limit, StallTimeout: timeout}, sink, func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEncoderHelper$")
		cmd.Env = append(os.Environ(), "AUDIO_TEST_HELPER="+mode)
		return cmd
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Stop)
	return e
}
func wait(t *testing.T, e *Encoder) {
	t.Helper()
	select {
	case <-e.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("encoder failed to reap")
	}
}
func TestCopiesPCMAndDrains(t *testing.T) {
	var output bytes.Buffer
	e := helper(t, "echo", 1024, time.Second, &output)
	p := bytes.Repeat([]byte{7}, 512)
	if err := e.Submit(p); err != nil {
		t.Fatal(err)
	}
	for i := range p {
		p[i] = 0
	}
	e.CloseInput()
	wait(t, e)
	if e.Err() != nil {
		t.Fatal(e.Err())
	}
	if !bytes.Equal(output.Bytes(), bytes.Repeat([]byte{7}, 512)) {
		t.Fatal("PCM was not copied or drained")
	}
	s := e.Snapshot()
	if s.SubmittedBytes != 512 || s.EncodedBytes != 512 || s.QueueBytes != 0 || s.HighWaterBytes > 1024 {
		t.Fatalf("%+v", s)
	}
	if err := e.Submit(p); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
func TestRejectsMalformedAndOverflow(t *testing.T) {
	e := helper(t, "stall", 1024, time.Second, io.Discard)
	if err := e.Submit([]byte{1, 2, 3}); err == nil {
		t.Fatal("accepted partial frame")
	}
	if err := e.Submit(make([]byte, 1028)); !errors.Is(err, ErrOverflow) {
		t.Fatal(err)
	}
	wait(t, e)
	if !errors.Is(e.Err(), ErrOverflow) {
		t.Fatal(e.Err())
	}
	if s := e.Snapshot(); s.HighWaterBytes > 1024 || s.Overruns != 1 {
		t.Fatalf("%+v", s)
	}
}
func TestEncoderFailureConsumesBoundedStderr(t *testing.T) {
	e := helper(t, "fail", 1024, time.Second, io.Discard)
	wait(t, e)
	if e.Err() == nil {
		t.Fatal("lost exit error")
	}
	if len(e.Err().Error()) > 8500 {
		t.Fatal("unbounded stderr")
	}
}
func TestStallAndCancellation(t *testing.T) {
	e := helper(t, "stall", 1024*1024, 100*time.Millisecond, io.Discard)
	if err := e.Submit(make([]byte, 256*1024)); err != nil {
		t.Fatal(err)
	}
	wait(t, e)
	if !errors.Is(e.Err(), ErrStalled) {
		t.Fatal(e.Err())
	}
	e2 := helper(t, "stall", 1024, time.Second, io.Discard)
	start := time.Now()
	e2.Stop()
	if time.Since(start) > 3*time.Second {
		t.Fatal("slow cancellation")
	}
}

type brokenSink struct{}

func (brokenSink) Write([]byte) (int, error) { return 0, errors.New("sink failed") }
func TestOutputFailureCancelsChild(t *testing.T) {
	e := helper(t, "echo", 1024, time.Second, brokenSink{})
	if err := e.Submit(make([]byte, 512)); err != nil {
		t.Fatal(err)
	}
	wait(t, e)
	if e.Err() == nil {
		t.Fatal("lost output error")
	}
}

func TestHungEncoderAfterInputEOFIsReaped(t *testing.T) {
	e := helper(t, "stall", 1024, 100*time.Millisecond, io.Discard)
	if err := e.Submit(make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	e.CloseInput()
	wait(t, e)
	if !errors.Is(e.Err(), ErrStalled) {
		t.Fatal(e.Err())
	}
}

func TestIdleDoesNotConsumeNextBlockDeadline(t *testing.T) {
	e := helper(t, "stall", 1024*1024, 160*time.Millisecond, io.Discard)
	time.Sleep(220 * time.Millisecond)
	select {
	case <-e.Done():
		t.Fatal("idle encoder failed")
	default:
	}
	if err := e.Submit(make([]byte, 256*1024)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.Done():
		t.Fatal("preceding idle consumed new input stall budget")
	case <-time.After(60 * time.Millisecond):
	}
	wait(t, e)
	if !errors.Is(e.Err(), ErrStalled) {
		t.Fatal(e.Err())
	}
}

func TestTailWriterRetainsOnlyLastBytes(t *testing.T) {
	w := &tailWriter{limit: 8}
	w.Write([]byte("123456"))
	w.Write([]byte("7890"))
	if got := w.String(); got != "34567890" {
		t.Fatal(got)
	}
	w.Write([]byte("abcdefghijk"))
	if got := w.String(); got != "defghijk" {
		t.Fatal(got)
	}
}
func TestRealFFmpegLosslessContinuity(t *testing.T) {
	binary, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable; run codec test in built container")
	}
	pcm := make([]byte, BytesPerSecond*2)
	// Deterministic interleaved stereo signal with different left/right bytes.
	for i := range pcm {
		pcm[i] = byte((i*31 + i/7) % 251)
	}
	var flac bytes.Buffer
	e, err := Start(context.Background(), Options{Binary: binary, QueueBytes: len(pcm), StallTimeout: 5 * time.Second, HeaderPaddingBytes: 8192}, &flac)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Stop()
	if err = e.Submit(pcm); err != nil {
		t.Fatal(err)
	}
	// At least one audio frame must emerge while stdin stays open. A finite-file
	// round trip alone would not demonstrate a usable live encoder.
	deadline := time.Now().Add(3 * time.Second)
	for e.Snapshot().EncodedBytes < 10000 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if e.Snapshot().EncodedBytes < 10000 {
		t.Fatal("FFmpeg did not emit audio frames before input EOF")
	}
	e.CloseInput()
	wait(t, e)
	if e.Err() != nil {
		t.Fatal(e.Err())
	}
	if !bytes.HasPrefix(flac.Bytes(), []byte("fLaC")) {
		t.Fatal("not a FLAC stream")
	}
	decoder := exec.Command(binary, "-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-f", "s16le", "-ar", "44100", "-ac", "2", "pipe:1")
	decoder.Stdin = bytes.NewReader(flac.Bytes())
	decoded, err := decoder.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decoded, pcm) {
		t.Fatalf("sample discontinuity: got %d want %d bytes", len(decoded), len(pcm))
	}
}
