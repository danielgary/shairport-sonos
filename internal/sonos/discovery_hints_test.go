package sonos

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscoveryHintValidation(t *testing.T) {
	for _, hints := range [][]string{{"speaker.local"}, {"http://192.0.2.1"}, {"192.0.2.1:1400"}, {"::ffff:192.0.2.1"}, {"2001:db8::1"}, {"0.0.0.0"}, {"224.0.0.1"}, {"127.0.0.1"}, {"192.0.2.1 "}, {"192.000.2.1"}, make([]string, 129)} {
		if err := ValidateDiscoveryHints(hints); err == nil {
			t.Fatalf("accepted invalid hints %v", hints)
		}
	}
	if err := ValidateDiscoveryHints([]string{"192.0.2.1", "198.51.100.2"}); err != nil {
		t.Fatal(err)
	}
}

func TestHintDiscoveryMergesVerifiedIDsAndFiltersSatellites(t *testing.T) {
	var descriptionCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			descriptionCalls.Add(1)
			id := "RINCON_HINT_PRIMARY"
			if r.URL.Path == "/satellite" {
				id = "RINCON_HINT_SAT"
			}
			fmt.Fprintf(w, `<root><device><UDN>uuid:%s</UDN><friendlyName>Hint test</friendlyName><serviceList><service><serviceType>urn:schemas-upnp-org:service:ZoneGroupTopology:1</serviceType><controlURL>/topology</controlURL></service></serviceList></device></root>`, id)
			return
		}
		if !strings.Contains(r.Header.Get("SOAPACTION"), "#GetZoneGroupState") {
			t.Error("unexpected transport mutation")
			http.Error(w, "unexpected action", 400)
			return
		}
		topology := `<ZoneGroups><ZoneGroup Coordinator="RINCON_HINT_PRIMARY"><ZoneGroupMember UUID="RINCON_HINT_PRIMARY"><Satellite UUID="RINCON_HINT_SAT"/></ZoneGroupMember></ZoneGroup></ZoneGroups>`
		fmt.Fprintf(w, "<Envelope><Body><GetZoneGroupStateResponse><ZoneGroupState>%s</ZoneGroupState></GetZoneGroupStateResponse></Body></Envelope>", xmlText(topology))
	}))
	defer server.Close()
	reader := func(ctx context.Context, client *http.Client, location string) (Device, error) {
		path := "/primary"
		if strings.Contains(location, "192.0.2.2:1400") {
			path = "/satellite"
		}
		if !strings.HasSuffix(location, ":1400/xml/device_description.xml") {
			t.Errorf("unexpected description route")
		}
		return describe(ctx, client, server.URL+path)
	}
	for _, ssdpFails := range []bool{false, true} {
		search := func(ctx context.Context, iface string) ([]Device, error) {
			if iface != "selected-lan" {
				t.Error("wrong interface")
			}
			if ssdpFails {
				return nil, errors.New("SSDP unavailable")
			}
			d, err := describe(ctx, httpClient(time.Second), server.URL+"/primary")
			return []Device{d}, err
		}
		rooms, err := discoverRoomsWithHints(context.Background(), "selected-lan", []string{"192.0.2.1", "192.0.2.1", "192.0.2.2"}, search, reader)
		if err != nil || len(rooms) != 1 || rooms[0].UUID != "RINCON_HINT_PRIMARY" {
			t.Fatalf("rooms=%v error=%v", rooms, err)
		}
	}
	if descriptionCalls.Load() != 5 {
		t.Fatalf("duplicate hints fetched: %d", descriptionCalls.Load())
	}
}

func TestHintDescriptionsBoundParallelismAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var active, maximum atomic.Int32
	entered := make(chan struct{}, 8)
	reader := func(ctx context.Context, _ *http.Client, _ string) (Device, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for {
			old := maximum.Load()
			if n <= old || maximum.CompareAndSwap(old, n) {
				break
			}
		}
		entered <- struct{}{}
		<-ctx.Done()
		return Device{}, ctx.Err()
	}
	done := make(chan []Device, 1)
	go func() { done <- hintDescriptions(ctx, make([]string, 128), reader) }()
	for i := 0; i < 8; i++ {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("parallel requests did not start")
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("description workers ignored cancellation")
	}
	if maximum.Load() != 8 || active.Load() != 0 {
		t.Fatalf("workers max=%d active=%d", maximum.Load(), active.Load())
	}
}

func TestHintDiscoveryCannotInventRoomsOnFailedDescriptions(t *testing.T) {
	search := func(context.Context, string) ([]Device, error) { return []Device{}, nil }
	var locations []string
	reader := func(_ context.Context, _ *http.Client, location string) (Device, error) {
		locations = append(locations, location)
		return Device{}, errors.New("no verified description")
	}
	rooms, err := discoverRoomsWithHints(context.Background(), "test", []string{"192.0.2.1"}, search, reader)
	if err == nil || rooms != nil {
		t.Fatalf("unverified room returned: %v %v", rooms, err)
	}
	if !reflect.DeepEqual(locations, []string{"http://192.0.2.1:1400/xml/device_description.xml"}) {
		t.Fatal(locations)
	}
}
