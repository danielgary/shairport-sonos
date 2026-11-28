package sonos

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTopologyRoomVisibility(t *testing.T) {
	body := `<ZoneGroup Coordinator="RINCON_PRIMARY"><ZoneGroupMember UUID="uuid:RINCON_PRIMARY"><Satellite UUID="RINCON_REAR"/></ZoneGroupMember><ZoneGroupMember UUID="RINCON_HIDDEN" Invisible="1"/><ZoneGroupMember UUID="RINCON_SECOND" Invisible="0"/></ZoneGroup>`
	for _, document := range []string{"<ZoneGroups>" + body + "</ZoneGroups>", "<ZoneGroupState><ZoneGroups>" + body + "</ZoneGroups></ZoneGroupState>"} {
		got, err := topologyRoomVisibility(document)
		want := map[string]bool{"RINCON_PRIMARY": true, "RINCON_REAR": false, "RINCON_HIDDEN": false, "RINCON_SECOND": true}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("visibility=%v err=%v", got, err)
		}
	}
	for _, document := range []string{"", "<ZoneGroups>", "<ZoneGroups/>", `<unrelated><ZoneGroup><ZoneGroupMember UUID="RINCON_TEST"/></ZoneGroup></unrelated>`, `<ZoneGroups><ZoneGroup><ZoneGroupMember/></ZoneGroup></ZoneGroups>`} {
		if _, err := topologyRoomVisibility(document); err == nil {
			t.Fatalf("accepted invalid topology %q", document)
		}
	}
	// A satellite must remain hidden even if another entry claims it is visible.
	got, err := topologyRoomVisibility(`<ZoneGroups><ZoneGroup><ZoneGroupMember UUID="RINCON_PRIMARY"><Satellite UUID="RINCON_REAR"/></ZoneGroupMember><ZoneGroupMember UUID="RINCON_REAR"/></ZoneGroup></ZoneGroups>`)
	if err != nil || got["RINCON_REAR"] {
		t.Fatalf("satellite visible: %v %v", got, err)
	}
}

func TestDiscoverRoomsUsesVerifiedTopologyAndFailsClosed(t *testing.T) {
	var mu sync.Mutex
	fail := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fail || r.URL.Path == "/unreachable" {
			http.Error(w, "unavailable", 503)
			return
		}
		if !strings.Contains(r.Header.Get("SOAPACTION"), "#GetZoneGroupState") {
			t.Error("discovery attempted a different action")
			http.Error(w, "unexpected", 400)
			return
		}
		topology := `<ZoneGroups><ZoneGroup Coordinator="RINCON_A"><ZoneGroupMember UUID="RINCON_A"><Satellite UUID="RINCON_SAT"/></ZoneGroupMember><ZoneGroupMember UUID="RINCON_HIDDEN" Invisible="1"/><ZoneGroupMember UUID="RINCON_B"/></ZoneGroup></ZoneGroups>`
		fmt.Fprintf(w, "<Envelope><Body><GetZoneGroupStateResponse><ZoneGroupState>%s</ZoneGroupState></GetZoneGroupStateResponse></Body></Envelope>", xmlText(topology))
	}))
	defer server.Close()
	devices := []Device{}
	for _, id := range []string{"RINCON_A", "RINCON_SAT", "RINCON_HIDDEN", "RINCON_B"} {
		path := "/topology"
		if id == "RINCON_A" {
			path = "/unreachable"
		}
		devices = append(devices, Device{UUID: id, Services: map[string]Service{"ZoneGroupTopology": {Type: "urn:schemas-upnp-org:service:ZoneGroupTopology:1", ControlURL: server.URL + path}}})
	}
	rooms, err := discoverRooms(context.Background(), devices)
	if err != nil || len(rooms) != 2 || rooms[0].UUID != "RINCON_A" || rooms[1].UUID != "RINCON_B" {
		t.Fatalf("rooms=%v err=%v", rooms, err)
	}
	// A stale/unrelated description is not silently offered as another room.
	unknown := Device{UUID: "RINCON_UNKNOWN", Services: devices[1].Services}
	if _, err = discoverRooms(context.Background(), append(devices, unknown)); err == nil {
		t.Fatal("unverified device accepted")
	}
	mu.Lock()
	fail = true
	mu.Unlock()
	if rooms, err = discoverRooms(context.Background(), devices); err == nil || rooms != nil {
		t.Fatalf("topology outage returned rooms: %v %v", rooms, err)
	}
}

func TestVisibleRoomRequirementRejectsLaterBondingBeforeMutation(t *testing.T) {
	for _, hiddenMode := range []string{"satellite", "invisible"} {
		t.Run(hiddenMode, func(t *testing.T) {
			var mu sync.Mutex
			hidden := false
			mutations := 0
			uri := ""
			state := "STOPPED"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				action := strings.TrimSuffix(strings.Split(r.Header.Get("SOAPACTION"), "#")[1], `"`)
				fields := map[string]string{}
				switch action {
				case "GetZoneGroupState":
					member := `<ZoneGroupMember UUID="RINCON_TARGET"/>`
					if hidden && hiddenMode == "satellite" {
						member = `<ZoneGroupMember UUID="RINCON_PRIMARY"><Satellite UUID="RINCON_TARGET"/></ZoneGroupMember>`
					}
					if hidden && hiddenMode == "invisible" {
						member = `<ZoneGroupMember UUID="RINCON_PRIMARY"/><ZoneGroupMember UUID="RINCON_TARGET" Invisible="1"/>`
					}
					coordinator := "RINCON_TARGET"
					if hidden {
						coordinator = "RINCON_PRIMARY"
					}
					fields["ZoneGroupState"] = `<ZoneGroups><ZoneGroup Coordinator="` + coordinator + `">` + member + `</ZoneGroup></ZoneGroups>`
				case "GetMediaInfo":
					fields["CurrentURI"] = uri
				case "GetTransportInfo":
					fields["CurrentTransportState"] = state
				case "SetAVTransportURI":
					mutations++
					uri = "http://192.0.2.1/test.flac"
				case "Play":
					mutations++
					state = "PLAYING"
				default:
					mutations++
				}
				fmt.Fprintf(w, "<Envelope><Body><%sResponse>", action)
				for key, value := range fields {
					fmt.Fprintf(w, "<%s>%s</%s>", key, xmlText(value), key)
				}
				fmt.Fprintf(w, "</%sResponse></Body></Envelope>", action)
			}))
			defer server.Close()
			c := New(Config{UUID: "RINCON_TARGET", RequireVisibleRoom: true, Timeout: time.Second})
			c.cached = Device{UUID: "RINCON_TARGET", Services: map[string]Service{}}
			for _, service := range []string{"ZoneGroupTopology", "AVTransport", "RenderingControl"} {
				c.cached.Services[service] = Service{Type: "urn:schemas-upnp-org:service:" + service + ":1", ControlURL: server.URL}
			}
			c.cachedAt = time.Now()
			ctx := context.Background()
			if err := c.Start(ctx, 1, "http://192.0.2.1/test.flac", true); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			hidden = true
			before := mutations
			mu.Unlock()
			if _, err := c.Resolve(ctx); !errors.Is(err, ErrHiddenTarget) {
				t.Fatalf("resolve after bonding: %v", err)
			}
			retired := false
			if err := c.StopWithRetire(ctx, 1, func() { retired = true }); !errors.Is(err, ErrHiddenTarget) {
				t.Fatalf("stop after bonding: %v", err)
			}
			if retired {
				t.Fatal("hidden target authorized retirement callback")
			}
			if err := c.Start(ctx, 2, "http://192.0.2.1/new.flac", true); !errors.Is(err, ErrHiddenTarget) {
				t.Fatalf("fresh start on hidden room: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if mutations != before {
				t.Fatalf("hidden target received transport mutation: %d -> %d", before, mutations)
			}
		})
	}
}
