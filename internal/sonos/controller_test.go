package sonos

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type simulator struct {
	mu                      sync.Mutex
	server                  *httptest.Server
	uri, state, coordinator string
	grouped, bonded         bool
	mutations               []string
	fail                    string
	dropReply               string
	delayReply              string
	replyDelay              time.Duration
	stopBarrier             <-chan struct{}
}

func newSimulator(t *testing.T) (*simulator, *Controller) {
	t.Helper()
	s := &simulator{state: "STOPPED", coordinator: "RINCON_TEST_A"}
	s.server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	c := New(Config{UUID: "uuid:RINCON_TEST_A", BootstrapIP: strings.TrimPrefix(s.server.URL, "http://"), Timeout: time.Second})
	return s, c
}
func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
func (s *simulator) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == "GET" {
		id, path := "RINCON_TEST_A", "/a/control"
		if r.URL.Path == "/b/desc" {
			id, path = "RINCON_TEST_B", "/b/control"
		}
		fmt.Fprintf(w, `<root><device><UDN>uuid:%s</UDN><friendlyName>Synthetic room</friendlyName><modelName>Simulator</modelName><softwareVersion>test</softwareVersion><serviceList>`, id)
		for _, name := range []string{"ZoneGroupTopology", "AVTransport", "RenderingControl", "GroupRenderingControl"} {
			fmt.Fprintf(w, `<service><serviceType>urn:schemas-upnp-org:service:%s:1</serviceType><controlURL>%s</controlURL></service>`, name, path)
		}
		fmt.Fprint(w, `</serviceList></device></root>`)
		return
	}
	action := strings.TrimSuffix(strings.Split(r.Header.Get("SOAPACTION"), "#")[1], `"`)
	fields := map[string]string{}
	d := xml.NewDecoder(r.Body)
	var key string
	for {
		tok, e := d.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			http.Error(w, e.Error(), 400)
			return
		}
		switch v := tok.(type) {
		case xml.StartElement:
			key = v.Name.Local
		case xml.CharData:
			fields[key] += string(v)
		}
	}
	if s.fail == action {
		w.WriteHeader(500)
		fmt.Fprint(w, `<Envelope><Body><Fault><detail><UPnPError><errorCode>701</errorCode><errorDescription>Transition unavailable</errorDescription></UPnPError></detail></Fault></Body></Envelope>`)
		return
	}
	result := map[string]string{}
	switch action {
	case "GetZoneGroupState":
		extra := ""
		if s.grouped {
			extra = fmt.Sprintf(`<ZoneGroupMember UUID="RINCON_TEST_B" Location="%s/b/desc" ZoneName="Other room"/>`, s.server.URL)
		}
		satellite := ""
		if s.bonded {
			satellite = `<Satellite UUID="RINCON_TEST_SATELLITE" Invisible="1"/>`
		}
		result["ZoneGroupState"] = fmt.Sprintf(`<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="%s"><ZoneGroupMember UUID="RINCON_TEST_A" Location="%s/xml/device_description.xml" ZoneName="Test room">%s</ZoneGroupMember>%s</ZoneGroup></ZoneGroups></ZoneGroupState>`, s.coordinator, s.server.URL, satellite, extra)
	case "GetMediaInfo":
		result["CurrentURI"] = s.uri
	case "GetTransportInfo":
		result["CurrentTransportState"] = s.state
	case "SetAVTransportURI":
		s.uri = fields["CurrentURI"]
		s.state = "STOPPED"
		s.mutations = append(s.mutations, r.URL.Path+":"+action)
	case "Play":
		s.state = "PLAYING"
		s.mutations = append(s.mutations, r.URL.Path+":"+action)
	case "Stop":
		if barrier := s.stopBarrier; barrier != nil {
			s.mu.Unlock()
			select {
			case <-barrier:
			case <-r.Context().Done():
				s.mu.Lock()
				return
			}
			s.mu.Lock()
		}
		s.state = "STOPPED"
		s.mutations = append(s.mutations, r.URL.Path+":"+action)
	default:
		s.mutations = append(s.mutations, r.URL.Path+":"+action)
	}
	if s.dropReply == action {
		s.dropReply = ""
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return
	}
	if s.delayReply == action {
		delay := s.replyDelay
		s.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			s.mu.Lock()
			return
		}
		s.mu.Lock()
	}
	fmt.Fprintf(w, "<Envelope><Body><%sResponse>", action)
	for k, v := range result {
		fmt.Fprintf(w, "<%s>%s</%s>", k, xmlText(v), k)
	}
	fmt.Fprintf(w, "</%sResponse></Body></Envelope>", action)
}
func (s *simulator) change(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }
func (s *simulator) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.mutations...)
}

func TestOrderedGenerationReset(t *testing.T) {
	s, c := newSimulator(t)
	ctx := context.Background()
	if e := c.Start(ctx, 1, "http://192.0.2.1/audio/one.flac", true); e != nil {
		t.Fatal(e)
	}
	if e := c.Reset(ctx, 1); e != nil {
		t.Fatal(e)
	}
	if e := c.Start(ctx, 2, "http://192.0.2.1/audio/two.flac", false); e != nil {
		t.Fatal(e)
	}
	if e := c.Stop(ctx, 1); !errors.Is(e, ErrStaleGeneration) {
		t.Fatalf("stale Stop: %v", e)
	}
	if e := c.Stop(ctx, 2); e != nil {
		t.Fatal(e)
	}
	got := strings.Join(s.calls(), ",")
	want := "/a/control:SetAVTransportURI,/a/control:Play,/a/control:Stop,/a/control:SetAVTransportURI,/a/control:Play,/a/control:Stop"
	if got != want {
		t.Fatalf("ordering:\n%s\nwant %s", got, want)
	}
}
func TestTakeoverAndUnexplainedPauseFailClosed(t *testing.T) {
	for _, state := range []string{"PAUSED_PLAYBACK", "STOPPED", "OTHER_URI"} {
		t.Run(state, func(t *testing.T) {
			s, c := newSimulator(t)
			ctx := context.Background()
			if e := c.Start(ctx, 1, "http://192.0.2.1/one", true); e != nil {
				t.Fatal(e)
			}
			s.change(func() {
				if state == "OTHER_URI" {
					s.uri = "http://192.0.2.2/someone-else"
				} else {
					s.state = state
				}
			})
			if _, e := c.Observe(ctx, 1); !errors.Is(e, ErrOwnershipLost) {
				t.Fatalf("Observe: %v", e)
			}
			if e := c.Stop(ctx, 1); !errors.Is(e, ErrOwnershipLost) {
				t.Fatalf("Stop: %v", e)
			}
			if e := c.Start(ctx, 1, "http://192.0.2.1/one", false); !errors.Is(e, ErrOwnershipLost) {
				t.Fatalf("retry: %v", e)
			}
			if len(s.calls()) != 2 {
				t.Fatalf("mutated taken over source: %v", s.calls())
			}
		})
	}
}
func TestGroupRefusalAndBondedPair(t *testing.T) {
	s, c := newSimulator(t)
	s.change(func() { s.grouped = true })
	if _, e := c.Resolve(context.Background()); !errors.Is(e, ErrGroupDisabled) {
		t.Fatal(e)
	}
	s.change(func() { s.grouped = false; s.bonded = true })
	target, e := c.Resolve(context.Background())
	if e != nil || target.Rooms != 1 {
		t.Fatalf("bonded pair: %+v %v", target, e)
	}
}
func TestCoordinatorChangeRevalidatesOwnership(t *testing.T) {
	s, c := newSimulator(t)
	c.config.AllowExistingGroup = true
	ctx := context.Background()
	if e := c.Start(ctx, 1, "http://192.0.2.1/one", true); e != nil {
		t.Fatal(e)
	}
	s.change(func() { s.grouped = true; s.coordinator = "RINCON_TEST_B" })
	if e := c.Volume(ctx, 1, -15); e != nil {
		t.Fatal(e)
	}
	calls := strings.Join(s.calls(), ",")
	if !strings.Contains(calls, "/b/control:SnapshotGroupVolume,/b/control:SetGroupVolume") {
		t.Fatalf("coordinator group volume: %s", calls)
	}
	s.change(func() { s.uri = "http://192.0.2.3/takeover" })
	before := len(s.calls())
	if e := c.Reset(ctx, 1); !errors.Is(e, ErrOwnershipLost) {
		t.Fatal(e)
	}
	if len(s.calls()) != before {
		t.Fatal("reset mutated new owner")
	}
}
func TestSOAPFailureCanRetryKnownPlayStage(t *testing.T) {
	s, c := newSimulator(t)
	s.change(func() { s.fail = "Play" })
	ctx := context.Background()
	e := c.Start(ctx, 1, "http://192.0.2.1/one", true)
	var fault *SOAPError
	if !errors.As(e, &fault) || fault.Code != "701" {
		t.Fatalf("SOAP fault: %v", e)
	}
	s.change(func() { s.fail = "" })
	if e = c.Start(ctx, 1, "http://192.0.2.1/one", false); e != nil {
		t.Fatal(e)
	}
	if calls := s.calls(); len(calls) != 2 || calls[0] != "/a/control:SetAVTransportURI" || calls[1] != "/a/control:Play" {
		t.Fatalf("retry restarted wrong stage: %v", calls)
	}
}
func TestCanceledOperationAndNoDefaultVolume(t *testing.T) {
	s, c := newSimulator(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if e := c.Start(ctx, 1, "http://192.0.2.1/one", true); e == nil {
		t.Fatal("canceled Start succeeded")
	}
	if len(s.calls()) != 0 {
		t.Fatal("canceled operation mutated speaker")
	}
	if e := c.Start(context.Background(), 1, "http://192.0.2.1/one", true); e != nil {
		t.Fatal(e)
	}
	if len(s.calls()) != 2 {
		t.Fatal("start unexpectedly sets volume")
	}
}
func TestLostSetReplyChecksOwnershipBeforeRetry(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		t.Run(fmt.Sprint(takeover), func(t *testing.T) {
			s, c := newSimulator(t)
			ctx := context.Background()
			s.change(func() { s.dropReply = "SetAVTransportURI" })
			if e := c.Start(ctx, 1, "http://192.0.2.1/one", true); e == nil {
				t.Fatal("lost reply was not reported")
			}
			if !c.AcquisitionAttempted(1) {
				t.Fatal("ambiguous acquisition must be recorded")
			}
			if takeover {
				s.change(func() { s.uri = "http://192.0.2.2/somebody-else" })
			}
			e := c.Start(ctx, 1, "http://192.0.2.1/one", false)
			if takeover {
				if !errors.Is(e, ErrOwnershipLost) {
					t.Fatalf("takeover: %v", e)
				}
				if len(s.calls()) != 1 {
					t.Fatal("retry overwrote takeover")
				}
			} else if e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestStopRetryDoesNotRepeatAppliedMutation(t *testing.T) {
	for _, mode := range []string{"lost_reply", "delayed_reply", "takeover", "paused", "new_coordinator_stopped"} {
		t.Run(mode, func(t *testing.T) {
			s, c := newSimulator(t)
			ctx := context.Background()
			if e := c.Start(ctx, 1, "http://192.0.2.1/stream/secret-token", true); e != nil {
				t.Fatal(e)
			}
			c.config.AllowExistingGroup = true
			if mode == "delayed_reply" {
				c.client.Timeout = 40 * time.Millisecond
				s.change(func() { s.delayReply = "Stop"; s.replyDelay = 150 * time.Millisecond })
			} else {
				s.change(func() { s.dropReply = "Stop" })
			}
			e := c.Reset(ctx, 1)
			if e == nil {
				t.Fatal("missing Stop reply must report ambiguity")
			}
			var action *ActionError
			if !errors.As(e, &action) || action.Action != "Stop" {
				t.Fatalf("missing action context: %v", e)
			}
			s.change(func() {
				switch mode {
				case "takeover":
					s.uri = "http://192.0.2.2/another-user"
				case "paused":
					s.state = "PAUSED_PLAYBACK"
				case "new_coordinator_stopped":
					s.grouped = true
					s.coordinator = "RINCON_TEST_B"
				}
			})
			retired := false
			e = c.ResetWithRetire(ctx, 1, func() { retired = true })
			if mode == "takeover" || mode == "paused" || mode == "new_coordinator_stopped" {
				if !errors.Is(e, ErrOwnershipLost) || retired {
					t.Fatalf("ownership change: err=%v retired=%t", e, retired)
				}
			} else {
				if e != nil || !retired {
					t.Fatalf("controlled retry: err=%v retired=%t", e, retired)
				}
			}
			stops := 0
			for _, call := range s.calls() {
				if strings.HasSuffix(call, ":Stop") {
					stops++
				}
			}
			if stops != 1 {
				t.Fatalf("applied Stop was sent %d times", stops)
			}
		})
	}
}

func TestStopRetiresHTTPBeforeWaitingForRenderer(t *testing.T) {
	s, c := newSimulator(t)
	ctx := context.Background()
	retireHTTP := make(chan struct{})
	rendererEOF := make(chan struct{})
	streamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "fLaC")
		w.(http.Flusher).Flush()
		select {
		case <-retireHTTP:
		case <-r.Context().Done():
		}
	}))
	defer streamServer.Close()
	res, e := http.Get(streamServer.URL)
	if e != nil {
		t.Fatal(e)
	}
	go func() { _, _ = io.Copy(io.Discard, res.Body); res.Body.Close(); close(rendererEOF) }()
	if e = c.Start(ctx, 1, streamServer.URL, true); e != nil {
		close(retireHTTP)
		t.Fatal(e)
	}
	s.change(func() { s.stopBarrier = rendererEOF })
	deadline, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if e = c.ResetWithRetire(deadline, 1, func() { close(retireHTTP) }); e != nil {
		t.Fatalf("Stop blocked behind a starved renderer HTTP read: %v", e)
	}
	select {
	case <-rendererEOF:
	default:
		t.Fatal("renderer did not observe HTTP completion")
	}
}

func TestTakeoverPreventsRetirementCallback(t *testing.T) {
	s, c := newSimulator(t)
	ctx := context.Background()
	if e := c.Start(ctx, 1, "http://192.0.2.1/one", true); e != nil {
		t.Fatal(e)
	}
	s.change(func() { s.uri = "http://192.0.2.2/another-user" })
	called := false
	if e := c.StopWithRetire(ctx, 1, func() { called = true }); !errors.Is(e, ErrOwnershipLost) || called {
		t.Fatalf("takeover retirement: %v called=%t", e, called)
	}
}

func TestWaitingForControllerHonorsDeadline(t *testing.T) {
	c := New(Config{})
	// A concurrent discovery/observation can own the serialization gate. Stop
	// must respect its deadline without waiting for that unrelated request.
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- c.Stop(ctx, 1) }()
	select {
	case e := <-finished:
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatalf("waiting Stop: %v", e)
		}
		var action *ActionError
		if !errors.As(e, &action) || action.Phase != "serialization" {
			t.Fatalf("missing lock wait context: %v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("Stop ignored its deadline while waiting for controller")
	}
	readDone := make(chan bool, 1)
	go func() { readDone <- c.AcquisitionAttempted(1) }()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		t.Fatal("acquisition bookkeeping waited for network serialization")
	}
	forgotten := make(chan struct{})
	go func() { c.Forget(); close(forgotten) }()
	select {
	case <-forgotten:
	case <-time.After(time.Second):
		t.Fatal("local revocation waited for network serialization")
	}
}

func TestForgetRevokesLeaseWithoutStoppingAnotherSource(t *testing.T) {
	s, c := newSimulator(t)
	ctx := context.Background()
	if e := c.Start(ctx, 1, "http://192.0.2.1/one", true); e != nil {
		t.Fatal(e)
	}
	c.Forget()
	if e := c.Reset(ctx, 1); !errors.Is(e, ErrOwnershipLost) {
		t.Fatalf("forgotten Reset: %v", e)
	}
	if e := c.Start(ctx, 1, "http://192.0.2.1/one", false); !errors.Is(e, ErrOwnershipLost) {
		t.Fatalf("forgotten retry: %v", e)
	}
	if len(s.calls()) != 2 {
		t.Fatalf("revoked lease mutated transport: %v", s.calls())
	}
	if e := c.Start(ctx, 2, "http://192.0.2.1/two", true); e != nil {
		t.Fatalf("fresh source cannot acquire new lease: %v", e)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestForgetDuringRequestRejectsItsCompletion(t *testing.T) {
	for _, action := range []string{"GetZoneGroupState", "SetAVTransportURI"} {
		t.Run(action, func(t *testing.T) {
			s, c := newSimulator(t)
			entered, release := make(chan struct{}), make(chan struct{})
			transport := c.client.Transport
			c.client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				res, e := transport.RoundTrip(r)
				if strings.Contains(r.Header.Get("SOAPACTION"), "#"+action+`"`) {
					close(entered)
					<-release
				}
				return res, e
			})
			done := make(chan error, 1)
			go func() { done <- c.Start(context.Background(), 1, "http://192.0.2.1/one", true) }()
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("request did not reach simulated completion barrier")
			}
			c.Forget()
			close(release)
			select {
			case e := <-done:
				if !errors.Is(e, ErrOwnershipLost) {
					t.Fatalf("revoked completion: %v", e)
				}
			case <-time.After(time.Second):
				t.Fatal("revoked request did not complete")
			}
			want := 0
			if action == "SetAVTransportURI" {
				want = 1
			}
			if len(s.calls()) != want {
				t.Fatalf("revoked request caused additional mutations: %v", s.calls())
			}
		})
	}
}

func TestSOAPUnexpectedResponseFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "<html>not a SOAP response</html>") }))
	defer server.Close()
	c := New(Config{})
	d := Device{Services: map[string]Service{"AVTransport": {Type: "urn:schemas-upnp-org:service:AVTransport:1", ControlURL: server.URL}}}
	if _, e := c.call(context.Background(), d, "AVTransport", "Play", instance(), arg("Speed", "1")); e == nil {
		t.Fatal("unexpected XML accepted as success")
	}
}

func TestMissingUUIDNeverDiscoversOrMutates(t *testing.T) {
	c := New(Config{})
	if _, e := c.Resolve(context.Background()); e == nil {
		t.Fatal("unconfigured target accepted")
	}
}
func TestDescriptionDerivesNestedControlURLs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<root><device><UDN>uuid:SYNTHETIC</UDN><deviceList><device><serviceList><service><serviceType>urn:schemas-upnp-org:service:AVTransport:1</serviceType><controlURL>relative/control</controlURL></service></serviceList></device></deviceList></device></root>`)
	}))
	defer server.Close()
	d, e := describe(context.Background(), server.Client(), server.URL+"/xml/description.xml")
	if e != nil {
		t.Fatal(e)
	}
	if d.Services["AVTransport"].ControlURL != server.URL+"/xml/relative/control" {
		t.Fatalf("bad service URL: %+v", d)
	}
}
