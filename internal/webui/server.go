// Package webui manages persistent, independent AirPlay endpoints through a
// small local web interface. It does not regroup rooms or initiate playback.
package webui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/danielgary/shairport-sonos/internal/sonos"
)

//go:embed static/*
var assets embed.FS

type Interface struct {
	Interface string `json:"interface"`
	Address   string `json:"address"`
}

func Interfaces() ([]Interface, error) {
	out := []Interface{}
	nics, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, nic := range nics {
		if nic.Flags&net.FlagUp == 0 || nic.Flags&net.FlagLoopback != 0 || nic.Flags&net.FlagMulticast == 0 {
			continue
		}
		addresses, err := nic.Addrs()
		if err != nil {
			return nil, err
		}
		for _, a := range addresses {
			ip, _, err := net.ParseCIDR(a.String())
			if err == nil && ip.To4() != nil && ip.IsGlobalUnicast() {
				out = append(out, Interface{nic.Name, ip.String()})
			}
		}
	}
	return out, nil
}

type Server struct {
	manager    *Manager
	interfaces func() ([]Interface, error)
	discover   func(context.Context, string) ([]sonos.Device, error)
	scan       chan struct{}
}

func NewHandler(manager *Manager) http.Handler {
	s := &Server{manager: manager, interfaces: Interfaces, discover: discoverWithSeeds, scan: make(chan struct{}, 1)}
	return s
}

func discoverWithSeeds(ctx context.Context, iface string) ([]sonos.Device, error) {
	hints, err := readDiscoverySeeds(os.Getenv("BRIDGE_DISCOVERY_SEEDS"))
	if err != nil {
		return nil, err
	}
	return sonos.DiscoverRoomsWithHints(ctx, iface, hints)
}

func readDiscoverySeeds(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot open BRIDGE_DISCOVERY_SEEDS; refresh host discovery or correct the configured file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("BRIDGE_DISCOVERY_SEEDS must name a readable regular JSON file")
	}
	body, err := io.ReadAll(io.LimitReader(file, 65537))
	if err != nil {
		return nil, fmt.Errorf("cannot read BRIDGE_DISCOVERY_SEEDS: %w", err)
	}
	if len(body) > 65536 {
		return nil, errors.New("BRIDGE_DISCOVERY_SEEDS exceeds 64 KiB")
	}
	var hints []string
	if err = json.Unmarshal(body, &hints); err != nil || hints == nil {
		return nil, errors.New("BRIDGE_DISCOVERY_SEEDS must contain one JSON array of IPv4 strings")
	}
	if err = sonos.ValidateDiscoveryHints(hints); err != nil {
		return nil, fmt.Errorf("invalid BRIDGE_DISCOVERY_SEEDS: %w", err)
	}
	return hints, nil
}
func jsonResponse(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func problem(w http.ResponseWriter, code int, err error) {
	jsonResponse(w, code, map[string]string{"error": err.Error()})
}
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errors.New("JSON content type required")
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	var extra any
	if err = d.Decode(&extra); err != io.EOF {
		return errors.New("exactly one JSON value required")
	}
	return nil
}
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	host := r.Host
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		host = parsed
	}
	if host != "localhost" && net.ParseIP(host) == nil {
		problem(w, 403, errors.New("use the server IP address or localhost"))
		return
	}
	if r.URL.Path == "/healthz" {
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(405)
			return
		}
		jsonResponse(w, 200, map[string]bool{"live": true})
		return
	}
	api := strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/readyz"
	if api {
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host != r.Host || u.Path != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
				problem(w, 403, errors.New("cross-origin requests are not allowed"))
				return
			}
		}
		if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("X-Bridge-Request") != "1" {
			problem(w, 403, errors.New("explicit bridge request header required"))
			return
		}
	}
	switch r.URL.Path {
	case "/api/interfaces":
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		v, err := s.interfaces()
		if err != nil {
			problem(w, 500, err)
			return
		}
		jsonResponse(w, 200, v)
	case "/api/config":
		switch r.Method {
		case "GET":
			jsonResponse(w, 200, s.manager.Config())
		case "PUT":
			var v Settings
			if err := decode(w, r, &v); err != nil {
				problem(w, 400, err)
				return
			}
			if err := s.manager.Apply(v); err != nil {
				problem(w, 400, err)
				return
			}
			jsonResponse(w, 200, s.manager.Config())
		default:
			w.WriteHeader(405)
		}
	case "/api/status", "/readyz":
		if r.Method != "GET" {
			w.WriteHeader(405)
			return
		}
		v := s.manager.Snapshot()
		code := 200
		if r.URL.Path == "/readyz" && !v.Ready {
			code = 503
		}
		jsonResponse(w, code, v)
	case "/api/discover":
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		var input struct {
			Interface string `json:"interface"`
			Address   string `json:"lan_address"`
		}
		if err := decode(w, r, &input); err != nil {
			problem(w, 400, err)
			return
		}
		nics, err := s.interfaces()
		if err != nil {
			problem(w, 500, err)
			return
		}
		valid := false
		for _, n := range nics {
			if n.Interface == input.Interface && n.Address == input.Address {
				valid = true
				break
			}
		}
		if !valid {
			problem(w, 400, errors.New("select an available LAN interface and address"))
			return
		}
		select {
		case s.scan <- struct{}{}:
			defer func() { <-s.scan }()
		default:
			problem(w, 409, errors.New("discovery already in progress"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		devices, err := s.discover(ctx, input.Interface)
		if err != nil {
			problem(w, 502, err)
			return
		}
		if devices == nil {
			devices = []sonos.Device{}
		}
		jsonResponse(w, 200, devices)
	default:
		if api {
			http.NotFound(w, r)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(405)
			return
		}
		files, _ := fs.Sub(assets, "static")
		http.FileServer(http.FS(files)).ServeHTTP(w, r)
	}
}
func Run(ctx context.Context, stateDir, listen string) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("UI listen address: %w", err)
	}
	if host != "localhost" && net.ParseIP(host) == nil {
		return errors.New("UI listener must use a literal IP address or localhost")
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	lifecycle, cancel := context.WithCancel(ctx)
	defer cancel()
	manager, err := NewManager(lifecycle, stateDir, nil)
	if err != nil {
		return err
	}
	defer manager.Close()
	manager.Restore()
	server := &http.Server{Handler: NewHandler(manager), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 70 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	defer server.Close()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	slog.Info("web setup ready", "component", "web", "listen", listen)
	for {
		select {
		case <-ctx.Done():
			cancel()
			server.Close()
			return nil
		case err := <-manager.Errors:
			cancel()
			return err
		case err := <-done:
			cancel()
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
	}
}
