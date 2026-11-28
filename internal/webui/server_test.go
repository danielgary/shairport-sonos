package webui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgary/shairport-sonos/internal/sonos"
)

const discoveryJSON = `{"interface":"eth0","lan_address":"192.0.2.10"}`

func serverForTest(t *testing.T) (*Server, *fakeBackend) {
	t.Helper()
	b := newFakeBackend()
	m := managerForTest(t, t.TempDir(), b)
	s := NewHandler(m).(*Server)
	s.interfaces = func() ([]Interface, error) { return []Interface{{Interface: "eth0", Address: "192.0.2.10"}}, nil }
	s.discover = func(context.Context, string) ([]sonos.Device, error) { return nil, nil }
	return s, b
}
func webRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, "http://127.0.0.1:8080"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Bridge-Request", "1")
	return r
}
func serveRequest(s *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestServerRoutesNeedNoLogin(t *testing.T) {
	s, _ := serverForTest(t)
	for _, route := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "/api/config", "", 200}, {"GET", "/api/status", "", 200},
		{"GET", "/api/interfaces", "", 200}, {"GET", "/readyz", "", 503},
		{"PUT", "/api/config", `{"interface":"eth0","lan_address":"192.0.2.10","endpoints":[]}`, 200},
		{"POST", "/api/discover", discoveryJSON, 200},
	} {
		w := serveRequest(s, webRequest(route.method, route.path, route.body))
		if w.Code != route.code || w.Header().Get("WWW-Authenticate") != "" {
			t.Fatalf("%s %s: %d %s", route.method, route.path, w.Code, w.Body.String())
		}
	}
}

func TestServerRejectsCrossOriginMissingIntentAndRebinding(t *testing.T) {
	s, b := serverForTest(t)
	for _, route := range []struct{ method, path, body string }{{"PUT", "/api/config", `{"interface":"eth0","lan_address":"192.0.2.10","endpoints":[]}`}, {"POST", "/api/discover", discoveryJSON}} {
		for _, origin := range []string{"http://attacker.example", "null", "ftp://127.0.0.1:8080", "http://127.0.0.1:8080/path", "http://user@127.0.0.1:8080", "http://127.0.0.1:8080?query", "http://127.0.0.1:8080#fragment"} {
			t.Run(route.path+origin, func(t *testing.T) {
				r := webRequest(route.method, route.path, route.body)
				r.Header.Set("Origin", origin)
				if w := serveRequest(s, r); w.Code != 403 {
					t.Fatalf("invalid origin accepted: %d", w.Code)
				}
			})
		}
		r := webRequest(route.method, route.path, route.body)
		r.Header.Del("X-Bridge-Request")
		if w := serveRequest(s, r); w.Code != 403 {
			t.Fatal("missing intent header accepted")
		}
		r = webRequest(route.method, route.path, route.body)
		r.Host = "rebind.attacker.example:8080"
		if w := serveRequest(s, r); w.Code != 403 {
			t.Fatal("DNS rebinding host accepted")
		}
	}
	if len(b.discoveries) != 0 || len(b.endpoints) != 0 || s.manager.Config().Interface != "" {
		t.Fatal("rejected request changed state")
	}
	r := webRequest("GET", "/api/config", "")
	r.Header.Set("Origin", "http://127.0.0.1:8080")
	if w := serveRequest(s, r); w.Code != 200 {
		t.Fatal("same-origin request rejected")
	}
}

func TestServerStrictBoundedJSONHasNoSideEffects(t *testing.T) {
	s, b := serverForTest(t)
	for _, route := range []struct{ method, path, valid string }{{"PUT", "/api/config", `{"interface":"eth0","lan_address":"192.0.2.10","endpoints":[]}`}, {"POST", "/api/discover", discoveryJSON}} {
		for name, body := range map[string]string{"malformed": "{", "unknown field": `{"unknown":true}`, "second value": route.valid + ` {}`, "oversized": strings.Repeat(" ", 65537) + route.valid, "empty": ""} {
			t.Run(route.path+name, func(t *testing.T) {
				if w := serveRequest(s, webRequest(route.method, route.path, body)); w.Code != 400 {
					t.Fatalf("invalid JSON accepted: %d", w.Code)
				}
			})
		}
		for _, kind := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
			r := webRequest(route.method, route.path, route.valid)
			r.Header.Set("Content-Type", kind)
			if w := serveRequest(s, r); w.Code != 400 {
				t.Fatal("non-JSON content accepted")
			}
		}
	}
	if len(b.discoveries) != 0 || len(b.endpoints) != 0 || s.manager.Config().Interface != "" {
		t.Fatal("invalid body changed runtime")
	}
}

func TestServerStaticAssetsAndHealthDoNotExposeSecrets(t *testing.T) {
	s, _ := serverForTest(t)
	for _, path := range []string{"/", "/app.js", "/style.css", "/healthz"} {
		r := webRequest("GET", path, "")
		w := serveRequest(s, r)
		if w.Code != 200 {
			t.Fatalf("public asset %s returned%d", path, w.Code)
		}
		if strings.Contains(w.Body.String(), s.manager.stateDir) {
			t.Fatal("public response exposed secret/private path")
		}
		if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Fatal("response lacks security headers")
		}
	}
	for _, path := range []string{"/web-config.json", "/.git/config", "/../web-config.json"} {
		r := webRequest("GET", path, "")
		if w := serveRequest(s, r); w.Code == 200 {
			t.Fatalf("private path accessible: %s", path)
		}
	}
	if w := serveRequest(s, webRequest("GET", "/readyz", "")); w.Code != 503 {
		t.Fatal("unconfigured manager falsely ready")
	}
	if w := serveRequest(s, webRequest("GET", "/api/status", "")); w.Code != 200 {
		t.Fatal("unconfigured status unavailable")
	}

}

func TestServerConfigurationRoundTripAndMethods(t *testing.T) {
	s, b := serverForTest(t)
	data, err := json.Marshal(settingsForTest(2))
	if err != nil {
		t.Fatal(err)
	}
	w := serveRequest(s, webRequest("PUT", "/api/config", string(data)))
	if w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	var saved Settings
	if err = json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Endpoints) != 2 || saved.Endpoints[0].Slot != 0 || saved.Endpoints[1].Slot != 1 || len(b.endpoints) != 2 {
		t.Fatal("configuration not applied/normalized")
	}
	if w = serveRequest(s, webRequest("GET", "/readyz", "")); w.Code != 200 {
		t.Fatal("configured healthy endpoints not ready")
	}
	for _, route := range []struct{ method, path string }{{"POST", "/api/config"}, {"GET", "/api/discover"}, {"POST", "/api/interfaces"}, {"POST", "/api/status"}, {"POST", "/readyz"}, {"PUT", "/healthz"}, {"POST", "/app.js"}} {
		if w := serveRequest(s, webRequest(route.method, route.path, "{}")); w.Code != 405 {
			t.Fatalf("unsupported method accepted: %s %s = %d", route.method, route.path, w.Code)
		}
	}
	if w := serveRequest(s, webRequest("GET", "/api/nonexistent", "")); w.Code != 404 {
		t.Fatal("unknown API routed to static content")
	}
}

func TestServerDiscoveryValidatesInterfaceAndNormalizesEmptyResults(t *testing.T) {
	s, _ := serverForTest(t)
	var calls int
	s.discover = func(ctx context.Context, iface string) ([]sonos.Device, error) {
		calls++
		if iface != "eth0" {
			t.Error("wrong selected interface")
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 8*time.Second || time.Until(deadline) <= 0 {
			t.Error("discovery deadline not bounded")
		}
		return nil, nil
	}
	for _, body := range []string{`{"interface":"eth9","lan_address":"192.0.2.10"}`, `{"interface":"eth0","lan_address":"192.0.2.11"}`} {
		if w := serveRequest(s, webRequest("POST", "/api/discover", body)); w.Code != 400 {
			t.Fatal("unavailable interface/address accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid interface triggered discovery")
	}
	w := serveRequest(s, webRequest("POST", "/api/discover", discoveryJSON))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" || calls != 1 {
		t.Fatalf("unexpected empty discovery: %d %s", w.Code, w.Body.String())
	}
	s.interfaces = func() ([]Interface, error) { return nil, errors.New("synthetic interface failure") }
	if w := serveRequest(s, webRequest("POST", "/api/discover", discoveryJSON)); w.Code != 500 {
		t.Fatal("interface failure hidden")
	}
}

func TestServerDiscoverySingleFlightReleasesOnCancellation(t *testing.T) {
	s, _ := serverForTest(t)
	entered := make(chan struct{})
	var calls atomic.Int32
	s.discover = func(ctx context.Context, _ string) ([]sonos.Device, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := webRequest("POST", "/api/discover", discoveryJSON).WithContext(ctx)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- serveRequest(s, first) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("discovery never started")
	}
	if w := serveRequest(s, webRequest("POST", "/api/discover", discoveryJSON)); w.Code != 409 || calls.Load() != 1 {
		t.Fatal("concurrent discovery not rejected")
	}
	cancel()
	select {
	case w := <-done:
		if w.Code != 502 {
			t.Fatal("canceled discovery not reported")
		}
	case <-time.After(time.Second):
		t.Fatal("request cancellation did not reach discovery")
	}
	if w := serveRequest(s, webRequest("POST", "/api/discover", discoveryJSON)); w.Code != 200 || calls.Load() != 2 {
		t.Fatal("scan guard leaked after cancellation")
	}
}
