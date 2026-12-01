// Package supervisor starts required children in order and fails the service on
// child loss so the container restart policy can actually recover it.
package supervisor

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/danielgary/shairport-sonos/internal/config"
)

type Identity struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

func LoadIdentity(c config.Config) (Identity, error) {
	var id Identity
	path := filepath.Join(c.Runtime.StateDir, "identity.json")
	var data []byte
	fread, e := os.Open(path)
	if e == nil {
		data, e = io.ReadAll(io.LimitReader(fread, 4097))
		fread.Close()
		if e == nil && len(data) > 4096 {
			e = errors.New("stored receiver identity exceeds 4 KiB")
		}
	}
	if e == nil {
		if e = json.Unmarshal(data, &id); e != nil {
			return id, e
		}
		b, e := hex.DecodeString(id.ID)
		if e != nil || len(b) != 6 || id.Name != c.Receiver.Name {
			return id, errors.New("stored receiver identity invalid or receiver name changed; restore configuration or deliberately remove identity.json while stopped")
		}
		return id, nil
	}
	if !os.IsNotExist(e) {
		return id, e
	}
	if e = os.MkdirAll(c.Runtime.StateDir, 0700); e != nil {
		return id, e
	}
	var b [6]byte
	if _, e = rand.Read(b[:]); e != nil {
		return id, e
	}
	b[0] = (b[0] | 2) & 0xfe
	id = Identity{Name: c.Receiver.Name, ID: hex.EncodeToString(b[:])}
	data, _ = json.MarshalIndent(id, "", "  ")
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return id, e
	}
	_, e = f.Write(data)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	return id, e
}

type child struct {
	cmd  *exec.Cmd
	done chan struct{}
}
type Group struct {
	mu       sync.Mutex
	children []*child
	Errors   chan error
	stopping bool
}

func New() *Group { return &Group{Errors: make(chan error, 1)} }

const discoveryDirectory = "/run/bridge"
const discoveryBusAddress = "unix:path=/run/bridge/dbus.sock"

func discoveryEnvironment() []string {
	return append(os.Environ(), "DBUS_SYSTEM_BUS_ADDRESS="+discoveryBusAddress)
}

func (g *Group) launch(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Env = discoveryEnvironment()
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = 2 * time.Second
	if e := cmd.Start(); e != nil {
		return fmt.Errorf("start %s: %w", name, e)
	}
	c := &child{cmd: cmd, done: make(chan struct{})}
	g.mu.Lock()
	g.children = append(g.children, c)
	g.mu.Unlock()
	go func() {
		e := cmd.Wait()
		close(c.done)
		g.mu.Lock()
		stopping := g.stopping
		g.mu.Unlock()
		if !stopping {
			select {
			case g.Errors <- fmt.Errorf("required child %s exited: %v", name, e):
			default:
			}
		}
	}()
	return nil
}
func (g *Group) Start(ctx context.Context, c config.Config, id Identity) error {
	if !c.Runtime.SharedDiscovery {
		// Preserve the single-endpoint preflight before starting discovery.
		if _, err := checkReceiverAddress(c); err != nil {
			return err
		}
		if err := g.StartDiscovery(ctx, c, id); err != nil {
			return err
		}
	}
	return g.StartReceiver(ctx, c, id)
}

// StartDiscovery owns one private D-Bus and Avahi pair. Endpoint processes using
// SharedDiscovery must not start or stop this group themselves.
func (g *Group) StartDiscovery(ctx context.Context, c config.Config, id Identity) error {
	avahi, err := discoveryConfiguration(c, id)
	if err != nil {
		return err
	}
	if e := os.MkdirAll(discoveryDirectory, 0755); e != nil {
		return e
	}
	if e := os.WriteFile(filepath.Join(discoveryDirectory, "avahi-daemon.conf"), []byte(avahi), 0600); e != nil {
		return e
	}
	if e := g.launch("dbus-daemon", "--nofork", "--config-file=/etc/bridge/dbus.conf"); e != nil {
		return e
	}
	if e := g.waitFile(ctx, "/run/bridge/dbus.sock"); e != nil {
		return e
	}
	if e := g.launch("avahi-daemon", "--no-drop-root", "--no-chroot", "--file=/run/bridge/avahi-daemon.conf"); e != nil {
		return e
	}
	// Probe the actual bus registration; process existence is not readiness.
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		probe := exec.CommandContext(deadline, "dbus-send", "--system", "--print-reply", "--dest=org.freedesktop.Avahi", "/", "org.freedesktop.Avahi.Server.GetState")
		probe.Env = discoveryEnvironment()
		out, e := probe.Output()
		if e == nil && strings.Contains(string(out), "int32 2") {
			break
		}
		select {
		case e := <-g.Errors:
			return fmt.Errorf("discovery startup failed: %w; check UDP 5353 listeners (ss -ulpn 'sport = :5353'); shared hosts can explicitly enable BRIDGE_MDNS_ALLOW_OTHER_STACKS=true", e)
		case <-deadline.Done():
			return errors.New("Avahi not ready; check interface, UDP 5353 and existing host mDNS responder")
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}

func discoveryConfiguration(c config.Config, id Identity) (string, error) {
	allow := os.Getenv("BRIDGE_MDNS_ALLOW_OTHER_STACKS")
	if allow != "" && allow != "false" && allow != "true" {
		return "", errors.New("BRIDGE_MDNS_ALLOW_OTHER_STACKS must be true or false")
	}
	exclusive := "yes"
	publishAddresses := "yes"
	if allow == "true" {
		exclusive = "no"
		// The pinned Shairport publishes its configured address and per-port
		// hostname with AVAHI_PUBLISH_NO_REVERSE. Disable Avahi's automatic
		// records so it cannot compete for the existing host's reverse PTR.
		publishAddresses = "no"
		slog.Warn("mDNS coexistence enabled; verify source discovery on this host", "component", "supervisor", "interface", c.Network.Interface)
	}
	// use-ipv6=no only disables IPv6 sockets. Avahi otherwise still publishes
	// AAAA records over IPv4, which can send sources to an unbound IPv6 listener.
	return fmt.Sprintf("[server]\nhost-name=airplay-%s\nuse-ipv4=yes\nuse-ipv6=no\nallow-interfaces=%s\ndisallow-other-stacks=%s\n[wide-area]\nenable-wide-area=no\n[publish]\npublish-addresses=%s\npublish-aaaa-on-ipv4=no\npublish-workstation=no\n", id.ID, c.Network.Interface, exclusive, publishAddresses), nil
}

func writeReceiverConfiguration(c config.Config, id Identity) (string, error) {
	directory := filepath.Dir(c.Runtime.Socket)
	if err := os.MkdirAll(directory, 0755); err != nil {
		return "", err
	}
	path := filepath.Join(directory, "shairport-sync.conf")
	receiver := fmt.Sprintf("general = { name = %q; output_backend = \"bridge\"; mdns_backend = \"avahi\"; interface = %q; address = %q; port = %d; udp_port_base = %d; udp_port_range = 10; volume_control_profile = \"flat\"; audio_backend_latency_offset_in_seconds = %.6f; };\nbridge = { socket_path = %q; identity = %q; };\n", id.Name, c.Network.Interface, c.Network.LANAddress, c.Receiver.Port, c.Receiver.UDPPortBase, c.Receiver.LatencyOffsetSeconds, c.Runtime.Socket, id.ID)
	return path, os.WriteFile(path, []byte(receiver), 0600)
}

// StartReceiver starts one endpoint, using the shared private discovery bus.
// Its configuration lives beside its IPC socket so endpoints cannot overwrite
// each other's receiver configuration.
func (g *Group) StartReceiver(ctx context.Context, c config.Config, id Identity) error {
	address, err := checkReceiverAddress(c)
	if err != nil {
		return err
	}
	path, err := writeReceiverConfiguration(c, id)
	if err != nil {
		return err
	}
	if e := g.launch("shairport-sync", "-c", path); e != nil {
		return e
	}
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		conn, e := net.DialTimeout("tcp", address, 200*time.Millisecond)
		if e == nil {
			conn.Close()
			return nil
		}
		select {
		case e := <-g.Errors:
			return e
		case <-deadline.Done():
			return errors.New("Shairport did not open its AirPlay listener")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func checkReceiverAddress(c config.Config) (string, error) {
	address := net.JoinHostPort(c.Network.LANAddress, strconv.Itoa(c.Receiver.Port))
	check, err := net.Listen("tcp", address)
	if err != nil {
		return "", fmt.Errorf("AirPlay TCP %d bind conflict: %w", c.Receiver.Port, err)
	}
	check.Close()
	return address, nil
}
func (g *Group) waitFile(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		if _, e := os.Stat(path); e == nil {
			return nil
		}
		select {
		case e := <-g.Errors:
			return e
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", path, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}
func (g *Group) Stop() {
	g.mu.Lock()
	g.stopping = true
	children := append([]*child(nil), g.children...)
	g.mu.Unlock()
	for i := len(children) - 1; i >= 0; i-- {
		c := children[i]
		select {
		case <-c.done:
			continue
		default:
		}
		_ = c.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-c.done:
		case <-time.After(3 * time.Second):
			slog.Warn("forcing child exit", "component", "supervisor", "child", filepath.Base(c.cmd.Path))
			_ = c.cmd.Process.Kill()
			<-c.done
		}
	}
}
func Version(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var out limitedWriter
	cmd.Stdout = &out
	cmd.Stderr = &out
	e := cmd.Run()
	return strings.TrimSpace(string(out.data)), e
}

type limitedWriter struct{ data []byte }

func (w *limitedWriter) Write(p []byte) (int, error) {
	n := len(p)
	if len(w.data) < 2048 {
		remain := 2048 - len(w.data)
		if len(p) > remain {
			p = p[:remain]
		}
		w.data = append(w.data, p...)
	}
	return n, nil
}

var _ io.Writer = (*limitedWriter)(nil)
