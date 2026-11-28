package sonos

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func discoveryTestSocket(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestDiscoveryRetriesAndFiltersDatagrams(t *testing.T) {
	server := discoveryTestSocket(t)
	client := discoveryTestSocket(t)
	result := make(chan error, 1)
	go func() {
		if err := server.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			result <- err
			return
		}
		buf := make([]byte, 4096)
		for attempt := 0; attempt < 3; attempt++ {
			n, peer, err := server.ReadFromUDP(buf)
			if err != nil {
				result <- err
				return
			}
			request := string(buf[:n])
			if !strings.Contains(request, "ST: urn:schemas-upnp-org:device:ZonePlayer:1\r\n") || !strings.HasSuffix(request, "\r\n\r\n") {
				result <- fmt.Errorf("malformed search: %q", request)
				return
			}
			// Deliberately lose two requests to model transient packet loss.
			if attempt != 2 {
				continue
			}
			for _, response := range []string{
				"not an SSDP reply",
				"HTTP/1.1 503 Unavailable\r\nLOCATION: http://127.0.0.1/rejected\r\n\r\n",
				"HTTP/1.1 200 OK\r\nlocation: http://127.0.0.1/synthetic\r\n\r\n",
				"HTTP/1.1 200 OK\r\nLOCATION: http://127.0.0.1/synthetic\r\n\r\n",
			} {
				if _, err := server.WriteToUDP([]byte(response), peer); err != nil {
					result <- err
					return
				}
			}
		}
		result <- nil
	}()
	locations, err := discoveryLocations(context.Background(), client, server.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if len(locations) != 1 || !locations["http://127.0.0.1/synthetic"] {
		t.Fatalf("unexpected locations: %v", locations)
	}
}

func TestDiscoveryCancellationAndSocketErrors(t *testing.T) {
	server := discoveryTestSocket(t)
	client := discoveryTestSocket(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		var buf [4096]byte
		_, _, _ = server.ReadFromUDP(buf[:])
		cancel()
	}()
	defer cancel()
	started := time.Now()
	_, err := discoveryLocations(ctx, client, server.LocalAddr().(*net.UDPAddr))
	if !errors.Is(err, context.Canceled) || time.Since(started) > time.Second {
		t.Fatalf("cancellation not prompt: %v", err)
	}
	closed := discoveryTestSocket(t)
	closed.Close()
	if _, err := discoveryLocations(context.Background(), closed, server.LocalAddr().(*net.UDPAddr)); err == nil {
		t.Fatal("closed socket incorrectly reported empty discovery success")
	}
}

func TestDescriptionPrefersRoomName(t *testing.T) {
	for _, room := range []string{"Synthetic Kitchen", ""} {
		t.Run(room, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `<root xmlns="urn:schemas-upnp-org:device-1-0"><device><UDN>uuid:RINCON_SYNTHETIC</UDN><friendlyName>Synthetic model identifier</friendlyName><roomName>%s</roomName></device></root>`, room)
			}))
			defer server.Close()
			device, err := describe(context.Background(), server.Client(), server.URL)
			if err != nil {
				t.Fatal(err)
			}
			want := room
			if want == "" {
				want = "Synthetic model identifier"
			}
			if device.Name != want {
				t.Fatalf("name = %q, want %q", device.Name, want)
			}
		})
	}
}
