package webui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/danielgary/shairport-sonos/internal/config"
)

const MaxEndpoints = 16

type Endpoint struct {
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	BootstrapIP string `json:"bootstrap_ip"`
	Enabled     bool   `json:"enabled"`
	Slot        int    `json:"slot"`
}
type Settings struct {
	Interface  string     `json:"interface"`
	LANAddress string     `json:"lan_address"`
	Endpoints  []Endpoint `json:"endpoints"`
}
type EndpointStatus struct {
	UUID            string `json:"uuid"`
	Name            string `json:"name"`
	State           string `json:"state"`
	Ready           bool   `json:"ready"`
	TargetAvailable bool   `json:"target_available"`
	LastError       string `json:"last_error,omitempty"`
	AirPlayPort     int    `json:"airplay_port"`
	AudioPort       int    `json:"audio_port"`
}
type Status struct {
	Ready      bool             `json:"ready"`
	Configured bool             `json:"configured"`
	LastError  string           `json:"last_error,omitempty"`
	Endpoints  []EndpointStatus `json:"endpoints"`
}
type DiscoveryProcess interface {
	Stop()
	Errors() <-chan error
}
type EndpointProcess interface {
	Stop()
	Snapshot() EndpointStatus
}
type Backend interface {
	Discovery(context.Context, config.Config) (DiscoveryProcess, error)
	Endpoint(context.Context, config.Config) (EndpointProcess, error)
}
type running struct {
	config  config.Config
	process EndpointProcess
}
type Manager struct {
	mu              sync.Mutex
	ctx             context.Context
	stateDir        string
	backend         Backend
	checkInterface  func(config.Config) error
	settings        Settings
	discovery       DiscoveryProcess
	discoveryCancel context.CancelFunc
	processes       map[string]running
	failures        map[string]string
	lastError       string
	closed          bool
	Errors          chan error
}

func NewManager(ctx context.Context, stateDir string, backend Backend) (*Manager, error) {
	if stateDir == "" {
		return nil, errors.New("state directory required")
	}
	if backend == nil {
		backend = ProcessBackend{}
	}
	m := &Manager{ctx: ctx, stateDir: stateDir, backend: backend, checkInterface: func(c config.Config) error { return c.CheckInterface() }, settings: Settings{Endpoints: []Endpoint{}}, processes: map[string]running{}, failures: map[string]string{}, Errors: make(chan error, 1)}
	f, err := os.Open(filepath.Join(stateDir, "web-config.json"))
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return nil, err
	}
	if len(b) > 65536 {
		return nil, errors.New("web configuration exceeds 64 KiB")
	}
	if err = json.Unmarshal(b, &m.settings); err != nil {
		return nil, fmt.Errorf("read web configuration: %w", err)
	}
	return m, nil
}
func (m *Manager) Config() Settings { m.mu.Lock(); defer m.mu.Unlock(); return clone(m.settings) }
func clone(s Settings) Settings     { s.Endpoints = append([]Endpoint{}, s.Endpoints...); return s }
func (m *Manager) endpointConfig(s Settings, e Endpoint) config.Config {
	c := config.Defaults()
	c.Receiver.Name = e.Name
	c.Receiver.Port = 5000 + e.Slot
	c.Receiver.UDPPortBase = 6001 + 10*e.Slot
	c.Receiver.LatencyOffsetSeconds = -1
	c.Target.UUID = e.UUID
	c.Target.BootstrapIP = e.BootstrapIP
	c.Target.RequireVisibleRoom = true
	c.Network.Interface = s.Interface
	c.Network.LANAddress = s.LANAddress
	c.Network.AudioPort = 8090 + e.Slot
	c.Network.Management = fmt.Sprintf("127.0.0.1:%d", 10090+e.Slot)
	c.Audio.FLACEncoding = "verbatim"
	c.Audio.FLACHeaderPaddingBytes = 65536
	sum := sha256.Sum256([]byte(e.UUID))
	c.Runtime.StateDir = filepath.Join(m.stateDir, "endpoints", hex.EncodeToString(sum[:]))
	c.Runtime.Socket = path.Join("/run/bridge", fmt.Sprintf("e%02d", e.Slot), "receiver.sock")
	c.Runtime.SharedDiscovery = true
	return c
}
func (m *Manager) normalize(s Settings, restore bool) (Settings, error) {
	if len(s.Endpoints) > MaxEndpoints {
		return s, fmt.Errorf("at most %d endpoints are supported", MaxEndpoints)
	}
	old := map[string]Endpoint{}
	used := map[int]bool{}
	for _, e := range m.settings.Endpoints {
		old[e.UUID] = e
		if e.Slot < 0 || e.Slot >= MaxEndpoints || used[e.Slot] {
			return s, errors.New("invalid stored endpoint slot")
		}
		used[e.Slot] = true
	}
	ids, names := map[string]bool{}, map[string]bool{}
	for i := range s.Endpoints {
		e := &s.Endpoints[i]
		e.UUID = strings.TrimPrefix(strings.TrimSpace(e.UUID), "uuid:")
		if ids[e.UUID] || names[strings.ToLower(e.Name)] {
			return s, errors.New("endpoint UUIDs and AirPlay names must be unique")
		}
		ids[e.UUID] = true
		names[strings.ToLower(e.Name)] = true
		if previous, ok := old[e.UUID]; ok {
			if previous.Name != e.Name {
				return s, errors.New("saved endpoint names are fixed to preserve receiver identity")
			}
			e.Slot = previous.Slot
		} else {
			e.Slot = -1
			for slot := 0; slot < MaxEndpoints; slot++ {
				if !used[slot] {
					e.Slot = slot
					used[slot] = true
					break
				}
			}
			if e.Slot < 0 {
				return s, errors.New("all endpoint slots are reserved; disable unused endpoints instead of replacing their identity")
			}
		}
		if err := m.endpointConfig(s, *e).Validate(); err != nil {
			return s, err
		}
	}
	// Retain disabled identities and their ports even if a client omits them.
	if !restore {
		for _, e := range m.settings.Endpoints {
			if !ids[e.UUID] {
				if names[strings.ToLower(e.Name)] {
					return s, errors.New("AirPlay name is reserved by a saved endpoint")
				}
				e.Enabled = false
				s.Endpoints = append(s.Endpoints, e)
			}
		}
	}
	if len(s.Endpoints) > MaxEndpoints {
		return s, errors.New("saved endpoint identity limit reached")
	}
	probe := m.endpointConfig(s, Endpoint{UUID: "RINCON_INTERFACE_CHECK", Name: "Interface check"})
	if err := probe.Validate(); err != nil {
		return s, err
	}
	if err := m.checkInterface(probe); err != nil {
		return s, err
	}
	return s, nil
}
func writeAtomic(filename string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(filename), ".save-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filename)
}
func (m *Manager) Apply(s Settings) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("manager is stopping")
	}
	normalized, err := m.normalize(clone(s), false)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(normalized, "", "  ")
	if err != nil {
		return err
	}
	if err = writeAtomic(filepath.Join(m.stateDir, "web-config.json"), data); err != nil {
		return err
	}
	m.reconcile(normalized)
	return nil
}

// Restore keeps the UI available if a saved network is no longer present.
func (m *Manager) Restore() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.settings.Interface == "" {
		return
	}
	s, err := m.normalize(clone(m.settings), true)
	if err != nil {
		m.lastError = err.Error()
		return
	}
	m.reconcile(s)
}
func (m *Manager) stopEndpoints() {
	var wg sync.WaitGroup
	for _, p := range m.processes {
		wg.Add(1)
		go func(p EndpointProcess) { defer wg.Done(); p.Stop() }(p.process)
	}
	wg.Wait()
	m.processes = map[string]running{}
}
func (m *Manager) reconcile(s Settings) {
	changedNetwork := m.settings.Interface != s.Interface || m.settings.LANAddress != s.LANAddress
	if changedNetwork {
		m.stopEndpoints()
		m.stopDiscovery()
	}
	m.settings = s
	m.lastError = ""
	m.failures = map[string]string{}
	wanted := map[string]Endpoint{}
	for _, e := range s.Endpoints {
		if e.Enabled {
			wanted[e.UUID] = e
		}
	}
	var stopped sync.WaitGroup
	for id, p := range m.processes {
		e, ok := wanted[id]
		if !ok || p.config != m.endpointConfig(s, e) || p.process.Snapshot().State == "failed" {
			stopped.Add(1)
			go func(p EndpointProcess) { defer stopped.Done(); p.Stop() }(p.process)
			delete(m.processes, id)
		}
	}
	stopped.Wait()
	if len(wanted) == 0 {
		m.stopDiscovery()
		return
	}
	if m.discovery == nil {
		c := m.endpointConfig(s, Endpoint{UUID: "RINCON_MANAGER", Name: "Sonos AirPlay Manager"})
		c.Runtime.StateDir = filepath.Join(m.stateDir, "discovery")
		d, err := m.backend.Discovery(m.ctx, c)
		if err != nil {
			m.lastError = err.Error()
			return
		}
		m.discovery = d
		watch, cancel := context.WithCancel(m.ctx)
		m.discoveryCancel = cancel
		go func() {
			select {
			case err := <-d.Errors():
				if err != nil && watch.Err() == nil {
					select {
					case m.Errors <- err:
					default:
					}
				}
			case <-watch.Done():
			}
		}()
	}
	for _, e := range s.Endpoints {
		if !e.Enabled {
			continue
		}
		if _, ok := m.processes[e.UUID]; ok {
			continue
		}
		c := m.endpointConfig(s, e)
		p, err := m.backend.Endpoint(m.ctx, c)
		if err != nil {
			m.failures[e.UUID] = err.Error()
			continue
		}
		m.processes[e.UUID] = running{c, p}
	}
}
func (m *Manager) Snapshot() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Status{Ready: !m.closed && m.settings.Interface != "" && m.lastError == "", Configured: m.settings.Interface != "", LastError: m.lastError, Endpoints: []EndpointStatus{}}
	for _, e := range m.settings.Endpoints {
		v := EndpointStatus{UUID: e.UUID, Name: e.Name, State: "disabled", AirPlayPort: 5000 + e.Slot, AudioPort: 8090 + e.Slot}
		if e.Enabled {
			if p, ok := m.processes[e.UUID]; ok {
				v = p.process.Snapshot()
				v.UUID = e.UUID
				v.Name = e.Name
				v.AirPlayPort = 5000 + e.Slot
				v.AudioPort = 8090 + e.Slot
			} else {
				v.State = "error"
				v.LastError = m.failures[e.UUID]
				if v.LastError == "" {
					v.LastError = m.lastError
				}
			}
			if !v.Ready {
				s.Ready = false
			}
		}
		s.Endpoints = append(s.Endpoints, v)
	}
	return s
}
func (m *Manager) stopDiscovery() {
	if m.discoveryCancel != nil {
		m.discoveryCancel()
		m.discoveryCancel = nil
	}
	if m.discovery != nil {
		m.discovery.Stop()
		m.discovery = nil
	}
}
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	m.stopEndpoints()
	m.stopDiscovery()
}
