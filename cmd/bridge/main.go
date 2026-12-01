package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/danielgary/shairport-sonos/internal/bridge"
	"github.com/danielgary/shairport-sonos/internal/config"
	"github.com/danielgary/shairport-sonos/internal/ipc"
	"github.com/danielgary/shairport-sonos/internal/sonos"
	"github.com/danielgary/shairport-sonos/internal/supervisor"
)

func main() {
	if e := execute(os.Args[1:]); e != nil {
		slog.Error("command failed", "component", "cli", "error", e)
		os.Exit(1)
	}
}
func execute(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: bridge web|web-status|run|discover|interfaces|network|validate|doctor|status|synthetic|version [flags]")
	}
	if args[0] == "version" {
		fmt.Printf("bridge dev; Go %s; receiver classic; PCM S16LE/44100/stereo; FLAC\n", runtime.Version())
		return nil
	}
	if args[0] == "web" || args[0] == "web-status" {
		return executeWeb(args)
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	path := flags.String("config", "config.yaml", "validated YAML configuration")
	iface := flags.String("interface", "", "discovery LAN interface")
	seconds := flags.Int("seconds", 10, "synthetic audio duration")
	confirm := flags.Bool("confirm-target", false, "explicitly permit synthetic playback on configured Sonos target")
	if e := flags.Parse(args[1:]); e != nil {
		return e
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if args[0] == "interfaces" {
		return interfaces()
	}
	if args[0] == "discover" {
		if *iface == "" {
			return errors.New("discover requires --interface LAN_INTERFACE")
		}
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		ds, e := sonos.Discover(ctx, *iface)
		if e != nil {
			return e
		}
		return json.NewEncoder(os.Stdout).Encode(ds)
	}
	c, e := config.Load(*path)
	if e != nil {
		return e
	}
	level := slog.LevelInfo
	if c.Runtime.Debug {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})).With("logical_target", c.Target.UUID))
	switch args[0] {
	case "network":
		return json.NewEncoder(os.Stdout).Encode(struct {
			LANAddress string `json:"lan_address"`
			AudioPort  int    `json:"audio_port"`
		}{c.Network.LANAddress, c.Network.AudioPort})
	case "validate":
		return c.CheckInterface()
	case "run":
		return run(ctx, c)
	case "status":
		return status(ctx, c)
	case "doctor":
		return doctor(ctx, c)
	case "synthetic":
		if !*confirm {
			return errors.New("synthetic requires --confirm-target and a configured UUID; this starts playback on that target")
		}
		if *seconds < 1 || *seconds > 14400 {
			return errors.New("seconds must be 1..14400")
		}
		return synthetic(ctx, c, *seconds)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// interfaces exposes the actual receiver namespace, including on mirrored WSL.
func interfaces() error {
	type address struct {
		Interface string `json:"interface"`
		Address   string `json:"address"`
	}
	result := []address{}
	nics, err := net.Interfaces()
	if err != nil {
		return err
	}
	for _, nic := range nics {
		if nic.Flags&net.FlagUp == 0 || nic.Flags&net.FlagLoopback != 0 || nic.Flags&net.FlagMulticast == 0 {
			continue
		}
		addresses, err := nic.Addrs()
		if err != nil {
			return err
		}
		for _, addr := range addresses {
			ip, _, err := net.ParseCIDR(addr.String())
			if err == nil && ip.To4() != nil && ip.IsGlobalUnicast() {
				result = append(result, address{nic.Name, ip.String()})
			}
		}
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
func controller(c config.Config) *sonos.Controller {
	return sonos.New(sonos.Config{UUID: c.Target.UUID, BootstrapIP: c.Target.BootstrapIP, Interface: c.Network.Interface, AllowExistingGroup: c.Target.AllowExistingGroup, RequireVisibleRoom: c.Target.RequireVisibleRoom, Timeout: 3 * time.Second, CacheTTL: 30 * time.Second})
}
func status(ctx context.Context, c config.Config) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+c.Network.Management+"/status", nil)
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	res, e := client.Do(req)
	if e != nil {
		return e
	}
	defer res.Body.Close()
	data, e := io.ReadAll(io.LimitReader(res.Body, 65536))
	if e != nil {
		return e
	}
	fmt.Println(string(data))
	var v bridge.Status
	if e = json.Unmarshal(data, &v); e != nil {
		return e
	}
	if !v.Ready {
		return errors.New("service not ready")
	}
	return nil
}
func run(ctx context.Context, c config.Config) error {
	if e := c.CheckInterface(); e != nil {
		return e
	}
	id, e := supervisor.LoadIdentity(c)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(c.Runtime.Socket), 0700); e != nil {
		return e
	}
	if f, e := os.Lstat(c.Runtime.Socket); e == nil {
		if f.Mode()&os.ModeSocket == 0 {
			return errors.New("refusing to replace non-socket IPC path")
		}
		probe, e := net.DialTimeout("unix", c.Runtime.Socket, 200*time.Millisecond)
		if e == nil {
			probe.Close()
			return errors.New("receiver IPC socket already in use")
		}
		if e = os.Remove(c.Runtime.Socket); e != nil {
			return e
		}
	}
	listener, e := net.Listen("unix", c.Runtime.Socket)
	if e != nil {
		return e
	}
	defer listener.Close()
	defer os.Remove(c.Runtime.Socket)
	if e = os.Chmod(c.Runtime.Socket, 0600); e != nil {
		return e
	}
	target := controller(c)
	service := bridge.New(c, target)
	audioListener, e := net.Listen("tcp", c.AudioAddress())
	if e != nil {
		return fmt.Errorf("audio listener: %w", e)
	}
	defer audioListener.Close()
	managementListener, e := net.Listen("tcp", c.Network.Management)
	if e != nil {
		return fmt.Errorf("management listener: %w", e)
	}
	defer managementListener.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/live", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200); fmt.Fprintln(w, "alive") })
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		if !service.Snapshot().Ready {
			http.Error(w, "not ready", 503)
			return
		}
		fmt.Fprintln(w, "ready")
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(service.Snapshot())
	})
	audioServer := &http.Server{Handler: service.Streams, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	managementServer := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8192}
	serverErrors := make(chan error, 2)
	go func() { serverErrors <- audioServer.Serve(audioListener) }()
	go func() { serverErrors <- managementServer.Serve(managementListener) }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer audioServer.Close()
	defer managementServer.Close()
	group := supervisor.New()
	defer group.Stop()
	if c.Runtime.SuperviseReceiver {
		if e = group.Start(ctx, c, id); e != nil {
			return e
		}
	}
	service.Ready(true)
	defer service.Ready(false)
	// Availability probes are read-only and independent of receiver registration.
	go func() {
		probeController := controller(c)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			probe, cancel := context.WithTimeout(ctx, 8*time.Second)
			_, e := probeController.Resolve(probe)
			cancel()
			service.Available(e == nil)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	accepted := make(chan net.Conn)
	acceptErrors := make(chan error, 1)
	go func() {
		for {
			conn, e := listener.Accept()
			if e != nil {
				acceptErrors <- e
				return
			}
			select {
			case accepted <- conn:
			case <-ctx.Done():
				conn.Close()
				return
			}
		}
	}()
	sessionDone := make(chan error, 1)
	var current net.Conn
	var pending net.Conn
	startSession := func(conn net.Conn) { current = conn; go func() { sessionDone <- service.ServeConnection(ctx, conn) }() }
	defer func() {
		cancel()
		listener.Close()
		if pending != nil {
			pending.Close()
		}
		if current != nil {
			current.Close()
			select {
			case <-sessionDone:
			case <-time.After(c.RecoveryBudget() + 3*time.Second):
			}
		}
	}()
	slog.Info("service ready", "component", "bridge", "receiver_mode", c.Receiver.Mode, "receiver_latency_offset_seconds", c.Receiver.LatencyOffsetSeconds, "flac_encoding", c.Audio.FLACEncoding, "flac_header_padding_bytes", c.Audio.FLACHeaderPaddingBytes, "logical_target", c.Target.UUID, "audio_address", c.AudioAddress())
	for {
		select {
		case <-ctx.Done():
			return nil
		case e := <-group.Errors:
			return e
		case e := <-serverErrors:
			if e != http.ErrServerClosed {
				return e
			}
		case e := <-acceptErrors:
			if ctx.Err() != nil {
				return nil
			}
			return e
		case conn := <-accepted:
			if current != nil {
				if pending == nil {
					pending = ipc.BufferConnection(conn, int(c.Audio.PCMQueueSeconds*176400)+65536)
				} else {
					conn.Close()
				}
				continue
			}
			startSession(conn)
		case e := <-sessionDone:
			current = nil
			if e != nil && !errors.Is(e, context.Canceled) {
				slog.Warn("receiver session ended", "component", "session", "error", e)
			}
			if pending != nil {
				conn := pending
				pending = nil
				startSession(conn)
			}
		}
	}
}

type check struct {
	Name   string `json:"check"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func doctor(ctx context.Context, c config.Config) error {
	checks := []check{{"configuration", true, "valid; receiver mode classic; AirPlay 2 unavailable"}}
	add := func(name string, e error, detail string) {
		if e != nil {
			detail = e.Error()
		}
		checks = append(checks, check{name, e == nil, detail})
	}
	add("interface/address", c.CheckInterface(), "advertised audio IPv4 belongs to selected interface; speaker route still requires hardware validation")
	if c.Audio.FLACEncoding == "verbatim" {
		v, e := supervisor.Version(ctx, c.Runtime.FLAC, "--version")
		add("verbatim FLAC encoder", e, strings.Split(v, "\n")[0])
	}
	for _, x := range []struct {
		name string
		args []string
	}{{c.Runtime.FFmpeg, []string{"-version"}}, {"shairport-sync", []string{"-V"}}, {"avahi-daemon", []string{"--version"}}, {"dbus-daemon", []string{"--version"}}} {
		v, e := supervisor.Version(ctx, x.name, x.args...)
		add(x.name, e, strings.Split(v, "\n")[0])
	}
	if os.Getenv("BRIDGE_MDNS_ALLOW_OTHER_STACKS") == "true" {
		add("mDNS coexistence setting", nil, "enabled; exclusive UDP 5353 probe skipped; shared binding and source discovery require runtime validation")
	}
	for _, a := range []string{c.AudioAddress(), c.Network.Management, net.JoinHostPort(c.Network.LANAddress, fmt.Sprint(c.Receiver.Port))} {
		l, e := net.Listen("tcp", a)
		if e == nil {
			l.Close()
		}
		add("bind TCP "+a, e, "available (run doctor while bridge stopped)")
	}
	for _, port := range []int{5353, 6001, 6002, 6003} {
		if port == 5353 && os.Getenv("BRIDGE_MDNS_ALLOW_OTHER_STACKS") == "true" {
			continue
		}
		l, e := net.ListenPacket("udp4", fmt.Sprintf("0.0.0.0:%d", port))
		if e == nil {
			l.Close()
		}
		add(fmt.Sprintf("bind UDP %d", port), e, "available; multicast forwarding still requires LAN validation")
	}
	probe, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	t, e := controller(c).Resolve(probe)
	detail := "configured UUID resolved"
	if e == nil {
		detail = fmt.Sprintf("room %s; coordinator %s; %d room(s)", t.Room.UUID, t.Coordinator.UUID, t.Rooms)
	}
	add("Sonos availability", e, detail)
	checks = append(checks, check{"hardware acceptance", false, "UNVERIFIED: actual sender discovery/decode, audible FLAC playback, source lifecycle events, volume, recovery, and four-hour endurance"})
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(checks)
}
func synthetic(ctx context.Context, c config.Config, seconds int) error {
	conn, e := net.DialTimeout("unix", c.Runtime.Socket, 2*time.Second)
	if e != nil {
		return e
	}
	defer conn.Close()
	r := ipc.Record{Type: ipc.Prepare, Session: uint64(time.Now().UnixNano()), Generation: 1, Rate: 44100, Channels: 2, Bits: 16}
	send := func() error { conn.SetWriteDeadline(time.Now().Add(time.Second)); return ipc.Write(conn, r) }
	if e = send(); e != nil {
		return e
	}
	r.Sequence++
	r.Type = ipc.Start
	if e = send(); e != nil {
		return e
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var frame int
	for i := 0; i < seconds*100; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		r.Sequence++
		r.Type = ipc.PCM
		r.Frames = 441
		r.Payload = make([]byte, 441*4)
		for j := 0; j < 441; j++ {
			v := int16(math.Sin(2*math.Pi*440*float64(frame)/44100) * 2048)
			binary.LittleEndian.PutUint16(r.Payload[j*4:], uint16(v))
			binary.LittleEndian.PutUint16(r.Payload[j*4+2:], uint16(v))
			frame++
		}
		if e = send(); e != nil {
			return e
		}
	}
	r.Sequence++
	r.Type = ipc.Stop
	r.Frames = 0
	r.Payload = nil
	return send()
}
