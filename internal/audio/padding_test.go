package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/danielgary/shairport-sonos/internal/stream"
)

func TestHeaderPaddingBoundsBeforeProcessLaunch(t *testing.T) {
	for _, padding := range []int{-1, 65537} {
		_, err := Start(context.Background(), Options{Binary: "missing-encoder-must-not-run", QueueBytes: 4096, StallTimeout: time.Second, HeaderPaddingBytes: padding}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "header padding") {
			t.Fatalf("padding %d: %v", padding, err)
		}
	}
}

func TestRealFFmpegSilentHeaderPadding(t *testing.T) {
	encoderPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable; run codec test in built test container")
	}
	for _, padding := range []int{0, 8192, 65536} {
		t.Run(fmt.Sprint(padding), func(t *testing.T) {
			streams := stream.NewServer()
			generation, err := streams.NewGeneration(262144, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(streams)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer func() { cancel(); generation.Close(stream.ErrRetired); server.Close() }()
			var encoded, received latencyOutput
			encoder, err := Start(ctx, Options{Binary: encoderPath, QueueBytes: BytesPerSecond, StallTimeout: 3 * time.Second, HeaderPaddingBytes: padding}, io.MultiWriter(&encoded, generation))
			if err != nil {
				t.Fatal(err)
			}
			defer encoder.Stop()
			started := time.Now()
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			silence := make([]byte, 441*FrameBytes)
			requestDone := make(chan error, 1)
			var first64K time.Time
			var prebuffer stream.Stats
			for i := 0; i < 100; i++ {
				<-ticker.C
				if err = encoder.Submit(silence); err != nil {
					t.Fatal(err)
				}
				if i == 49 {
					prebuffer = generation.Snapshot()
					if prebuffer.ProducedBytes < uint64(padding) {
						t.Fatalf("padding not emitted during live prebuffer: %+v", prebuffer)
					}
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
						if padding == 65536 {
							probe := make([]byte, 65536)
							if _, err = io.ReadFull(response.Body, probe); err != nil {
								requestDone <- err
								return
							}
							first64K = time.Now()
							received.Write(probe)
						}
						_, err = io.Copy(&received, response.Body)
						requestDone <- err
					}()
				}
			}
			inputEOF := time.Now()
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
				t.Fatal("HTTP changed encoded bytes")
			}
			if padding == 65536 && (first64K.IsZero() || !first64K.Before(inputEOF)) {
				t.Fatal("64 KiB HTTP probe waited for input EOF")
			}
			if stats := generation.Snapshot(); stats.HighWaterBytes > 262144 || stats.ProducedBytes > uint64(padding+4096) {
				t.Fatalf("unexpected live silence buffer growth: %+v", stats)
			}
			verifyFLACPadding(t, received.data, padding)
			decoder := exec.Command(encoderPath, "-hide_banner", "-loglevel", "error", "-i", "pipe:0", "-f", "s16le", "-ar", "44100", "-ac", "2", "pipe:1")
			decoder.Stdin = bytes.NewReader(received.data)
			decoded, err := decoder.Output()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, make([]byte, 100*len(silence))) {
				t.Fatalf("padding changed audio samples: got %d bytes, want %d", len(decoded), 100*len(silence))
			}
			if padding == 65536 {
				t.Logf("500ms prebuffer=%d bytes; HTTP64KiB completed=%s; actual first encoded frame=%s", prebuffer.ProducedBytes, first64K.Sub(started), encoded.firstFrame.Sub(started))
			} else {
				t.Logf("500ms prebuffer=%d bytes; actual first encoded frame=%s", prebuffer.ProducedBytes, encoded.firstFrame.Sub(started))
			}
		})
	}
}

func verifyFLACPadding(t *testing.T, data []byte, wantPadding int) {
	t.Helper()
	if len(data) < 4 || string(data[:4]) != "fLaC" {
		t.Fatal("missing FLAC signature")
	}
	padding := 0
	sawInfo := false
	for offset := 4; ; {
		if len(data)-offset < 4 {
			t.Fatal("truncated FLAC metadata")
		}
		last := data[offset]&0x80 != 0
		kind := data[offset] & 0x7f
		length := int(data[offset+1])<<16 | int(data[offset+2])<<8 | int(data[offset+3])
		offset += 4
		if length > len(data)-offset {
			t.Fatal("metadata exceeds encoded stream")
		}
		payload := data[offset : offset+length]
		switch kind {
		case 0:
			if length != 34 {
				t.Fatal("invalid STREAMINFO length")
			}
			sawInfo = true
			packed := binary.BigEndian.Uint64(payload[10:18])
			if packed>>44 != 44100 || (packed>>41)&7 != 1 || (packed>>36)&31 != 15 {
				t.Fatal("incorrect stereo S16/44100 format")
			}
			if packed&((1<<36)-1) != 0 {
				t.Fatal("live stream claimed a finite sample count/duration")
			}
		case 1:
			padding += length
			if !bytes.Equal(payload, make([]byte, length)) {
				t.Fatal("padding contains nonzero data")
			}
		}
		offset += length
		if last {
			if len(data)-offset < 2 || data[offset] != 0xff || data[offset+1]&0xfc != 0xf8 {
				t.Fatal("metadata not followed by a FLAC audio frame")
			}
			break
		}
	}
	if !sawInfo || padding != wantPadding {
		t.Fatalf("STREAMINFO=%v padding=%d want=%d", sawInfo, padding, wantPadding)
	}
}
