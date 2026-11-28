// Command web-e2e checks real multi-endpoint process isolation inside an isolated
// Docker container. It never supplies PCM or requests Sonos playback.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/danielgary/shairport-sonos/internal/webui"
)

type child struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error
}

func main() {
	bridge := flag.String("bridge", "bridge", "bridge executable to test")
	iface := flag.String("interface", "eth0", "isolated container interface")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, 3*time.Minute)
	defer timeout()
	if err := run(ctx, *bridge, *iface); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}
	fmt.Println("PASS: web configuration, two real AirPlay listeners, crash recovery with orphan reaping, independent disable, persisted identities/ports and graceful process cleanup. No audible playback tested.")
}

func run(ctx context.Context, executable, iface string) (result error) {
	if _, err := os.Stat("/.dockerenv"); err != nil {
		return errors.New("run this helper inside an isolated Docker container, without host networking")
	}
	state, err := os.MkdirTemp("", "bridge-web-e2e-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(state)
	logfile, err := os.OpenFile(filepath.Join(state, "process.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer logfile.Close()
	defer func() {
		if result == nil {
			return
		}
		f, err := os.Open(logfile.Name())
		if err != nil {
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return
		}
		if info.Size() > 32768 {
			_, _ = f.Seek(-32768, io.SeekEnd)
		}
		_, _ = io.Copy(os.Stderr, io.LimitReader(f, 32768))
	}()
	var process *child
	defer func() {
		if process != nil {
			if err := process.stop(); result == nil && err != nil {
				result = err
			}
		}
	}()
	start := func() error {
		cmd := exec.Command(executable, "web", "--state-dir", state, "--listen", "127.0.0.1:18080")
		cmd.Stdout = logfile
		cmd.Stderr = logfile
		cmd.WaitDelay = 2 * time.Second
		if err := cmd.Start(); err != nil {
			return err
		}
		process = &child{cmd: cmd, done: make(chan struct{})}
		p := process
		go func() { p.err = cmd.Wait(); close(p.done) }()
		return waitUntil(ctx, 15*time.Second, func() error {
			select {
			case <-p.done:
				return fmt.Errorf("web process exited: %v", p.err)
			default:
			}
			return api(ctx, "GET", "/healthz", nil, nil)
		})
	}
	if err = start(); err != nil {
		return err
	}
	var interfaces []webui.Interface
	if err = api(ctx, "GET", "/api/interfaces", nil, &interfaces); err != nil {
		return err
	}
	address := ""
	for _, nic := range interfaces {
		if nic.Interface == iface {
			address = nic.Address
			break
		}
	}
	if address == "" {
		return fmt.Errorf("isolated interface %q unavailable in web API", iface)
	}
	settings := webui.Settings{Interface: iface, LANAddress: address, Endpoints: []webui.Endpoint{
		{UUID: "RINCON_WEB_E2E_ALPHA", Name: "Synthetic room Alpha", BootstrapIP: "127.0.0.1", Enabled: true},
		{UUID: "RINCON_WEB_E2E_BETA", Name: "Synthetic room Beta", BootstrapIP: "127.0.0.1", Enabled: true},
	}}
	if err = api(ctx, "PUT", "/api/config", settings, &settings); err != nil {
		return err
	}
	if len(settings.Endpoints) != 2 || settings.Endpoints[0].Slot != 0 || settings.Endpoints[1].Slot != 1 {
		return errors.New("web API did not assign two distinct stable slots")
	}
	if err = ready(ctx, true); err != nil {
		return err
	}
	for _, port := range []int{5000, 5001} {
		if err = waitOptions(ctx, address, port); err != nil {
			return err
		}
	}
	identities, err := readIdentities(state)
	if err != nil {
		return err
	}
	if len(identities) != 3 {
		return fmt.Errorf("expected discovery and two persistent receiver identities, got %d", len(identities))
	}
	if err = crashEndpoint(ctx, process.cmd.Process.Pid, address); err != nil {
		return err
	}
	settings.Endpoints[0].Enabled = false
	if err = api(ctx, "PUT", "/api/config", settings, &settings); err != nil {
		return err
	}
	if err = ready(ctx, false); err != nil {
		return err
	}
	if err = closed(address, 5000); err != nil {
		return err
	}
	if err = options(ctx, address, 5001); err != nil {
		return err
	}
	if err = process.stop(); err != nil {
		return err
	}
	process = nil
	if err = checkClosed(address); err != nil {
		return err
	}
	if err = start(); err != nil {
		return err
	}
	var restored webui.Settings
	if err = api(ctx, "GET", "/api/config", nil, &restored); err != nil {
		return err
	}
	if !reflect.DeepEqual(settings, restored) {
		return errors.New("restart changed saved endpoint settings or port slots")
	}
	if err = ready(ctx, false); err != nil {
		return err
	}
	if err = closed(address, 5000); err != nil {
		return err
	}
	if err = waitOptions(ctx, address, 5001); err != nil {
		return err
	}
	// Reenable the retained identity and prove it returns on the original port.
	restored.Endpoints[0].Enabled = true
	if err = api(ctx, "PUT", "/api/config", restored, &restored); err != nil {
		return err
	}
	if err = ready(ctx, true); err != nil {
		return err
	}
	if err = waitOptions(ctx, address, 5000); err != nil {
		return err
	}
	if err = options(ctx, address, 5001); err != nil {
		return err
	}
	after, err := readIdentities(state)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(identities, after) {
		return errors.New("restart/reenable replaced persistent receiver identity")
	}
	if err = process.stop(); err != nil {
		return err
	}
	process = nil
	return checkClosed(address)
}

func (p *child) stop() error {
	select {
	case <-p.done:
		if p.err != nil {
			return fmt.Errorf("web process exit: %w", p.err)
		}
		return nil
	default:
	}
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	select {
	case <-p.done:
		if p.err != nil {
			return fmt.Errorf("web process did not exit cleanly: %w", p.err)
		}
		return nil
	case <-time.After(50 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
		return errors.New("web process exceeded graceful shutdown deadline")
	}
}

func api(parent context.Context, method, path string, input, output any) error {
	var data []byte
	var err error
	if input != nil {
		data, err = json.Marshal(input)
		if err != nil {
			return err
		}
	}
	limit := 2 * time.Second
	if method == "PUT" {
		limit = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:18080"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Bridge-Request", "1")
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, response.StatusCode, body)
	}
	if output != nil {
		return json.NewDecoder(io.LimitReader(response.Body, 65536)).Decode(output)
	}
	return nil
}

func ready(ctx context.Context, firstEnabled bool) error {
	return waitUntil(ctx, 30*time.Second, func() error {
		var s webui.Status
		if err := api(ctx, "GET", "/api/status", nil, &s); err != nil {
			return err
		}
		if !s.Ready || len(s.Endpoints) != 2 {
			return fmt.Errorf("endpoints not ready: %+v", s)
		}
		for _, e := range s.Endpoints {
			if e.UUID == "RINCON_WEB_E2E_ALPHA" && !firstEnabled {
				if e.State != "disabled" {
					return fmt.Errorf("first endpoint not disabled: %+v", e)
				}
				continue
			}
			if !e.Ready {
				return fmt.Errorf("receiver not ready: %+v", e)
			}
		}
		return nil
	})
}
func waitUntil(parent context.Context, duration time.Duration, check func() error) error {
	ctx, cancel := context.WithTimeout(parent, duration)
	defer cancel()
	for {
		err := check()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("deadline waiting for condition: %w (last check: %v)", ctx.Err(), err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}
func options(ctx context.Context, address string, port int) error {
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(address, fmt.Sprint(port)))
	if err != nil {
		return err
	}
	defer conn.Close()
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancel()
	deadline := time.Now().Add(2 * time.Second)
	if parentDeadline, ok := ctx.Deadline(); ok && parentDeadline.Before(deadline) {
		deadline = parentDeadline
	}
	_ = conn.SetDeadline(deadline)
	if _, err = fmt.Fprint(conn, "OPTIONS * RTSP/1.0\r\nCSeq: 1\r\n\r\n"); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 4096)).ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "RTSP/1.0 200") {
		return fmt.Errorf("receiver port%d OPTIONS failed: %s", port, line)
	}
	return nil
}

// The supervisor's initial TCP accept probe can precede RTSP readiness. Retry
// only transport failures for newly started receivers; an invalid RTSP response
// remains a failure, and probes of established/unaffected receivers stay strict.
func waitOptions(parent context.Context, address string, port int) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	for {
		err := options(ctx, address, port)
		if err == nil {
			return nil
		}
		var networkError *net.OpError
		if !errors.As(err, &networkError) && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("receiver port%d RTSP readiness: %w (last check: %v)", port, ctx.Err(), err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func closed(address string, port int) error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(address, fmt.Sprint(port)), 200*time.Millisecond)
	if err == nil {
		conn.Close()
		return fmt.Errorf("listener %s:%d survived shutdown", address, port)
	}
	return nil
}
func checkClosed(address string) error {
	for _, port := range []int{5000, 5001, 8090, 8091} {
		if err := closed(address, port); err != nil {
			return err
		}
	}
	for _, port := range []int{10090, 10091, 18080} {
		if err := closed("127.0.0.1", port); err != nil {
			return err
		}
	}
	conn, err := net.DialTimeout("unix", "/run/bridge/dbus.sock", 200*time.Millisecond)
	if err == nil {
		conn.Close()
		return errors.New("private discovery bus survived manager shutdown")
	}
	return nil
}
func readIdentities(directory string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || entry.Name() != "identity.json" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		out[relative] = string(b)
		return nil
	})
	return out, err
}

type procIdentity struct {
	pid, parent int
	startTicks  string
}

// Process selection uses exact test-owned configuration paths, parentage and
// start times. Never kill by process name or a broad command-line substring.
func findProcess(arguments ...string) (procIdentity, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return procIdentity{}, err
	}
	var found procIdentity
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		directory := filepath.Join("/proc", entry.Name())
		cmdline, err := os.ReadFile(filepath.Join(directory, "cmdline"))
		if err != nil {
			continue
		}
		args := strings.Split(strings.TrimSuffix(string(cmdline), "\x00"), "\x00")
		// binfmt/QEMU may prepend its executable and repeat the guest executable.
		// Match complete argument tokens at the end, never a substring; the
		// caller additionally verifies manager parentage and process start time.
		if len(args) <= len(arguments) || !reflect.DeepEqual(args[len(args)-len(arguments):], arguments) {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(directory, "stat"))
		if err != nil {
			continue
		}
		end := strings.LastIndexByte(string(stat), ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(stat)[end+1:])
		if len(fields) < 20 {
			continue
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		if found.pid != 0 {
			return procIdentity{}, errors.New("multiple processes share the test endpoint configuration")
		}
		found = procIdentity{pid: pid, parent: parent, startTicks: fields[19]}
	}
	if found.pid == 0 {
		return found, fmt.Errorf("test endpoint process not found: %v", arguments)
	}
	return found, nil
}

func crashEndpoint(ctx context.Context, managerPID int, address string) error {
	firstArgs := []string{"run", "--config", "/run/bridge/e00/endpoint.yaml"}
	secondArgs := []string{"run", "--config", "/run/bridge/e01/endpoint.yaml"}
	first, err := findProcess(firstArgs...)
	if err != nil {
		return err
	}
	second, err := findProcess(secondArgs...)
	if err != nil {
		return err
	}
	receiver, err := findProcess("-c", "/run/bridge/e00/shairport-sync.conf")
	if err != nil {
		return err
	}
	if first.parent != managerPID || second.parent != managerPID || receiver.parent != first.pid {
		return errors.New("refusing crash injection: endpoint/receiver parentage differs from the test manager")
	}
	current, err := findProcess(firstArgs...)
	if err != nil || current != first {
		return errors.New("refusing crash injection: endpoint identity changed before SIGKILL")
	}
	p, err := os.FindProcess(first.pid)
	if err != nil {
		return err
	}
	// On the Linux Docker test host, Process.Kill sends SIGKILL.
	err = p.Kill()
	_ = p.Release()
	if err != nil {
		return err
	}
	if err = waitUntil(ctx, 20*time.Second, func() error {
		replacement, err := findProcess(firstArgs...)
		if err != nil {
			return err
		}
		if replacement.pid == first.pid || replacement.parent != managerPID {
			return errors.New("endpoint has not restarted under its manager")
		}
		other, err := findProcess(secondArgs...)
		if err != nil {
			return err
		}
		if other != second {
			return errors.New("crashing the first endpoint restarted the second")
		}
		// An orphaned zombie still has a /proc entry. Require actual reaping by
		// the container init, not merely loss of the receiver's listening socket.
		if _, err = os.Stat(filepath.Join("/proc", strconv.Itoa(receiver.pid))); !os.IsNotExist(err) {
			return fmt.Errorf("orphaned receiver PID %d has not been reaped", receiver.pid)
		}
		var status webui.Status
		if err = api(ctx, "GET", "/api/status", nil, &status); err != nil {
			return err
		}
		if !status.Ready {
			return errors.New("restarted endpoint is not ready")
		}
		return options(ctx, address, 5000)
	}); err != nil {
		return fmt.Errorf("endpoint hard-crash recovery: %w", err)
	}
	return options(ctx, address, 5001)
}
