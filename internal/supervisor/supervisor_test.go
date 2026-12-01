package supervisor

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/danielgary/shairport-sonos/internal/config"
)

func TestDiscoveryCoexistenceRequiresExplicitOptIn(t *testing.T) {
	c := config.Defaults()
	c.Network.Interface = "eth0"
	for _, value := range []string{"", "false", "true", "tru", "1"} {
		t.Run("value="+value, func(t *testing.T) {
			t.Setenv("BRIDGE_MDNS_ALLOW_OTHER_STACKS", value)
			got, err := discoveryConfiguration(c, Identity{ID: "02aabbccddee"})
			if value == "tru" || value == "1" {
				if err == nil {
					t.Fatal("invalid coexistence option accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			exclusive := "yes"
			if value == "true" {
				exclusive = "no"
			}
			for _, expected := range []string{"disallow-other-stacks=" + exclusive + "\n", "publish-addresses=" + exclusive + "\n", "allow-interfaces=eth0\n", "use-ipv6=no\n", "publish-aaaa-on-ipv4=no\n"} {
				if !strings.Contains(got, expected) {
					t.Fatalf("missing %q in %s", expected, got)
				}
			}
		})
	}
}

func TestReceiverConfigurationsAreIsolatedAndKeepLegacyDefaults(t *testing.T) {
	directory := t.TempDir()
	var paths []string
	for i := 0; i < 2; i++ {
		c := config.Defaults()
		c.Network.Interface = "eth0"
		c.Network.LANAddress = "192.0.2.10"
		c.Runtime.Socket = filepath.Join(directory, fmt.Sprintf("endpoint%d", i), "receiver.sock")
		c.Receiver.Port += i
		c.Receiver.UDPPortBase += 10 * i
		id := Identity{Name: fmt.Sprintf("Room %d", i), ID: fmt.Sprintf("02aabbccdd%02x", i)}
		path, err := writeReceiverConfiguration(c, id)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, expected := range []string{fmt.Sprintf("port = %d;", c.Receiver.Port), fmt.Sprintf("udp_port_base = %d; udp_port_range = 10;", c.Receiver.UDPPortBase), fmt.Sprintf("socket_path = %q;", c.Runtime.Socket), fmt.Sprintf("identity = %q;", id.ID), fmt.Sprintf("name = %q;", id.Name)} {
			if !strings.Contains(string(data), expected) {
				t.Fatalf("missing %q in receiver configuration", expected)
			}
		}
	}
	if paths[0] == paths[1] {
		t.Fatal("endpoint configuration paths collided")
	}
	first, _ := os.ReadFile(paths[0])
	if !strings.Contains(string(first), "name = \"Room 0\";") {
		t.Fatal("second endpoint overwrote first configuration")
	}
}

func TestSharedDiscoveryStartsOnlyReceiverAndReapsIt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux runtime process integration")
	}
	directory := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(executable, "'", "'\\''") + "' -test.run=^TestSupervisedReceiverProcess$ -- \"$@\"\n"
	if err = os.WriteFile(filepath.Join(directory, "shairport-sync"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", directory)
	t.Setenv("BRIDGE_SUPERVISOR_CHILD", "1")
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path=/must-not-use-host-bus")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	c := config.Defaults()
	c.Network.LANAddress = "127.0.0.1"
	c.Receiver.Port = port
	c.Runtime.Socket = filepath.Join(directory, "endpoint", "receiver.sock")
	c.Runtime.SharedDiscovery = true
	g := New()
	defer g.Stop()
	if err = g.Start(context.Background(), c, Identity{Name: "Synthetic", ID: "02aabbccddee"}); err != nil {
		t.Fatal(err)
	}
	if len(g.children) != 1 || filepath.Base(g.children[0].cmd.Path) != "shairport-sync" {
		t.Fatal("shared mode launched discovery children")
	}
	if os.Getenv("DBUS_SYSTEM_BUS_ADDRESS") != "unix:path=/must-not-use-host-bus" {
		t.Fatal("supervisor changed its parent's discovery environment")
	}
	g.Stop()
	select {
	case <-g.children[0].done:
	default:
		t.Fatal("receiver was not reaped")
	}
}

func TestOccupiedReceiverPortFailsBeforeDiscoveryStarts(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	c := config.Defaults()
	c.Network.LANAddress = "127.0.0.1"
	c.Receiver.Port = listener.Addr().(*net.TCPAddr).Port
	g := New()
	defer g.Stop()
	err = g.Start(context.Background(), c, Identity{Name: "Synthetic", ID: "02aabbccddee"})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("AirPlay TCP %d bind conflict", c.Receiver.Port)) {
		t.Fatalf("missing configured port conflict: %v", err)
	}
	if len(g.children) != 0 {
		t.Fatal("discovery started despite receiver bind conflict")
	}
}

func TestSupervisedReceiverProcess(t *testing.T) {
	if os.Getenv("BRIDGE_SUPERVISOR_CHILD") != "1" {
		return
	}
	if os.Getenv("DBUS_SYSTEM_BUS_ADDRESS") != discoveryBusAddress {
		os.Exit(31)
	}
	data, err := os.ReadFile(os.Args[len(os.Args)-1])
	if err != nil {
		os.Exit(32)
	}
	portMatch := regexp.MustCompile(` port = (\d+);`).FindStringSubmatch(string(data))
	if len(portMatch) != 2 {
		os.Exit(33)
	}
	port, _ := strconv.Atoi(portMatch[1])
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		os.Exit(34)
	}
	for {
		conn, err := l.Accept()
		if err != nil {
			os.Exit(35)
		}
		conn.Close()
	}
}

func TestIdentityPersistsAndRejectsSilentRename(t *testing.T) {
	c := config.Defaults()
	c.Runtime.StateDir = t.TempDir()
	first, e := LoadIdentity(c)
	if e != nil {
		t.Fatal(e)
	}
	second, e := LoadIdentity(c)
	if e != nil || first != second {
		t.Fatalf("identity changed: %v %v %v", first, second, e)
	}
	c.Receiver.Name = "Different receiver"
	if _, e = LoadIdentity(c); e == nil {
		t.Fatal("silently replaced saved identity")
	}
}
func TestInvalidIdentityIsNotOverwritten(t *testing.T) {
	for _, data := range []string{"{broken", strings.Repeat("x", 4097)} {
		t.Run(data[:7], func(t *testing.T) {
			c := config.Defaults()
			c.Runtime.StateDir = t.TempDir()
			p := filepath.Join(c.Runtime.StateDir, "identity.json")
			if e := os.WriteFile(p, []byte(data), 0600); e != nil {
				t.Fatal(e)
			}
			if _, e := LoadIdentity(c); e == nil {
				t.Fatal("accepted broken identity")
			}
			got, _ := os.ReadFile(p)
			if string(got) != data {
				t.Fatal("replaced broken identity")
			}
		})
	}
}
