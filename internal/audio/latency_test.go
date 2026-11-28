package audio

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"github.com/danielgary/shairport-sonos/internal/stream"
)

// latencyOutput distinguishes actual FLAC frames from metadata/padding. It has
// one writer, and the test reads its results only after that writer has exited.
type latencyOutput struct {
	data       []byte
	firstWrite time.Time
	firstFrame time.Time
}

func (s *latencyOutput) Write(p []byte) (int, error) {
	if s.firstWrite.IsZero() {
		s.firstWrite = time.Now()
	}
	s.data = append(s.data, p...)
	if s.firstFrame.IsZero() && len(s.data) >= 4 && string(s.data[:4]) == "fLaC" {
		offset := 4
		for len(s.data)-offset >= 4 {
			last := s.data[offset]&0x80 != 0
			length := int(s.data[offset+1])<<16 | int(s.data[offset+2])<<8 | int(s.data[offset+3])
			offset += 4 + length
			if offset > len(s.data) {
				break
			}
			if last {
				if len(s.data) > offset+1 && s.data[offset] == 0xff && s.data[offset+1]&0xfc == 0xf8 {
					s.firstFrame = time.Now()
				}
				break
			}
		}
	}
	return len(p), nil
}

func TestRealFFmpegPacedHTTPStartup(t *testing.T) {
	binary, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable; run codec test in built test container")
	}
	streams := stream.NewServer()
	generation, err := streams.NewGeneration(1024*1024, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(streams)
	requestContext, cancelRequest := context.WithTimeout(context.Background(), 5*time.Second)
	defer func() { cancelRequest(); generation.Close(stream.ErrRetired); server.Close() }()
	var encoded, received latencyOutput
	requestDone := make(chan error, 1)
	go func() {
		request, err := http.NewRequestWithContext(requestContext, "GET", server.URL+generation.Path(), nil)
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
	encoder, err := Start(context.Background(), Options{Binary: binary, QueueBytes: BytesPerSecond, StallTimeout: 3 * time.Second, HeaderPaddingBytes: 8192}, io.MultiWriter(&encoded, generation))
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Stop()
	ticker := time.NewTicker(8 * time.Millisecond)
	defer ticker.Stop()
	pcm := make([]byte, 352*FrameBytes)
	for i := range pcm {
		pcm[i] = byte(i*31 + i/7)
	}
	var submitted bytes.Buffer
	// Shairport typically delivers 352-frame packets. Pacing catches buffering
	// hidden by the existing test that submits an entire signal in one burst.
	for i := 0; i < 125; i++ {
		<-ticker.C
		if err = encoder.Submit(pcm); err != nil {
			t.Fatal(err)
		}
		submitted.Write(pcm)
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
	if encoded.firstFrame.IsZero() || received.firstFrame.IsZero() {
		t.Fatal("missing FLAC audio frame")
	}
	// Generous scheduling allowance over the measured ~100ms encoder startup.
	// This still catches buffering until input EOF or a multi-second probe.
	if encoded.firstFrame.Sub(started) > 750*time.Millisecond || received.firstFrame.Sub(started) > 750*time.Millisecond {
		t.Fatalf("excessive local startup: encoder=%s HTTP=%s", encoded.firstFrame.Sub(started), received.firstFrame.Sub(started))
	}
	if !bytes.Equal(encoded.data, received.data) {
		t.Fatal("HTTP changed encoded frame continuity")
	}
	decoder := exec.Command(binary, "-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-f", "s16le", "-ar", "44100", "-ac", "2", "pipe:1")
	decoder.Stdin = bytes.NewReader(received.data)
	decoded, err := decoder.Output()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decoded, submitted.Bytes()) {
		t.Fatal("paced HTTP stream lost or changed PCM samples")
	}
	t.Logf("first encoded bytes=%s, first FLAC audio frame=%s, first HTTP audio frame=%s", encoded.firstWrite.Sub(started), encoded.firstFrame.Sub(started), received.firstFrame.Sub(started))
}
