package webui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDiscoverySeedFileLimitsAndRefresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seeds.json")
	for _, body := range []string{"null", "{}", `["speaker.local"]`, `["192.0.2.1:1400"]`, `["::ffff:192.0.2.1"]`, `["192.0.2.1"] []`, strings.Repeat(" ", 65537)} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readDiscoverySeeds(path); err == nil {
			t.Fatalf("invalid seed file accepted (size %d)", len(body))
		}
	}
	many := make([]string, 129)
	for i := range many {
		many[i] = "192.0.2.1"
	}
	body, _ := json.Marshal(many)
	os.WriteFile(path, body, 0600)
	if _, err := readDiscoverySeeds(path); err == nil {
		t.Fatal("too many hints accepted")
	}
	for _, address := range []string{"192.0.2.1", "198.51.100.2"} {
		if err := os.WriteFile(path, []byte(`["`+address+`"]`), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readDiscoverySeeds(path)
		if err != nil || !reflect.DeepEqual(got, []string{address}) {
			t.Fatalf("stale/invalid hints: %v %v", got, err)
		}
	}
	if hints, err := readDiscoverySeeds(""); err != nil || len(hints) != 0 {
		t.Fatalf("optional seeds required: %v", err)
	}
	if _, err := readDiscoverySeeds(path + "-missing"); err == nil {
		t.Fatal("explicit missing seed file ignored")
	}
	if _, err := readDiscoverySeeds(filepath.Dir(path)); err == nil {
		t.Fatal("directory accepted as seeds")
	}
}

func TestDiscoverRouteReportsInvalidExplicitSeedFile(t *testing.T) {
	s, _ := serverForTest(t)
	s.discover = discoverWithSeeds
	t.Setenv("BRIDGE_DISCOVERY_SEEDS", filepath.Join(t.TempDir(), "missing.json"))
	w := serveRequest(s, webRequest("POST", "/api/discover", discoveryJSON))
	if w.Code != 502 || !strings.Contains(w.Body.String(), "BRIDGE_DISCOVERY_SEEDS") {
		t.Fatalf("missing configured seed file: %d %s", w.Code, w.Body.String())
	}
}
