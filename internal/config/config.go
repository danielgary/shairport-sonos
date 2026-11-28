package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"regexp"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Receiver Receiver `yaml:"receiver"`
	Target   Target   `yaml:"target"`
	Network  Network  `yaml:"network"`
	Audio    Audio    `yaml:"audio"`
	Runtime  Runtime  `yaml:"runtime"`
}
type Receiver struct {
	Name                 string  `yaml:"name"`
	Mode                 string  `yaml:"mode"`
	Port                 int     `yaml:"port"`
	UDPPortBase          int     `yaml:"udp_port_base"`
	LatencyOffsetSeconds float64 `yaml:"latency_offset_seconds"`
}
type Target struct {
	UUID               string `yaml:"uuid"`
	BootstrapIP        string `yaml:"bootstrap_ip"`
	AllowExistingGroup bool   `yaml:"allow_existing_group"`
	RequireVisibleRoom bool   `yaml:"require_visible_room"`
}
type Network struct {
	Interface  string `yaml:"interface"`
	LANAddress string `yaml:"lan_address"`
	AudioPort  int    `yaml:"audio_port"`
	Management string `yaml:"management"`
}
type Audio struct {
	FLACEncoding           string  `yaml:"flac_encoding"`
	StartupSeconds         float64 `yaml:"startup_seconds"`
	PCMQueueSeconds        float64 `yaml:"pcm_queue_seconds"`
	EncodedBytes           int     `yaml:"encoded_bytes"`
	StallSeconds           int     `yaml:"stall_seconds"`
	FLACHeaderPaddingBytes int     `yaml:"flac_header_padding_bytes"`
}
type Runtime struct {
	StateDir          string `yaml:"state_dir"`
	Socket            string `yaml:"socket"`
	FFmpeg            string `yaml:"ffmpeg"`
	FLAC              string `yaml:"flac"`
	SuperviseReceiver bool   `yaml:"supervise_receiver"`
	SharedDiscovery   bool   `yaml:"shared_discovery"`
	RecoverySeconds   int    `yaml:"recovery_seconds"`
	Debug             bool   `yaml:"debug"`
}

func Defaults() Config {
	return Config{
		Receiver: Receiver{Name: "Sonos AirPlay Bridge", Mode: "classic", Port: 5000, UDPPortBase: 6001},
		Network:  Network{AudioPort: 8090, Management: "127.0.0.1:8091"},
		Audio:    Audio{FLACEncoding: "compressed", StartupSeconds: 0.5, PCMQueueSeconds: 4, EncodedBytes: 4 * 1024 * 1024, StallSeconds: 10, FLACHeaderPaddingBytes: 8192},
		Runtime:  Runtime{StateDir: "/var/lib/bridge", Socket: "/run/bridge/receiver.sock", FFmpeg: "ffmpeg", FLAC: "flac", SuperviseReceiver: true, RecoverySeconds: 30},
	}
}

func Load(path string) (Config, error) {
	c := Defaults()
	f, e := os.Open(path)
	if e != nil {
		return c, e
	}
	defer f.Close()
	data, e := io.ReadAll(io.LimitReader(f, 65537))
	if e != nil {
		return c, e
	}
	if len(data) > 65536 {
		return c, errors.New("configuration exceeds 64 KiB")
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if e = d.Decode(&c); e != nil {
		return c, e
	}
	var extra any
	if e = d.Decode(&extra); e != io.EOF {
		return c, errors.New("configuration must contain exactly one YAML document")
	}
	return c, c.Validate()
}

var uuidPattern = regexp.MustCompile(`^(uuid:)?RINCON_[A-Za-z0-9_]+$`)
var namePattern = regexp.MustCompile(`^[A-Za-z0-9 _().-]{1,50}$`)

func (c Config) Validate() error {
	if c.Audio.FLACEncoding != "compressed" && c.Audio.FLACEncoding != "verbatim" {
		return errors.New("audio.flac_encoding must be compressed or verbatim")
	}
	if c.Audio.FLACHeaderPaddingBytes < 0 || c.Audio.FLACHeaderPaddingBytes > 65536 {
		return errors.New("audio.flac_header_padding_bytes must be 0..65536")
	}
	if !namePattern.MatchString(c.Receiver.Name) {
		return errors.New("receiver.name must be 1-50 ASCII letters, numbers, spaces or _().-")
	}
	if c.Receiver.Mode != "classic" {
		return errors.New("receiver.mode must be classic; AirPlay 2 is not implemented and will not be silently downgraded")
	}
	if c.Receiver.Port < 1024 || c.Receiver.Port > 65535 {
		return errors.New("receiver.port must be 1024..65535")
	}
	if c.Receiver.UDPPortBase < 1024 || c.Receiver.UDPPortBase > 65526 {
		return errors.New("receiver.udp_port_base must be 1024..65526 to reserve ten UDP ports")
	}
	if math.IsNaN(c.Receiver.LatencyOffsetSeconds) || math.IsInf(c.Receiver.LatencyOffsetSeconds, 0) || c.Receiver.LatencyOffsetSeconds < -1.5 || c.Receiver.LatencyOffsetSeconds > 0 {
		return errors.New("receiver.latency_offset_seconds must be between -1.5 and 0.0; negative values reduce source jitter tolerance")
	}
	if !uuidPattern.MatchString(c.Target.UUID) {
		return errors.New("target.uuid must be the configured Sonos RINCON UUID from discover")
	}
	if c.Target.BootstrapIP != "" && net.ParseIP(c.Target.BootstrapIP) == nil {
		return errors.New("target.bootstrap_ip must be a literal IP")
	}
	ip := net.ParseIP(c.Network.LANAddress)
	if ip == nil || ip.To4() == nil || !ip.IsGlobalUnicast() || ip.IsLoopback() {
		return errors.New("network.lan_address must be a reachable unicast LAN IPv4 address, not localhost or wildcard")
	}
	if c.Network.Interface == "" || !regexp.MustCompile(`^[a-zA-Z0-9_.:-]+$`).MatchString(c.Network.Interface) {
		return errors.New("network.interface is required")
	}
	if c.Network.AudioPort < 1024 || c.Network.AudioPort > 65535 {
		return errors.New("network.audio_port must be 1024..65535")
	}
	host, port, e := net.SplitHostPort(c.Network.Management)
	portNumber, portErr := strconv.Atoi(port)
	if e != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || portErr != nil || portNumber < 1024 || portNumber > 65535 {
		return errors.New("network.management must bind a loopback IP and port 1024..65535")
	}
	if math.IsNaN(c.Audio.StartupSeconds) || math.IsNaN(c.Audio.PCMQueueSeconds) || c.Audio.StartupSeconds < 0.1 || c.Audio.StartupSeconds > 10 || c.Audio.PCMQueueSeconds < c.Audio.StartupSeconds || c.Audio.PCMQueueSeconds > 30 {
		return errors.New("audio buffer seconds must satisfy 0.1 <= startup <= pcm_queue <= 30 and startup <= 10")
	}
	if c.Audio.EncodedBytes < 262144 || c.Audio.EncodedBytes > 64*1024*1024 {
		return errors.New("audio.encoded_bytes must be 262144..67108864")
	}
	if c.Audio.StallSeconds < 2 || c.Audio.StallSeconds > 120 || c.Runtime.RecoverySeconds < 1 || c.Runtime.RecoverySeconds > 300 {
		return errors.New("stall_seconds must be 2..120; recovery_seconds must be 1..300")
	}
	if c.Runtime.StateDir == "" || c.Runtime.Socket == "" || len(c.Runtime.Socket) > 100 || c.Runtime.FFmpeg == "" {
		return errors.New("runtime state_dir, socket (<=100 bytes), and ffmpeg required")
	}
	if c.Audio.FLACEncoding == "verbatim" && c.Runtime.FLAC == "" {
		return errors.New("runtime.flac is required for verbatim FLAC")
	}
	return nil
}
func (c Config) CheckInterface() error {
	iface, e := net.InterfaceByName(c.Network.Interface)
	if e != nil {
		return e
	}
	addrs, e := iface.Addrs()
	if e != nil {
		return e
	}
	for _, a := range addrs {
		ip, _, e := net.ParseCIDR(a.String())
		if e == nil && ip.Equal(net.ParseIP(c.Network.LANAddress)) {
			return nil
		}
	}
	return fmt.Errorf("LAN address %s is not assigned to interface %s", c.Network.LANAddress, c.Network.Interface)
}
func (c Config) AudioAddress() string {
	return net.JoinHostPort(c.Network.LANAddress, fmt.Sprint(c.Network.AudioPort))
}
func (c Config) RecoveryBudget() time.Duration {
	return time.Duration(c.Runtime.RecoverySeconds) * time.Second
}
