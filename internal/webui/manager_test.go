package webui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielgary/shairport-sonos/internal/config"
)

type fakeDiscovery struct {
	mu     sync.Mutex
	stops  int
	errors chan error
}

func (d *fakeDiscovery) Stop()                { d.mu.Lock(); d.stops++; d.mu.Unlock() }
func (d *fakeDiscovery) Errors() <-chan error { return d.errors }
func (d *fakeDiscovery) stopCount() int       { d.mu.Lock(); defer d.mu.Unlock(); return d.stops }

type fakeEndpoint struct {
	mu          sync.Mutex
	config      config.Config
	stops       int
	stopEntered chan string
	stopRelease <-chan struct{}
}

func (p *fakeEndpoint) Stop() {
	p.mu.Lock()
	p.stops++
	p.mu.Unlock()
	if p.stopEntered != nil {
		p.stopEntered <- p.config.Target.UUID
	}
	if p.stopRelease != nil {
		<-p.stopRelease
	}
}
func (p *fakeEndpoint) Snapshot() EndpointStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	return EndpointStatus{State: "idle", Ready: p.stops == 0}
}
func (p *fakeEndpoint) stopCount() int { p.mu.Lock(); defer p.mu.Unlock(); return p.stops }

type fakeBackend struct {
	mu               sync.Mutex
	discoveries      []*fakeDiscovery
	discoveryConfigs []config.Config
	endpoints        map[string][]*fakeEndpoint
	discoveryError   error
	endpointErrors   map[string]error
	stopEntered      chan string
	stopRelease      <-chan struct{}
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{endpoints: map[string][]*fakeEndpoint{}, endpointErrors: map[string]error{}}
}
func (b *fakeBackend) Discovery(_ context.Context, c config.Config) (DiscoveryProcess, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.discoveryError != nil {
		return nil, b.discoveryError
	}
	d := &fakeDiscovery{errors: make(chan error, 1)}
	b.discoveries = append(b.discoveries, d)
	b.discoveryConfigs = append(b.discoveryConfigs, c)
	return d, nil
}
func (b *fakeBackend) Endpoint(_ context.Context, c config.Config) (EndpointProcess, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.endpointErrors[c.Target.UUID]; err != nil {
		return nil, err
	}
	p := &fakeEndpoint{config: c, stopEntered: b.stopEntered, stopRelease: b.stopRelease}
	b.endpoints[c.Target.UUID] = append(b.endpoints[c.Target.UUID], p)
	return p, nil
}
func (b *fakeBackend) started(id string) []*fakeEndpoint {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*fakeEndpoint(nil), b.endpoints[id]...)
}
func managerForTest(t *testing.T, directory string, b *fakeBackend) *Manager {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m, err := NewManager(ctx, directory, b)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	m.checkInterface = func(config.Config) error { return nil }
	t.Cleanup(func() { m.Close(); cancel() })
	return m
}
func settingsForTest(count int) Settings {
	s := Settings{Interface: "eth0", LANAddress: "192.0.2.10"}
	for i := 0; i < count; i++ {
		s.Endpoints = append(s.Endpoints, Endpoint{UUID: fmt.Sprintf("RINCON_SYNTHETIC%02d", i), Name: fmt.Sprintf("Synthetic room %d", i), Enabled: true, Slot: 15 - i})
	}
	return s
}
func applySettings(t *testing.T, m *Manager, s Settings) {
	t.Helper()
	if err := m.Apply(s); err != nil {
		t.Fatal(err)
	}
}
func readSaved(t *testing.T, directory string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, "web-config.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestManagerPreservesRunningEndpointsAndRestoresStableSlots(t *testing.T) {
	directory := t.TempDir()
	b := newFakeBackend()
	m := managerForTest(t, directory, b)
	one, both := settingsForTest(1), settingsForTest(2)
	firstID, secondID := both.Endpoints[0].UUID, both.Endpoints[1].UUID
	applySettings(t, m, one)
	first := b.started(firstID)[0]
	applySettings(t, m, both)
	if len(b.started(firstID)) != 1 || first.stopCount() != 0 || len(b.discoveries) != 1 {
		t.Fatal("adding a second endpoint restarted existing playback/discovery")
	}
	second := b.started(secondID)[0]
	if m.Config().Endpoints[0].Slot != 0 || m.Config().Endpoints[1].Slot != 1 {
		t.Fatal("client-provided slots were trusted")
	}
	for i, p := range []*fakeEndpoint{first, second} {
		c := p.config
		if c.Receiver.Port != 5000+i || c.Receiver.UDPPortBase != 6001+10*i || c.Network.AudioPort != 8090+i || c.Network.Management != fmt.Sprintf("127.0.0.1:%d", 10090+i) || c.Runtime.Socket != fmt.Sprintf("/run/bridge/e%02d/receiver.sock", i) || !c.Runtime.SharedDiscovery {
			t.Fatalf("incorrect endpoint isolation: %+v", c)
		}
	}
	if first.config.Runtime.StateDir == second.config.Runtime.StateDir || first.config.Runtime.Socket == second.config.Runtime.Socket {
		t.Fatal("endpoint identity or socket directories collided")
	}
	// Omitting a room disables it while retaining its identity and port slot.
	onlySecond := both
	onlySecond.Endpoints = append([]Endpoint(nil), both.Endpoints[1:]...)
	applySettings(t, m, onlySecond)
	if first.stopCount() != 1 || second.stopCount() != 0 || len(b.started(secondID)) != 1 {
		t.Fatal("disabling one room disturbed another")
	}
	saved := m.Config()
	if len(saved.Endpoints) != 2 {
		t.Fatal("omitted identity was discarded")
	}
	for _, e := range saved.Endpoints {
		if e.UUID == firstID && (e.Enabled || e.Slot != 0) {
			t.Fatal("disabled identity lost its slot")
		}
	}
	applySettings(t, m, both)
	if len(b.started(firstID)) != 2 || b.started(firstID)[1].config != first.config || len(b.started(secondID)) != 1 {
		t.Fatal("reenabling changed identity configuration or restarted unchanged room")
	}
	m.Close()
	restoredBackend := newFakeBackend()
	restored := managerForTest(t, directory, restoredBackend)
	restored.Restore()
	for _, id := range []string{firstID, secondID} {
		if got := restoredBackend.started(id); len(got) != 1 || got[0].config != b.started(id)[0].config {
			t.Fatalf("restart changed persistent identity/ports for %s", id)
		}
	}
	if !restored.Snapshot().Ready {
		t.Fatal("restored endpoints not ready")
	}
}

func TestManagerRejectsInvalidUpdatesWithoutPersistenceOrSideEffects(t *testing.T) {
	b := newFakeBackend()
	directory := t.TempDir()
	m := managerForTest(t, directory, b)
	baseline := settingsForTest(1)
	applySettings(t, m, baseline)
	saved, settings := string(readSaved(t, directory)), m.Config()
	tests := map[string]Settings{}
	duplicateID := settingsForTest(2)
	duplicateID.Endpoints[1].UUID = "uuid:" + duplicateID.Endpoints[0].UUID
	tests["canonical duplicate UUID"] = duplicateID
	duplicateName := settingsForTest(2)
	duplicateName.Endpoints[1].Name = strings.ToUpper(duplicateName.Endpoints[0].Name)
	tests["case insensitive duplicate name"] = duplicateName
	renamed := settingsForTest(1)
	renamed.Endpoints[0].Name = "Changed identity"
	tests["existing identity rename"] = renamed
	invalidID := settingsForTest(2)
	invalidID.Endpoints[1].UUID = "room-name"
	tests["invalid UUID"] = invalidID
	invalidName := settingsForTest(2)
	invalidName.Endpoints[1].Name = "Bad\nname"
	tests["invalid receiver name"] = invalidName
	tests["too many endpoints"] = settingsForTest(MaxEndpoints + 1)
	invalidLAN := settingsForTest(1)
	invalidLAN.LANAddress = "127.0.0.1"
	tests["unusable LAN"] = invalidLAN
	for name, candidate := range tests {
		t.Run(name, func(t *testing.T) {
			if err := m.Apply(candidate); err == nil {
				t.Fatal("accepted invalid update")
			}
			if string(readSaved(t, directory)) != saved || !reflect.DeepEqual(m.Config(), settings) {
				t.Fatal("invalid update changed saved settings")
			}
			if len(b.discoveries) != 1 || len(b.started(baseline.Endpoints[0].UUID)) != 1 || b.started(baseline.Endpoints[0].UUID)[0].stopCount() != 0 {
				t.Fatal("invalid update disturbed runtime")
			}
		})
	}
}

func TestManagerConfigurationAndStatusAreIndependentCopies(t *testing.T) {
	b := newFakeBackend()
	m := managerForTest(t, t.TempDir(), b)
	input := settingsForTest(1)
	applySettings(t, m, input)
	input.Endpoints[0].Name = "Caller mutation"
	c := m.Config()
	c.Endpoints[0].Name = "Snapshot mutation"
	c.Endpoints[0].Slot = 14
	s := m.Snapshot()
	s.Endpoints[0].Name = "Status mutation"
	s.Endpoints[0].Ready = false
	if got := m.Config(); got.Endpoints[0].Name != "Synthetic room 0" || got.Endpoints[0].Slot != 0 {
		t.Fatal("settings alias escaped")
	}
	if got := m.Snapshot(); !got.Ready || !got.Endpoints[0].Ready || got.Endpoints[0].Name != "Synthetic room 0" {
		t.Fatal("status alias escaped")
	}
}

func TestManagerReservesAllSixteenIdentitiesWithoutReusingOmittedSlots(t *testing.T) {
	b := newFakeBackend()
	directory := t.TempDir()
	m := managerForTest(t, directory, b)
	s := settingsForTest(MaxEndpoints)
	applySettings(t, m, s)
	ports, udpPorts, audioPorts, sockets, states := map[int]bool{}, map[int]bool{}, map[int]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range s.Endpoints {
		c := b.started(e.UUID)[0].config
		if ports[c.Receiver.Port] || audioPorts[c.Network.AudioPort] || sockets[c.Runtime.Socket] || states[c.Runtime.StateDir] {
			t.Fatal("endpoint resource collision at capacity")
		}
		ports[c.Receiver.Port], audioPorts[c.Network.AudioPort], sockets[c.Runtime.Socket], states[c.Runtime.StateDir] = true, true, true, true
		for port := c.Receiver.UDPPortBase; port < c.Receiver.UDPPortBase+10; port++ {
			if udpPorts[port] {
				t.Fatal("receiver UDP port ranges overlap")
			}
			udpPorts[port] = true
		}
	}
	saved := string(readSaved(t, directory))
	// A replacement must not steal an omitted room's persisted identity/ports.
	s.Endpoints[0] = Endpoint{UUID: "RINCON_NEWROOM", Name: "New room", Enabled: true}
	if err := m.Apply(s); err == nil {
		t.Fatal("reused reserved identity slot")
	}
	if string(readSaved(t, directory)) != saved || len(b.started("RINCON_NEWROOM")) != 0 {
		t.Fatal("slot exhaustion changed saved/runtime state")
	}
	for _, e := range m.Config().Endpoints {
		if b.started(e.UUID)[0].stopCount() != 0 {
			t.Fatal("slot exhaustion interrupted existing endpoint")
		}
	}
}

func TestManagerPersistenceFailureDoesNotReconcileRuntime(t *testing.T) {
	directory := t.TempDir()
	b := newFakeBackend()
	m := managerForTest(t, directory, b)
	applySettings(t, m, settingsForTest(1))
	before := m.Config()
	filename := filepath.Join(directory, "web-config.json")
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filename, 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.Apply(settingsForTest(2)); err == nil {
		t.Fatal("accepted failed configuration persistence")
	}
	if !reflect.DeepEqual(m.Config(), before) || len(b.endpoints) != 1 || b.started(before.Endpoints[0].UUID)[0].stopCount() != 0 {
		t.Fatal("persistence failure changed active settings/runtime")
	}
}

func TestManagerStartFailuresAreVisibleAndRetryable(t *testing.T) {
	for _, failure := range []string{"discovery", "endpoint"} {
		t.Run(failure, func(t *testing.T) {
			b := newFakeBackend()
			m := managerForTest(t, t.TempDir(), b)
			s := settingsForTest(2)
			if failure == "discovery" {
				b.discoveryError = errors.New("synthetic discovery unavailable")
			} else {
				b.endpointErrors[s.Endpoints[1].UUID] = errors.New("synthetic receiver start failed")
			}
			applySettings(t, m, s)
			status := m.Snapshot()
			if status.Ready || !status.Configured || status.Endpoints[1].State != "error" || status.Endpoints[1].LastError == "" {
				t.Fatalf("failure hidden: %+v", status)
			}
			if failure == "endpoint" && !status.Endpoints[0].Ready {
				t.Fatal("one receiver failure hid healthy endpoint")
			}
			b.discoveryError = nil
			delete(b.endpointErrors, s.Endpoints[1].UUID)
			applySettings(t, m, s)
			if !m.Snapshot().Ready || len(b.started(s.Endpoints[0].UUID)) != 1 || len(b.started(s.Endpoints[1].UUID)) != 1 {
				t.Fatal("retry did not recover only missing components")
			}
		})
	}
}

func TestManagerRejectsCorruptSavedSlotsAndOversizedConfiguration(t *testing.T) {
	for _, slots := range []string{"-1,1", "0,0", "0,16"} {
		t.Run(slots, func(t *testing.T) {
			directory := t.TempDir()
			values := strings.Split(slots, ",")
			data := fmt.Sprintf(`{"interface":"eth0","lan_address":"192.0.2.10","endpoints":[{"uuid":"RINCON_SYNTHETIC00","name":"Room 0","enabled":true,"slot":%s},{"uuid":"RINCON_SYNTHETIC01","name":"Room 1","enabled":true,"slot":%s}]}`, values[0], values[1])
			if err := os.WriteFile(filepath.Join(directory, "web-config.json"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			b := newFakeBackend()
			m := managerForTest(t, directory, b)
			m.Restore()
			if m.Snapshot().Ready || !strings.Contains(m.Snapshot().LastError, "slot") || len(b.discoveries) != 0 || len(b.endpoints) != 0 {
				t.Fatal("corrupt slots started runtime")
			}
			if string(readSaved(t, directory)) != data {
				t.Fatal("restore overwrote invalid configuration")
			}
		})
	}
	for _, data := range []string{strings.Repeat(" ", 65537), "{broken"} {
		directory := t.TempDir()
		if err := os.WriteFile(filepath.Join(directory, "web-config.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewManager(context.Background(), directory, newFakeBackend()); err == nil {
			t.Fatal("accepted oversized/malformed saved configuration")
		}
	}
}

func TestManagerRestoreUnavailableNetworkKeepsSettingsForRepair(t *testing.T) {
	directory := t.TempDir()
	first := managerForTest(t, directory, newFakeBackend())
	applySettings(t, first, settingsForTest(1))
	first.Close()
	b := newFakeBackend()
	m := managerForTest(t, directory, b)
	m.checkInterface = func(config.Config) error { return errors.New("saved interface unavailable") }
	m.Restore()
	if s := m.Snapshot(); s.Ready || !s.Configured || !strings.Contains(s.LastError, "interface unavailable") || len(b.discoveries) != 0 {
		t.Fatalf("unavailable network not reported: %+v", s)
	}
	m.checkInterface = func(config.Config) error { return nil }
	applySettings(t, m, m.Config())
	if !m.Snapshot().Ready {
		t.Fatal("network repair could not start saved endpoints")
	}
}

func TestManagerNetworkChangeRestartsDiscoveryAndAllEndpoints(t *testing.T) {
	b := newFakeBackend()
	m := managerForTest(t, t.TempDir(), b)
	s := settingsForTest(2)
	applySettings(t, m, s)
	oldDiscovery := b.discoveries[0]
	s.LANAddress = "192.0.2.11"
	applySettings(t, m, s)
	if len(b.discoveries) != 2 || oldDiscovery.stopCount() != 1 {
		t.Fatal("network change did not replace discovery")
	}
	for _, e := range s.Endpoints {
		p := b.started(e.UUID)
		if len(p) != 2 || p[0].stopCount() != 1 || p[1].config.Network.LANAddress != s.LANAddress || p[0].config.Runtime.StateDir != p[1].config.Runtime.StateDir {
			t.Fatal("network change lost identity or retained old endpoint")
		}
	}
}

func TestManagerCloseStopsEndpointsInParallelBeforeDiscovery(t *testing.T) {
	b := newFakeBackend()
	entered := make(chan string, 3)
	release := make(chan struct{})
	b.stopEntered = entered
	b.stopRelease = release
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	m := managerForTest(t, t.TempDir(), b)
	s := settingsForTest(3)
	applySettings(t, m, s)
	done := make(chan struct{})
	go func() { m.Close(); close(done) }()
	for i := 0; i < 3; i++ {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("endpoint shutdown serialized behind another endpoint")
		}
	}
	if b.discoveries[0].stopCount() != 0 {
		t.Fatal("discovery stopped before endpoints relinquished playback")
	}
	unblock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("manager shutdown failed to finish")
	}
	m.Close()
	for _, e := range s.Endpoints {
		if b.started(e.UUID)[0].stopCount() != 1 {
			t.Fatal("endpoint stopped more than once")
		}
	}
	if b.discoveries[0].stopCount() != 1 || m.Snapshot().Ready {
		t.Fatal("discovery not stopped exactly once")
	}
	if err := m.Apply(s); err == nil {
		t.Fatal("closed manager accepted a new runtime configuration")
	}
}
