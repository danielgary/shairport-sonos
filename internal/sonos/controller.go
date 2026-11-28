package sonos

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var (
	ErrOwnershipLost   = errors.New("Sonos ownership lost; a fresh source playback action is required")
	ErrStaleGeneration = errors.New("stale Sonos generation")
	ErrGroupDisabled   = errors.New("configured room is grouped with other rooms; enable allow_existing_group to address that existing group")
	ErrHiddenTarget    = errors.New("configured target is a bonded satellite or invisible member; select the visible Sonos room instead")
)

type Config struct {
	UUID, BootstrapIP, Interface string
	AllowExistingGroup           bool
	RequireVisibleRoom           bool
	Timeout, CacheTTL            time.Duration
}
type Target struct {
	Room        Device `json:"room"`
	Coordinator Device `json:"coordinator"`
	Rooms       int    `json:"rooms"`
}
type Observation struct {
	URI         string `json:"uri"`
	State       string `json:"state"`
	Owned       bool   `json:"owned"`
	Coordinator string `json:"coordinator"`
}
type Controller struct {
	mu                                 contextMutex
	attempted                          atomic.Uint64
	revocation                         atomic.Uint64
	lease                              uint64
	config                             Config
	client                             *http.Client
	cached                             Device
	cachedAt                           time.Time
	generation                         uint64
	uri, coordinator                   string
	owned, controlledStop, pendingPlay bool
}

func New(cfg Config) *Controller {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 3 * time.Second
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 30 * time.Second
	}
	cfg.UUID = normalizeID(cfg.UUID)
	return &Controller{config: cfg, client: httpClient(cfg.Timeout), mu: contextMutex{gate: make(chan struct{}, 1)}}
}

func (c *Controller) room(ctx context.Context) (Device, error) {
	if c.config.UUID == "" {
		return Device{}, errors.New("Sonos UUID is required; discovery alone never authorizes playback")
	}
	if c.cached.UUID != "" && time.Since(c.cachedAt) < c.config.CacheTTL {
		return c.cached, nil
	}
	var locations []string
	if c.cached.Location != "" {
		locations = append(locations, c.cached.Location)
	}
	if c.config.BootstrapIP != "" {
		host := c.config.BootstrapIP
		if net.ParseIP(host) != nil {
			host = net.JoinHostPort(host, "1400")
		}
		locations = append(locations, "http://"+host+"/xml/device_description.xml")
	}
	for _, loc := range locations {
		d, e := describe(ctx, c.client, loc)
		if e == nil && d.UUID == c.config.UUID {
			c.cached = d
			c.cachedAt = time.Now()
			return d, nil
		}
	}
	ds, e := Discover(ctx, c.config.Interface)
	if e != nil {
		return Device{}, e
	}
	for _, d := range ds {
		if d.UUID == c.config.UUID {
			c.cached = d
			c.cachedAt = time.Now()
			return d, nil
		}
	}
	return Device{}, fmt.Errorf("configured Sonos UUID %s not found; check bootstrap IP, interface and SSDP multicast", c.config.UUID)
}

type member struct {
	UUID       string   `xml:"UUID,attr"`
	Location   string   `xml:"Location,attr"`
	Invisible  string   `xml:"Invisible,attr"`
	Satellites []member `xml:"Satellite"`
}
type group struct {
	Coordinator string   `xml:"Coordinator,attr"`
	Members     []member `xml:"ZoneGroupMember"`
}

func (c *Controller) resolve(ctx context.Context) (Target, error) {
	var target Target
	room, e := c.room(ctx)
	if e != nil {
		return target, e
	}
	fields, e := c.call(ctx, room, "ZoneGroupTopology", "GetZoneGroupState")
	if e != nil {
		c.cachedAt = time.Time{}
		return target, e
	}
	var topology struct {
		Groups []group `xml:"ZoneGroups>ZoneGroup"`
		Direct []group `xml:"ZoneGroup"`
	}
	if e = xml.Unmarshal([]byte(fields["ZoneGroupState"]), &topology); e != nil {
		return target, fmt.Errorf("invalid topology: %w", e)
	}
	for _, g := range append(topology.Groups, topology.Direct...) {
		found := false
		visibleRoom := false
		rooms := 0
		var coord member
		for _, m := range g.Members {
			if normalizeID(m.UUID) == room.UUID {
				found = true
				visibleRoom = strings.TrimSpace(m.Invisible) != "1"
			}
			for _, s := range m.Satellites {
				if normalizeID(s.UUID) == room.UUID {
					found = true
				}
			}
			if strings.TrimSpace(m.Invisible) != "1" {
				rooms++
			}
			if normalizeID(m.UUID) == normalizeID(g.Coordinator) {
				coord = m
			}
		}
		if !found {
			continue
		}
		if c.config.RequireVisibleRoom && !visibleRoom {
			return target, ErrHiddenTarget
		}
		if rooms > 1 && !c.config.AllowExistingGroup {
			return target, ErrGroupDisabled
		}
		if coord.UUID == "" {
			return target, errors.New("topology has no coordinator member")
		}
		coordinator := room
		if normalizeID(coord.UUID) != room.UUID {
			coordinator, e = describe(ctx, c.client, coord.Location)
			if e != nil {
				return target, e
			}
			if coordinator.UUID != normalizeID(coord.UUID) {
				return target, errors.New("coordinator description UUID mismatch")
			}
		}
		return Target{Room: room, Coordinator: coordinator, Rooms: rooms}, nil
	}
	return target, errors.New("configured UUID absent from Sonos topology")
}
func (c *Controller) Resolve(ctx context.Context) (Target, error) {
	if e := c.lock(ctx, "Resolve"); e != nil {
		return Target{}, e
	}
	defer c.mu.Unlock()
	return c.resolve(ctx)
}

func (c *Controller) observe(ctx context.Context, t Target) (Observation, error) {
	o := Observation{Coordinator: t.Coordinator.UUID}
	media, e := c.call(ctx, t.Coordinator, "AVTransport", "GetMediaInfo", instance())
	if e != nil {
		return o, e
	}
	info, e := c.call(ctx, t.Coordinator, "AVTransport", "GetTransportInfo", instance())
	if e != nil {
		return o, e
	}
	o.URI = media["CurrentURI"]
	o.State = info["CurrentTransportState"]
	expected := c.controlledStop || c.pendingPlay
	// A controlled stop on the previous coordinator does not authorize a stop on
	// a new coordinator. The new coordinator must still be actively playing ours.
	if c.coordinator != o.Coordinator {
		expected = false
	}
	o.Owned = c.owned && c.lease == c.revocation.Load() && o.URI == c.uri && (o.State == "PLAYING" || o.State == "TRANSITIONING" || (expected && o.State == "STOPPED"))
	if c.owned && !o.Owned {
		c.owned = false
		c.controlledStop = false
		c.pendingPlay = false
		return o, ErrOwnershipLost
	}
	return o, nil
}
func (c *Controller) check(ctx context.Context, generation uint64) (Target, error) {
	t, _, e := c.checkObserved(ctx, generation)
	return t, e
}
func (c *Controller) checkObserved(ctx context.Context, generation uint64) (Target, Observation, error) {
	if generation != c.generation {
		return Target{}, Observation{}, ErrStaleGeneration
	}
	if !c.owned || c.lease != c.revocation.Load() {
		return Target{}, Observation{}, ErrOwnershipLost
	}
	t, e := c.resolve(ctx)
	if e != nil {
		if errors.Is(e, ErrGroupDisabled) || errors.Is(e, ErrHiddenTarget) {
			c.owned = false
		}
		return t, Observation{}, e
	}
	o, e := c.observe(ctx, t)
	return t, o, e
}
func (c *Controller) Observe(ctx context.Context, generation uint64) (Observation, error) {
	if e := c.lock(ctx, "Observe"); e != nil {
		return Observation{}, e
	}
	defer c.mu.Unlock()
	if generation != c.generation {
		return Observation{}, ErrStaleGeneration
	}
	t, e := c.resolve(ctx)
	if e != nil {
		return Observation{}, e
	}
	return c.observe(ctx, t)
}

// Start accepts fresh=true only for an explicit new source playback session.
// A retry of a failed Play uses the same generation and fresh=false.
func (c *Controller) Start(ctx context.Context, generation uint64, uri string, fresh bool) error {
	if e := c.lock(ctx, "Start"); e != nil {
		return e
	}
	defer c.mu.Unlock()
	authorization := c.revocation.Load()
	u, e := url.Parse(uri)
	if e != nil || u.Scheme != "http" || u.Host == "" {
		return errors.New("stream URI must be HTTP")
	}
	if generation == 0 || generation < c.generation || (fresh && generation == c.generation) {
		return ErrStaleGeneration
	}
	var t Target
	if fresh {
		t, e = c.resolve(ctx)
	} else {
		t, e = c.check(ctx, c.generation)
		if e == nil && generation > c.generation && !c.controlledStop {
			return errors.New("new generation requires controlled Reset")
		}
		if e == nil && generation == c.generation && uri != c.uri {
			return errors.New("same generation must retain URI")
		}
	}
	if e != nil {
		return e
	}
	if !fresh && generation == c.generation && !c.pendingPlay {
		return nil
	}
	if fresh || generation > c.generation {
		if c.revocation.Load() != authorization {
			return ErrOwnershipLost
		}
		// Record identity before the request: a lost reply is ambiguous. A retry
		// must read the device URI and cannot blindly overwrite a different source.
		c.generation = generation
		c.attempted.Store(generation)
		c.uri = uri
		c.coordinator = t.Coordinator.UUID
		c.owned = true
		c.lease = authorization
		c.pendingPlay = true
		c.controlledStop = false
		_, e = c.call(ctx, t.Coordinator, "AVTransport", "SetAVTransportURI", instance(), arg("CurrentURI", uri), arg("CurrentURIMetaData", ""))
		if e != nil {
			return e
		}
	}
	t, e = c.check(ctx, generation)
	if e != nil {
		return e
	}
	_, e = c.call(ctx, t.Coordinator, "AVTransport", "Play", instance(), arg("Speed", "1"))
	if e != nil {
		return e
	}
	c.pendingPlay = false
	c.controlledStop = false
	c.coordinator = t.Coordinator.UUID
	return nil
}

func (c *Controller) stop(ctx context.Context, generation uint64, preserve bool, retire func()) error {
	t, observation, e := c.checkObserved(ctx, generation)
	if e != nil {
		return e
	}
	alreadyStopped := c.controlledStop && c.coordinator == t.Coordinator.UUID && observation.State == "STOPPED"
	c.controlledStop = true
	c.pendingPlay = false
	c.coordinator = t.Coordinator.UUID
	// Once ownership is established, classify the local HTTP retirement as a
	// controlled interruption. Leaving a starved HTTP request open can block a
	// renderer's Stop while its decoder waits for another network read.
	if retire != nil {
		retire()
	}
	if alreadyStopped {
		if !preserve {
			c.owned = false
			c.controlledStop = false
		}
		return nil
	}
	_, e = c.call(ctx, t.Coordinator, "AVTransport", "Stop", instance())
	if e != nil {
		return e
	}
	// Stop acknowledgement is not evidence of audible silence. Poll transport
	// state before allowing replacement; deadline and context bound this wait.
	deadline, cancel := context.WithTimeout(ctx, c.config.Timeout)
	defer cancel()
	for {
		// The ownership check already reads transport state. Reuse that same
		// observation instead of making two extra SOAP round trips per poll.
		_, o, e := c.checkObserved(deadline, generation)
		if e != nil {
			return e
		}
		if o.State == "STOPPED" {
			if !preserve {
				c.owned = false
				c.controlledStop = false
			}
			return nil
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-deadline.Done():
			timer.Stop()
			return deadline.Err()
		case <-timer.C:
		}
	}
}
func (c *Controller) Reset(ctx context.Context, generation uint64) error {
	return c.ResetWithRetire(ctx, generation, nil)
}
func (c *Controller) Stop(ctx context.Context, generation uint64) error {
	return c.StopWithRetire(ctx, generation, nil)
}

// ResetWithRetire establishes ownership, marks a controlled interruption, then
// invokes retire before sending Stop. retire must promptly close only the local
// stream; it must not call back into this controller. A failed ownership check
// never invokes retire. A retry can observe our already completed Stop without
// sending a redundant transport mutation.
func (c *Controller) ResetWithRetire(ctx context.Context, generation uint64, retire func()) error {
	if e := c.lock(ctx, "Reset"); e != nil {
		return e
	}
	defer c.mu.Unlock()
	return c.stop(ctx, generation, true, retire)
}

// StopWithRetire has the same callback ordering as ResetWithRetire and releases
// ownership once the controlled Stop is observed.
func (c *Controller) StopWithRetire(ctx context.Context, generation uint64, retire func()) error {
	if e := c.lock(ctx, "Stop"); e != nil {
		return e
	}
	defer c.mu.Unlock()
	return c.stop(ctx, generation, false, retire)
}

// Volume maps the AirPlay -30..0 dB control range to Sonos 0..100; -144
// explicitly mutes. Start never initializes volume. PCM must be unattenuated.
func (c *Controller) Volume(ctx context.Context, generation uint64, db float64) error {
	if e := c.lock(ctx, "Volume"); e != nil {
		return e
	}
	defer c.mu.Unlock()
	if math.IsNaN(db) || math.IsInf(db, 0) || db > 0 || (db < -30 && db != -144) {
		return errors.New("invalid AirPlay volume")
	}
	t, e := c.check(ctx, generation)
	if e != nil {
		return e
	}
	mute := "0"
	if db == -144 {
		mute = "1"
	}
	service, action := "RenderingControl", "SetMute"
	args := []argument{instance(), arg("Channel", "Master"), arg("DesiredMute", mute)}
	if t.Rooms > 1 {
		service = "GroupRenderingControl"
		action = "SetGroupMute"
		args = []argument{instance(), arg("DesiredMute", mute)}
	}
	if _, e = c.call(ctx, t.Coordinator, service, action, args...); e != nil {
		return e
	}
	if mute == "1" {
		return nil
	}
	t, e = c.check(ctx, generation)
	if e != nil {
		return e
	}
	volume := strconv.Itoa(int(math.Round((db + 30) * 100 / 30)))
	if t.Rooms > 1 {
		if _, e = c.call(ctx, t.Coordinator, "GroupRenderingControl", "SnapshotGroupVolume", instance()); e != nil {
			return e
		}
		t, e = c.check(ctx, generation)
		if e != nil {
			return e
		}
		_, e = c.call(ctx, t.Coordinator, "GroupRenderingControl", "SetGroupVolume", instance(), arg("DesiredVolume", volume))
		return e
	}
	_, e = c.call(ctx, t.Coordinator, "RenderingControl", "SetVolume", instance(), arg("Channel", "Master"), arg("DesiredVolume", volume))
	return e
}

// Forget releases local ownership without a transport mutation, for example
// after recovery expires. Future automatic calls then fail closed.
func (c *Controller) Forget() {
	// Revoke immediately without waiting for unrelated discovery. In-flight
	// requests cannot be recalled, but their completions cannot restore this
	// lease or authorize a subsequent mutation. A fresh Start obtains a new
	// lease only if no revocation occurred during its own resolution.
	c.revocation.Add(1)
}

// AcquisitionAttempted distinguishes discovery failure from a possibly applied
// SetAVTransportURI. Once true, a retry must pass fresh=false, even after a
// timeout. It is not evidence of ownership or audible playback.
func (c *Controller) AcquisitionAttempted(generation uint64) bool {
	return c.attempted.Load() >= generation
}

// BootstrapHost extracts an optional host:port from a description for CLI use.
func BootstrapHost(location string) string {
	u, e := url.Parse(location)
	if e != nil {
		return ""
	}
	return strings.TrimSpace(u.Host)
}
