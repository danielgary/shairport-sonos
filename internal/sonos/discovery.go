// Package sonos implements local discovery and ownership-aware UPnP transport.
package sonos

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxResponse = 2 << 20

type Service struct {
	Type       string `json:"type"`
	ControlURL string `json:"control_url"`
}
type Device struct {
	UUID            string             `json:"uuid"`
	Name            string             `json:"name"`
	Model           string             `json:"model"`
	SoftwareVersion string             `json:"software_version"`
	Location        string             `json:"location"`
	Services        map[string]Service `json:"-"`
}

func normalizeID(s string) string { return strings.TrimPrefix(strings.TrimSpace(s), "uuid:") }

func httpClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{Proxy: nil, MaxIdleConns: 4, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return errors.New("Sonos HTTP redirects are not supported")
	}}
}

func readBounded(r io.Reader) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, maxResponse+1))
	if e != nil {
		return nil, e
	}
	if len(b) > maxResponse {
		return nil, errors.New("Sonos response exceeds 2 MiB")
	}
	return b, nil
}

type descriptionNode struct {
	UDN      string `xml:"UDN"`
	Name     string `xml:"friendlyName"`
	RoomName string `xml:"roomName"`
	Model    string `xml:"modelName"`
	Software string `xml:"softwareVersion"`
	Services []struct {
		Type string `xml:"serviceType"`
		URL  string `xml:"controlURL"`
	} `xml:"serviceList>service"`
	Children []descriptionNode `xml:"deviceList>device"`
}

func describe(ctx context.Context, client *http.Client, location string) (d Device, resultErr error) {
	started := time.Now()
	phase := "request_build"
	status := 0
	defer func() { reportAction(ctx, 0, "device", "GetDescription", phase, started, status, &resultErr) }()
	base, e := url.Parse(location)
	if e != nil || base.Scheme != "http" || base.Host == "" {
		return d, errors.New("invalid HTTP Sonos description URL")
	}
	req, e := http.NewRequestWithContext(ctx, "GET", location, nil)
	if e != nil {
		return d, e
	}
	phase = "response_headers"
	res, e := client.Do(req)
	if e != nil {
		return d, e
	}
	defer res.Body.Close()
	status = res.StatusCode
	phase = "response_body"
	if res.StatusCode != 200 {
		return d, fmt.Errorf("device description HTTP %d", res.StatusCode)
	}
	body, e := readBounded(res.Body)
	if e != nil {
		return d, e
	}
	phase = "response_xml"
	var root struct {
		Base   string          `xml:"URLBase"`
		Device descriptionNode `xml:"device"`
	}
	if e = xml.Unmarshal(body, &root); e != nil {
		return d, e
	}
	if root.Base != "" {
		b, err := url.Parse(root.Base)
		if err != nil || b.Scheme != "http" || b.Host == "" {
			return d, errors.New("invalid URLBase")
		}
		base = b
	}
	d = Device{UUID: normalizeID(root.Device.UDN), Name: root.Device.Name, Model: root.Device.Model, SoftwareVersion: root.Device.Software, Location: location, Services: map[string]Service{}}
	if room := strings.TrimSpace(root.Device.RoomName); room != "" {
		d.Name = room
	}
	if d.UUID == "" {
		return d, errors.New("description has no UDN")
	}
	var visit func(descriptionNode) error
	visit = func(n descriptionNode) error {
		for _, s := range n.Services {
			u, err := url.Parse(s.URL)
			if err != nil {
				return err
			}
			u = base.ResolveReference(u)
			if u.Scheme != "http" || u.Host == "" {
				return errors.New("non-HTTP control URL")
			}
			parts := strings.Split(s.Type, ":")
			if len(parts) >= 2 {
				d.Services[parts[len(parts)-2]] = Service{Type: s.Type, ControlURL: u.String()}
			}
		}
		for _, c := range n.Children {
			if err := visit(c); err != nil {
				return err
			}
		}
		return nil
	}
	e = visit(root.Device)
	if e == nil {
		phase = "complete"
	}
	return d, e
}

// Discover sends read-only SSDP requests on the selected IPv4 interface. It never
// selects a playback destination or changes the discovered devices.
func Discover(ctx context.Context, interfaceName string) ([]Device, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var local *net.UDPAddr
	if interfaceName != "" {
		iface, e := net.InterfaceByName(interfaceName)
		if e != nil {
			return nil, e
		}
		addrs, e := iface.Addrs()
		if e != nil {
			return nil, e
		}
		for _, a := range addrs {
			ip, _, _ := net.ParseCIDR(a.String())
			if ip.To4() != nil && !ip.IsLoopback() {
				local = &net.UDPAddr{IP: ip.To4()}
				break
			}
		}
		if local == nil {
			return nil, fmt.Errorf("interface %s has no usable IPv4 address", interfaceName)
		}
	}
	conn, e := net.ListenUDP("udp4", local)
	if e != nil {
		return nil, e
	}
	defer conn.Close()
	var source net.IP
	if local != nil {
		source = local.IP
	}
	if err := configureDiscoverySocket(conn, source); err != nil {
		return nil, fmt.Errorf("configure SSDP multicast on %s: %w", interfaceName, err)
	}
	locations, err := discoveryLocations(ctx, conn, &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900})
	if err != nil {
		return nil, err
	}
	client := httpClient(time.Second)
	defer client.CloseIdleConnections()
	devices := []Device{}
	seen := map[string]bool{}
	for loc := range locations {
		d, err := describe(ctx, client, loc)
		if err == nil && !seen[d.UUID] {
			devices = append(devices, d)
			seen[d.UUID] = true
		}
	}
	if ctx.Err() != nil && len(devices) == 0 {
		return nil, ctx.Err()
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].Name != devices[j].Name {
			return devices[i].Name < devices[j].Name
		}
		return devices[i].UUID < devices[j].UUID
	})
	return devices, nil
}

// DiscoverRooms excludes bonded satellites and invisible members. A device is
// offered only after topology confirms it represents a visible room. This is
// read-only; playback must still revalidate the current room topology.
func DiscoverRooms(ctx context.Context, interfaceName string) ([]Device, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	devices, err := Discover(ctx, interfaceName)
	if err != nil {
		return nil, err
	}
	return discoverRooms(ctx, devices)
}

// DiscoverRoomsWithHints supplements SSDP with host-discovered IPv4 addresses.
// Hints never establish identity: descriptions and room topology are verified
// before returning destinations. The selected interface still controls SSDP.
func DiscoverRoomsWithHints(ctx context.Context, interfaceName string, hints []string) ([]Device, error) {
	return discoverRoomsWithHints(ctx, interfaceName, hints, Discover, describe)
}

// ValidateDiscoveryHints accepts a bounded list of plain unicast IPv4 addresses,
// never URLs, ports, hostnames or interface identifiers.
func ValidateDiscoveryHints(hints []string) error {
	if len(hints) > 128 {
		return errors.New("Sonos discovery hints exceed 128 IPv4 addresses")
	}
	for i, hint := range hints {
		address, err := netip.ParseAddr(hint)
		if err != nil || !address.Is4() || !address.IsGlobalUnicast() || address.IsLoopback() {
			return fmt.Errorf("Sonos discovery hint %d must be a plain unicast LAN IPv4 address", i+1)
		}
	}
	return nil
}

type descriptionReader func(context.Context, *http.Client, string) (Device, error)

func discoverRoomsWithHints(ctx context.Context, interfaceName string, hints []string, search func(context.Context, string) ([]Device, error), read descriptionReader) ([]Device, error) {
	if err := ValidateDiscoveryHints(hints); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	scanCtx, stopScan := context.WithTimeout(ctx, 5*time.Second)
	defer stopScan()
	type result struct {
		devices []Device
		err     error
	}
	ssdp := make(chan result, 1)
	go func() { devices, err := search(scanCtx, interfaceName); ssdp <- result{devices, err} }()
	locations := []string{}
	seenHints := map[string]bool{}
	for _, hint := range hints {
		if !seenHints[hint] {
			locations = append(locations, "http://"+net.JoinHostPort(hint, "1400")+"/xml/device_description.xml")
			seenHints[hint] = true
		}
	}
	seedDevices := hintDescriptions(scanCtx, locations, read)
	searchResult := <-ssdp
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	devices := []Device{}
	seen := map[string]bool{}
	for _, device := range append(searchResult.devices, seedDevices...) {
		id := normalizeID(device.UUID)
		if id != "" && !seen[id] {
			devices = append(devices, device)
			seen[id] = true
		}
	}
	if len(devices) == 0 {
		if searchResult.err != nil {
			return nil, fmt.Errorf("Sonos discovery failed and no reachable bootstrap hints were verified: %w", searchResult.err)
		}
		if len(hints) > 0 {
			return nil, errors.New("no reachable Sonos descriptions from discovery or bootstrap hints; check LAN access and refresh host discovery")
		}
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].Name != devices[j].Name {
			return devices[i].Name < devices[j].Name
		}
		return devices[i].UUID < devices[j].UUID
	})
	return discoverRooms(ctx, devices)
}

func hintDescriptions(ctx context.Context, locations []string, read descriptionReader) []Device {
	client := httpClient(time.Second)
	defer client.CloseIdleConnections()
	devices := make([]Device, len(locations))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for worker := 0; worker < min(8, len(locations)); worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range jobs {
				if ctx.Err() != nil {
					continue
				}
				if device, err := read(ctx, client, locations[index]); err == nil {
					devices[index] = device
				}
			}
		}()
	}
	for index := range locations {
		select {
		case jobs <- index:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(jobs)
	workers.Wait()
	return devices
}

func discoverRooms(ctx context.Context, devices []Device) ([]Device, error) {
	rooms := []Device{}
	if len(devices) == 0 {
		return rooms, nil
	}
	c := New(Config{Timeout: time.Second})
	defer c.client.CloseIdleConnections()
	known := map[string]bool{}
	var lastErr error
	for _, device := range devices {
		if _, ok := known[normalizeID(device.UUID)]; ok {
			continue
		}
		fields, err := c.call(ctx, device, "ZoneGroupTopology", "GetZoneGroupState")
		if err != nil {
			lastErr = err
			continue
		}
		members, err := topologyRoomVisibility(fields["ZoneGroupState"])
		if err != nil {
			lastErr = err
			continue
		}
		if _, ok := members[normalizeID(device.UUID)]; !ok {
			lastErr = errors.New("responding device is absent from its topology")
			continue
		}
		for id, visible := range members {
			// Hidden wins if overlapping topology snapshots disagree.
			previous, exists := known[id]
			known[id] = visible && (!exists || previous)
		}
	}
	for _, device := range devices {
		visible, ok := known[normalizeID(device.UUID)]
		if !ok {
			if lastErr == nil {
				lastErr = errors.New("discovered device absent from verified topology")
			}
			return nil, fmt.Errorf("cannot verify Sonos rooms; check speaker reachability and retry discovery: %w", lastErr)
		}
		if visible {
			rooms = append(rooms, device)
		}
	}
	return rooms, nil
}

func topologyRoomVisibility(document string) (map[string]bool, error) {
	var topology struct {
		XMLName xml.Name
		Groups  []group `xml:"ZoneGroups>ZoneGroup"`
		Direct  []group `xml:"ZoneGroup"`
	}
	if err := xml.Unmarshal([]byte(document), &topology); err != nil {
		return nil, fmt.Errorf("invalid Sonos room topology: %w", err)
	}
	if topology.XMLName.Local != "ZoneGroupState" && topology.XMLName.Local != "ZoneGroups" {
		return nil, errors.New("unexpected Sonos topology root")
	}
	visibility := map[string]bool{}
	for _, group := range append(topology.Groups, topology.Direct...) {
		for _, member := range group.Members {
			id := normalizeID(member.UUID)
			if id == "" {
				return nil, errors.New("Sonos topology member has no UUID")
			}
			previous, exists := visibility[id]
			visibility[id] = strings.TrimSpace(member.Invisible) != "1" && (!exists || previous)
			for _, satellite := range member.Satellites {
				id := normalizeID(satellite.UUID)
				if id == "" {
					return nil, errors.New("Sonos topology satellite has no UUID")
				}
				visibility[id] = false
			}
		}
	}
	if len(visibility) == 0 {
		return nil, errors.New("Sonos topology contains no room members")
	}
	return visibility, nil
}

// A bounded exchange with three spaced requests tolerates a lost Wi-Fi packet.
// Keep the destination injectable so tests use loopback, never the owner's LAN.
func discoveryLocations(ctx context.Context, conn *net.UDPConn, destination *net.UDPAddr) (map[string]bool, error) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline := time.Now().Add(2 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return nil, err
	}
	msg := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: urn:schemas-upnp-org:device:ZonePlayer:1\r\n\r\n"
	locations := map[string]bool{}
	buf := make([]byte, 64<<10)
	nextSend := time.Now()
	sent := 0
	for len(locations) < 128 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			break
		}
		if sent < 3 && !time.Now().Before(nextSend) {
			if _, err := conn.WriteToUDP([]byte(msg), destination); err != nil {
				return nil, fmt.Errorf("send SSDP search: %w", err)
			}
			sent++
			nextSend = time.Now().Add(250 * time.Millisecond)
		}
		readDeadline := deadline
		if sent < 3 && nextSend.Before(readDeadline) {
			readDeadline = nextSend
		}
		if err := conn.SetReadDeadline(readDeadline); err != nil {
			return nil, err
		}
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				continue
			}
			return nil, fmt.Errorf("receive SSDP reply: %w", err)
		}
		r, err := http.ReadResponse(bufio.NewReader(strings.NewReader(string(buf[:n]))), nil)
		if err != nil {
			continue
		}
		loc := r.Header.Get("Location")
		r.Body.Close()
		if r.StatusCode == http.StatusOK && loc != "" {
			locations[loc] = true
		}
	}
	return locations, nil
}
