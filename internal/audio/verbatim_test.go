package audio

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgary/shairport-sonos/internal/stream"
)

func TestReferenceFLACVerbatimPacedHTTP(t *testing.T) {
	flac, err := exec.LookPath("flac")
	if err != nil {
		t.Skip("reference FLAC unavailable; run in the pinned test container")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable for independent sample validation")
	}
	var silenceBytes int
	for _, kind := range []string{"silence", "signal", "low_bit_depth"} {
		t.Run(kind, func(t *testing.T) {
			streams := stream.NewServer()
			generation, err := streams.NewGeneration(262144, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(streams)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer func() { cancel(); generation.Close(stream.ErrRetired); server.Close() }()
			var encoded, received latencyOutput
			requestDone := make(chan error, 1)
			go func() {
				request, err := http.NewRequestWithContext(ctx, "GET", server.URL+generation.Path(), nil)
				if err != nil {
					requestDone <- err
					return
				}
				response, err := server.Client().Do(request)
				if err != nil {
					requestDone <- err
					return
				}
				defer response.Body.Close()
				_, err = io.Copy(&received, response.Body)
				requestDone <- err
			}()
			started := time.Now()
			encoder, err := Start(ctx, Options{Binary: ffmpeg, FLACBinary: flac, Verbatim: true, QueueBytes: BytesPerSecond, StallTimeout: 3 * time.Second, HeaderPaddingBytes: 65536}, io.MultiWriter(&encoded, generation))
			if err != nil {
				t.Fatal(err)
			}
			defer encoder.Stop()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			pcm := make([]byte, 441*FrameBytes)
			if kind != "silence" {
				for i := range pcm {
					pcm[i] = byte(i*31 + i/7)
				}
			}
			if kind == "low_bit_depth" {
				for i := 0; i < len(pcm); i += 2 {
					pcm[i] = 0
				}
			}
			var submitted bytes.Buffer
			var at500ms uint64
			for i := 0; i < 100; i++ {
				<-ticker.C
				if err = encoder.Submit(pcm); err != nil {
					t.Fatal(err)
				}
				submitted.Write(pcm)
				if i == 49 {
					at500ms = generation.Snapshot().ProducedBytes
				}
			}
			encoder.CloseInput()
			wait(t, encoder)
			if encoder.Err() != nil {
				t.Fatal(encoder.Err())
			}
			generation.Close(nil)
			if err = <-requestDone; err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(encoded.data, received.data) {
				t.Fatal("HTTP changed FLAC bytes")
			}
			if encoded.firstFrame.IsZero() || received.firstFrame.IsZero() || received.firstFrame.Sub(started) > 750*time.Millisecond {
				t.Fatal("missing prompt live FLAC frames")
			}
			verifyFLACPadding(t, received.data, 65536)
			decoder := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-f", "s16le", "-ar", "44100", "-ac", "2", "pipe:1")
			decoder.Stdin = bytes.NewReader(received.data)
			decoded, err := decoder.Output()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, submitted.Bytes()) {
				t.Fatal("verbatim encoding changed samples")
			}
			if kind == "silence" {
				silenceBytes = len(encoded.data)
				if silenceBytes < 240000 {
					t.Fatal("silence still compressed into tiny constant frames")
				}
			}
			if kind == "signal" && len(encoded.data) != silenceBytes {
				t.Fatalf("silence/full-depth signal sizes differ: %d/%d", silenceBytes, len(encoded.data))
			}
			// libFLAC still removes shared low zero bits losslessly. Do not claim
			// a universal fixed bitrate for deliberately reduced-depth material.
			if kind == "low_bit_depth" && len(encoded.data) >= silenceBytes {
				t.Fatal("expected reference codec's wasted-bit optimization")
			}
			// Reference analysis reports byte offsets/frame sizes only with a
			// seekable input. This is the same captured, unknown-length stream.
			capture := filepath.Join(t.TempDir(), "synthetic.flac")
			if err = os.WriteFile(capture, encoded.data, 0600); err != nil {
				t.Fatal(err)
			}
			analyzer := exec.Command(flac, "--silent", "--analyze", "--stdout", capture)
			analysis, err := analyzer.Output()
			if err != nil {
				t.Fatalf("reference decoder rejected stream: %v", err)
			}
			frames := regexp.MustCompile(`(?m)^frame=.*bits=(\d+).*blocksize=(\d+)`).FindAllStringSubmatch(string(analysis), -1)
			if len(frames) == 0 {
				t.Fatal("reference analysis did not report frame sizes")
			}
			totalSamples := 0
			for _, frame := range frames {
				bits, _ := strconv.Atoi(frame[1])
				samples, _ := strconv.Atoi(frame[2])
				if bits <= 0 || bits >= 32768*8 || samples > 1152 {
					t.Fatalf("unbounded frame: %v", frame)
				}
				totalSamples += samples
			}
			if totalSamples != 44100 || strings.Count(string(analysis), "type=VERBATIM") != 2*len(frames) {
				t.Fatalf("incorrect samples/subframe modes: samples=%d frames=%d", totalSamples, len(frames))
			}
			if encoder.Snapshot().HighWaterBytes > BytesPerSecond || generation.Snapshot().HighWaterBytes > 262144 {
				t.Fatal("input/output buffering exceeded limits")
			}
			t.Logf("encoded=%d bytes; at500ms=%d; first actual HTTP audio=%s; frames=%d", len(encoded.data), at500ms, received.firstFrame.Sub(started), len(frames))
		})
	}
}
