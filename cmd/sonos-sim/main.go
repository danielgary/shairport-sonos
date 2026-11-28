// sonos-sim is an explicitly synthetic local UPnP renderer. It consumes HTTP
// audio but does not decode to hardware and cannot establish audible playback.
package main

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

const uuid = "RINCON_SIMULATOR"

type simulator struct {
	mu               sync.Mutex
	base, uri, state string
	cancel           context.CancelFunc
	fetchID          uint64
	bytes, requests  uint64
	validFLAC        bool
	lastError        string
	failAction       string
	failCount        int
	disconnectAfter  int64
	delay            time.Duration
	mutations        []string
}
type status struct {
	UUID      string   `json:"uuid"`
	State     string   `json:"state"`
	Bytes     uint64   `json:"bytes"`
	Requests  uint64   `json:"requests"`
	ValidFLAC bool     `json:"valid_flac"`
	LastError string   `json:"last_error"`
	Mutations []string `json:"mutations"`
}

func (s *simulator) snapshot() status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return status{uuid, s.state, s.bytes, s.requests, s.validFLAC, s.lastError, append([]string(nil), s.mutations...)}
}
func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
func (s *simulator) stopFetch() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.fetchID++
}
func (s *simulator) fetch(ctx context.Context, id uint64, uri string) {
	req, e := http.NewRequestWithContext(ctx, "GET", uri, nil)
	if e != nil {
		return
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil, ResponseHeaderTimeout: 10 * time.Second}}
	defer client.CloseIdleConnections()
	res, e := client.Do(req)
	if e != nil {
		s.fetchError(ctx, id, e)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		s.fetchError(ctx, id, fmt.Errorf("HTTP %d", res.StatusCode))
		return
	}
	var prefix [4]byte
	n, e := io.ReadFull(res.Body, prefix[:])
	s.mu.Lock()
	s.bytes += uint64(n)
	if n == 4 {
		s.validFLAC = string(prefix[:]) == "fLaC"
	}
	s.mu.Unlock()
	if e != nil {
		s.fetchError(ctx, id, e)
		return
	}
	buf := make([]byte, 4096)
	total := int64(n)
	for {
		n, e = res.Body.Read(buf)
		s.mu.Lock()
		s.bytes += uint64(n)
		s.mu.Unlock()
		total += int64(n)
		if s.disconnectAfter > 0 && total >= s.disconnectAfter {
			s.fetchError(ctx, id, errors.New("injected HTTP disconnect"))
			return
		}
		if e != nil {
			s.fetchError(ctx, id, e)
			return
		}
		if s.delay > 0 {
			timer := time.NewTimer(s.delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}
func (s *simulator) fetchError(ctx context.Context, id uint64, e error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() == nil && s.fetchID == id {
		s.lastError = e.Error()
		s.state = "STOPPED"
	}
}
func (s *simulator) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/sim/status" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.snapshot())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path == "/sim/takeover" || r.URL.Path == "/sim/pause" {
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		s.stopFetch()
		if r.URL.Path == "/sim/takeover" {
			s.uri = "http://192.0.2.99/synthetic-other-user"
			s.state = "PLAYING"
		} else {
			s.state = "PAUSED_PLAYBACK"
		}
		w.WriteHeader(204)
		return
	}
	if r.Method == "GET" && r.URL.Path == "/xml/device_description.xml" {
		fmt.Fprintf(w, `<root><device><UDN>uuid:%s</UDN><friendlyName>Synthetic Sonos simulator</friendlyName><modelName>Simulator, no acoustic output</modelName><softwareVersion>1</softwareVersion><serviceList>`, uuid)
		for _, name := range []string{"ZoneGroupTopology", "AVTransport", "RenderingControl", "GroupRenderingControl"} {
			fmt.Fprintf(w, `<service><serviceType>urn:schemas-upnp-org:service:%s:1</serviceType><controlURL>/control</controlURL></service>`, name)
		}
		fmt.Fprint(w, `</serviceList></device></root>`)
		return
	}
	if r.Method != "POST" || r.URL.Path != "/control" {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(r.Header.Get("SOAPACTION"), "#")
	if len(parts) != 2 {
		http.Error(w, "invalid action", 400)
		return
	}
	action := strings.TrimSuffix(parts[1], `"`)
	fields := map[string]string{}
	dec := xml.NewDecoder(io.LimitReader(r.Body, 64<<10))
	key := ""
	for {
		tok, e := dec.Token()
		if e == io.EOF {
			break
		}
		if e != nil {
			http.Error(w, "invalid XML", 400)
			return
		}
		switch v := tok.(type) {
		case xml.StartElement:
			key = v.Name.Local
		case xml.CharData:
			fields[key] += string(v)
		}
	}
	if action == s.failAction && s.failCount > 0 {
		s.failCount--
		w.WriteHeader(500)
		fmt.Fprint(w, `<Envelope><Body><Fault><detail><UPnPError><errorCode>701</errorCode><errorDescription>Injected failure</errorDescription></UPnPError></detail></Fault></Body></Envelope>`)
		return
	}
	result := map[string]string{}
	switch action {
	case "GetZoneGroupState":
		result["ZoneGroupState"] = fmt.Sprintf(`<ZoneGroupState><ZoneGroups><ZoneGroup Coordinator="%s"><ZoneGroupMember UUID="%s" ZoneName="Synthetic room" Location="%s/xml/device_description.xml"/></ZoneGroup></ZoneGroups></ZoneGroupState>`, uuid, uuid, escape(s.base))
	case "GetMediaInfo":
		result["CurrentURI"] = s.uri
	case "GetTransportInfo":
		result["CurrentTransportState"] = s.state
	case "SetAVTransportURI":
		s.stopFetch()
		s.uri = fields["CurrentURI"]
		s.state = "STOPPED"
	case "Play":
		s.stopFetch()
		s.state = "PLAYING"
		s.requests++
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel = cancel
		go s.fetch(ctx, s.fetchID, s.uri)
	case "Stop":
		s.stopFetch()
		s.state = "STOPPED"
	case "SetVolume", "SetMute", "SnapshotGroupVolume", "SetGroupVolume", "SetGroupMute":
	default:
		http.Error(w, "unsupported action", 400)
		return
	}
	if !strings.HasPrefix(action, "Get") {
		s.mutations = append(s.mutations, action)
		if len(s.mutations) > 256 {
			s.mutations = s.mutations[len(s.mutations)-256:]
		}
	}
	w.Header().Set("Content-Type", "text/xml")
	fmt.Fprintf(w, "<Envelope><Body><%sResponse>", action)
	for k, v := range result {
		fmt.Fprintf(w, "<%s>%s</%s>", k, escape(v), k)
	}
	fmt.Fprintf(w, "</%sResponse></Body></Envelope>", action)
}

func check(url string, wait, stopped bool) error {
	deadline := time.Now().Add(10 * time.Second)
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	for {
		res, e := client.Get(strings.TrimRight(url, "/") + "/sim/status")
		var v status
		if e == nil {
			e = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&v)
			res.Body.Close()
			if e == nil {
				if wait {
					return nil
				}
				if stopped && v.State != "STOPPED" {
					if time.Now().After(deadline) {
						return errors.New("simulator did not stop after source termination")
					}
					time.Sleep(50 * time.Millisecond)
					continue
				}
				_ = json.NewEncoder(os.Stdout).Encode(v)
				if v.UUID != uuid || v.Bytes < 4 || !v.ValidFLAC {
					return errors.New("simulator did not consume a valid FLAC header and audio bytes")
				}
				return nil
			}
		}
		if !wait || time.Now().After(deadline) {
			return fmt.Errorf("simulator status unavailable: %w", e)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
func main() {
	listen := flag.String("listen", "127.0.0.1:1400", "HTTP listener; synthetic renderer only")
	advertise := flag.String("advertise-address", "", "description base URL; defaults to listener")
	checkURL := flag.String("check", "", "check that this simulator URL consumed FLAC, then exit")
	stoppedURL := flag.String("check-stopped", "", "wait for stopped renderer with consumed FLAC, then exit")
	waitURL := flag.String("wait-ready", "", "wait up to ten seconds for simulator URL, then exit")
	failAction := flag.String("fail-action", "", "SOAP action to fail with UPnP 701")
	failCount := flag.Int("fail-count", 1, "number of injected SOAP failures")
	disconnect := flag.Int64("disconnect-after-bytes", 0, "close each fetched HTTP stream after this many bytes")
	delay := flag.Duration("consume-delay", 0, "delay after each 4096-byte HTTP read")
	flag.Parse()
	if *checkURL != "" {
		if e := check(*checkURL, false, false); e != nil {
			log.Fatal(e)
		}
		return
	}
	if *stoppedURL != "" {
		if e := check(*stoppedURL, false, true); e != nil {
			log.Fatal(e)
		}
		return
	}
	if *waitURL != "" {
		if e := check(*waitURL, true, false); e != nil {
			log.Fatal(e)
		}
		return
	}
	listener, e := net.Listen("tcp", *listen)
	if e != nil {
		log.Fatal(e)
	}
	base := *advertise
	if base == "" {
		base = "http://" + listener.Addr().String()
	}
	sim := &simulator{base: base, state: "STOPPED", failAction: *failAction, failCount: *failCount, disconnectAfter: *disconnect, delay: *delay}
	server := &http.Server{Handler: http.HandlerFunc(sim.serve), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		sim.mu.Lock()
		sim.stopFetch()
		sim.mu.Unlock()
		shutdown, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = server.Shutdown(shutdown)
	}()
	log.Printf("synthetic Sonos UUID %s at %s; no acoustic output", uuid, base)
	if e = server.Serve(listener); e != nil && !errors.Is(e, http.ErrServerClosed) {
		log.Fatal(e)
	}
}
