package config

import (
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const minimalYAML = "target:\n  uuid: RINCON_SYNTHETIC001\nnetwork:\n  interface: eth0\n  lan_address: 192.0.2.10\n"

func validConfig() Config {
	c := Defaults()
	c.Target.UUID = "RINCON_SYNTHETIC001"
	c.Network.Interface = "eth0"
	c.Network.LANAddress = "192.0.2.10"
	return c
}
func writeConfig(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStrictYAMLAndDefaults(t *testing.T) {
	c, err := Load(writeConfig(t, minimalYAML))
	if err != nil {
		t.Fatal(err)
	}
	if c.Receiver.Mode != "classic" || c.Audio.FLACEncoding != "compressed" || c.Audio.StartupSeconds != 0.5 || c.Audio.FLACHeaderPaddingBytes != 8192 || !c.Runtime.SuperviseReceiver {
		t.Fatalf("missing defaults: %+v", c)
	}
	if c.Receiver.Port != 5000 || c.Receiver.UDPPortBase != 6001 || c.Runtime.SharedDiscovery {
		t.Fatalf("legacy single-endpoint discovery/port defaults changed: %+v", c)
	}
	if got := c.AudioAddress(); got != "192.0.2.10:8090" {
		t.Fatal(got)
	}
	if c.RecoveryBudget().Seconds() != 30 {
		t.Fatal("incorrect recovery duration")
	}
	for name, data := range map[string]string{
		"unknown top level":          minimalYAML + "typo: true\n",
		"unknown nested":             "target:\n  uuid: RINCON_SYNTHETIC001\n  typo: true\nnetwork:\n  interface: eth0\n  lan_address: 192.0.2.10\n",
		"duplicate key":              minimalYAML + "target:\n  uuid: RINCON_SYNTHETIC002\n",
		"second document":            minimalYAML + "---\n{}\n",
		"second empty document":      minimalYAML + "---\n",
		"invalid syntax":             minimalYAML + "receiver: [\n",
		"oversized trailing comment": minimalYAML + "#" + strings.Repeat("x", 66000),
		"NaN startup":                minimalYAML + "audio:\n  startup_seconds: .nan\n",
		"NaN queue":                  minimalYAML + "audio:\n  pcm_queue_seconds: .nan\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, data)); err == nil {
				t.Fatal("accepted invalid YAML configuration")
			}
		})
	}
}

func TestReceiverLatencyOffsetLoadsOnlyWithinSupportedBounds(t *testing.T) {
	for value, want := range map[string]float64{"-1.5": -1.5, "-1.0": -1, "-0.5": -0.5, "0.0": 0} {
		c, err := Load(writeConfig(t, minimalYAML+"receiver:\n  latency_offset_seconds: "+value+"\n"))
		if err != nil {
			t.Fatal(err)
		}
		if c.Receiver.LatencyOffsetSeconds != want {
			t.Fatalf("offset %s decoded as %v", value, c.Receiver.LatencyOffsetSeconds)
		}
	}
	if Defaults().Receiver.LatencyOffsetSeconds != 0 {
		t.Fatal("unqualified source timing must remain unchanged by default")
	}
}

func TestSharedDiscoveryEndpointConfiguration(t *testing.T) {
	c, err := Load(writeConfig(t, minimalYAML+"receiver:\n  port: 5015\n  udp_port_base: 6151\nruntime:\n  shared_discovery: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Receiver.Port != 5015 || c.Receiver.UDPPortBase != 6151 || !c.Runtime.SharedDiscovery {
		t.Fatalf("endpoint settings not loaded: %+v", c)
	}
	c.Receiver.Port = 65535
	c.Receiver.UDPPortBase = 65526
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestConfigurationRejectsUnsafeOrUnboundedValues(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Config)
	}{
		{"missing UUID", func(c *Config) { c.Target.UUID = "" }},
		{"room name as identity", func(c *Config) { c.Target.UUID = "Living Room" }},
		{"IP as identity", func(c *Config) { c.Target.UUID = "192.0.2.20" }},
		{"hostname bootstrap", func(c *Config) { c.Target.BootstrapIP = "speaker.local" }},
		{"AirPlay2 unavailable", func(c *Config) { c.Receiver.Mode = "airplay2" }},
		{"privileged receiver port", func(c *Config) { c.Receiver.Port = 1023 }},
		{"receiver port overflow", func(c *Config) { c.Receiver.Port = 65536 }},
		{"privileged receiver UDP", func(c *Config) { c.Receiver.UDPPortBase = 1023 }},
		{"receiver UDP range overflow", func(c *Config) { c.Receiver.UDPPortBase = 65527 }},
		{"excessive receiver advance", func(c *Config) { c.Receiver.LatencyOffsetSeconds = -1.51 }},
		{"positive receiver offset", func(c *Config) { c.Receiver.LatencyOffsetSeconds = 0.01 }},
		{"NaN receiver offset", func(c *Config) { c.Receiver.LatencyOffsetSeconds = math.NaN() }},
		{"infinite receiver offset", func(c *Config) { c.Receiver.LatencyOffsetSeconds = math.Inf(-1) }},
		{"invalid receiver name", func(c *Config) { c.Receiver.Name = "bad\nname" }},
		{"overlong receiver name", func(c *Config) { c.Receiver.Name = strings.Repeat("x", 51) }},
		{"missing interface", func(c *Config) { c.Network.Interface = "" }},
		{"interface injection", func(c *Config) { c.Network.Interface = "eth0\npublish-addresses=no" }},
		{"LAN wildcard", func(c *Config) { c.Network.LANAddress = "0.0.0.0" }},
		{"LAN localhost", func(c *Config) { c.Network.LANAddress = "127.0.0.1" }},
		{"LAN loopback block", func(c *Config) { c.Network.LANAddress = "127.10.20.30" }},
		{"LAN multicast", func(c *Config) { c.Network.LANAddress = "239.1.2.3" }},
		{"LAN link local", func(c *Config) { c.Network.LANAddress = "169.254.1.2" }},
		{"LAN hostname", func(c *Config) { c.Network.LANAddress = "bridge.local" }},
		{"LAN IPv6", func(c *Config) { c.Network.LANAddress = "2001:db8::10" }},
		{"privileged audio port", func(c *Config) { c.Network.AudioPort = 80 }},
		{"audio port overflow", func(c *Config) { c.Network.AudioPort = 65536 }},
		{"public management", func(c *Config) { c.Network.Management = "192.0.2.10:8091" }},
		{"wildcard management", func(c *Config) { c.Network.Management = "0.0.0.0:8091" }},
		{"hostname management", func(c *Config) { c.Network.Management = "localhost:8091" }},
		{"zero management port", func(c *Config) { c.Network.Management = "127.0.0.1:0" }},
		{"empty management port", func(c *Config) { c.Network.Management = "127.0.0.1:" }},
		{"negative management port", func(c *Config) { c.Network.Management = "127.0.0.1:-1" }},
		{"service name management port", func(c *Config) { c.Network.Management = "127.0.0.1:http" }},
		{"overflow management port", func(c *Config) { c.Network.Management = "127.0.0.1:65536" }},
		{"negative startup", func(c *Config) { c.Audio.StartupSeconds = -1 }},
		{"excessive startup", func(c *Config) { c.Audio.StartupSeconds = 11 }},
		{"queue shorter than startup", func(c *Config) { c.Audio.PCMQueueSeconds = c.Audio.StartupSeconds / 2 }},
		{"excessive PCM queue", func(c *Config) { c.Audio.PCMQueueSeconds = 31 }},
		{"negative FLAC padding", func(c *Config) { c.Audio.FLACHeaderPaddingBytes = -1 }},
		{"unsupported FLAC encoding", func(c *Config) { c.Audio.FLACEncoding = "invalid" }},
		{"empty FLAC encoding", func(c *Config) { c.Audio.FLACEncoding = "" }},
		{"missing verbatim encoder", func(c *Config) { c.Audio.FLACEncoding = "verbatim"; c.Runtime.FLAC = "" }},
		{"excessive FLAC padding", func(c *Config) { c.Audio.FLACHeaderPaddingBytes = 65537 }},
		{"NaN startup", func(c *Config) { c.Audio.StartupSeconds = math.NaN() }},
		{"NaN queue", func(c *Config) { c.Audio.PCMQueueSeconds = math.NaN() }},
		{"infinite startup", func(c *Config) { c.Audio.StartupSeconds = math.Inf(1) }},
		{"infinite queue", func(c *Config) { c.Audio.PCMQueueSeconds = math.Inf(1) }},
		{"undersized encoded queue", func(c *Config) { c.Audio.EncodedBytes = 262143 }},
		{"unbounded encoded queue", func(c *Config) { c.Audio.EncodedBytes = 64*1024*1024 + 1 }},
		{"zero stall timeout", func(c *Config) { c.Audio.StallSeconds = 0 }},
		{"excessive stall timeout", func(c *Config) { c.Audio.StallSeconds = 121 }},
		{"zero recovery timeout", func(c *Config) { c.Runtime.RecoverySeconds = 0 }},
		{"unbounded recovery timeout", func(c *Config) { c.Runtime.RecoverySeconds = 301 }},
		{"missing state directory", func(c *Config) { c.Runtime.StateDir = "" }},
		{"missing socket path", func(c *Config) { c.Runtime.Socket = "" }},
		{"overlong socket path", func(c *Config) { c.Runtime.Socket = strings.Repeat("a", 101) }},
		{"missing encoder", func(c *Config) { c.Runtime.FFmpeg = "" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := validConfig()
			tc.change(&c)
			if err := c.Validate(); err == nil {
				t.Fatal("accepted invalid configuration")
			}
		})
	}
}

func TestValidConfigurationBoundaries(t *testing.T) {
	c := validConfig()
	c.Audio.FLACEncoding = "verbatim"
	c.Target.UUID = "uuid:RINCON_SYNTHETIC001"
	c.Target.BootstrapIP = "192.0.2.20"
	c.Network.Management = "[::1]:65535"
	c.Network.AudioPort = 65535
	c.Audio.StartupSeconds = 0.1
	c.Audio.PCMQueueSeconds = 0.1
	c.Audio.EncodedBytes = 262144
	c.Audio.StallSeconds = 2
	c.Runtime.RecoverySeconds = 1
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Audio.StartupSeconds = 10
	c.Audio.PCMQueueSeconds = 30
	c.Audio.EncodedBytes = 64 * 1024 * 1024
	c.Audio.StallSeconds = 120
	c.Runtime.RecoverySeconds = 300
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckInterfaceRequiresAssignedAddress(t *testing.T) {
	c := validConfig()
	c.Network.Interface = "bridge-test-nonexistent-interface"
	if err := c.CheckInterface(); err == nil {
		t.Fatal("accepted missing interface")
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback == 0 {
			continue
		}
		c.Network.Interface = iface.Name
		if err := c.CheckInterface(); err == nil {
			t.Fatal("accepted documentation-only address on loopback interface")
		}
		return
	}
	t.Skip("no loopback interface available for address mismatch check")
}
