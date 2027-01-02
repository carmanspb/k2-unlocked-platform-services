package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestStockEthernetMAC(t *testing.T) {
	// Independent known vectors from the prior kernel compatibility check.
	for _, tc := range []struct{ sid, mac string }{
		{"000102030405060708090a0b0c0d0e0f", "1a:ef:e9:af:e0:29"},
		{"00680000000000000000000000000000", "4a:a6:02:f2:5d:68"},
	} {
		sid, err := hex.DecodeString(tc.sid)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			mac, err := stockEthernetMAC(sid)
			if err != nil || mac.String() != tc.mac || mac[0]&3 != 2 {
				t.Fatalf("stock mapping: %v, %v; want %s", mac, err, tc.mac)
			}
		}
	}
	for _, invalid := range [][]byte{nil, make([]byte, 15), make([]byte, 17),
		make([]byte, 16), bytes.Repeat([]byte{0xff}, 16)} {
		if mac, err := stockEthernetMAC(invalid); err == nil || mac != nil {
			t.Fatal("invalid chip ID produced an address")
		}
	}
}

const fixtureSID = "bus/nvmem/devices/sunxi-sid7"

func writeSysfs(t *testing.T, root, path string, value []byte) {
	t.Helper()
	target := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, value, 0600); err != nil {
		t.Fatal(err)
	}
}

func ethernetFixture(t *testing.T, root, flags, assignment, model string) {
	t.Helper()
	writeSysfs(t, root, eth0+"/device/of_node/compatible", []byte(model+"\x00allwinner,sun8i-h3-emac\x00"))
	writeSysfs(t, root, eth0+"/flags", []byte(flags+"\n"))
	writeSysfs(t, root, eth0+"/addr_assign_type", []byte(assignment+"\n"))
}

func sidFixture(t *testing.T, root, model string, raw []byte) {
	t.Helper()
	writeSysfs(t, root, fixtureSID+"/of_node/compatible", []byte(model+"\x00"))
	writeSysfs(t, root, fixtureSID+"/nvmem", raw)
}

func TestPrepareEthernetMAC(t *testing.T) {
	root := t.TempDir()
	ethernetFixture(t, root, "0x1002", "1", "allwinner,sun20i-d1-emac")
	sid, _ := hex.DecodeString("000102030405060708090a0b0c0d0e0f")
	// Only bytes 0..15 belong to chipid@0, not the rest of the OTP.
	sidFixture(t, root, "allwinner,sun20i-d1-sid", append(sid, bytes.Repeat([]byte{0x55}, 240)...))
	calls := 0
	set := func(mac net.HardwareAddr) error {
		calls++
		if mac.String() != "1a:ef:e9:af:e0:29" {
			t.Fatalf("wrong Ethernet identity: %s", mac)
		}
		// The kernel changes addr_assign_type to NET_ADDR_SET on assignment.
		writeSysfs(t, root, eth0+"/addr_assign_type", []byte("3\n"))
		return nil
	}
	for range 2 {
		if err := prepareEthernetMAC(root, set); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("expected one assignment, got %d", calls)
	}
}

func TestPrepareEthernetMACSkipsUnchangedInterfaces(t *testing.T) {
	for _, tc := range []struct{ name, flags, assignment, model string }{
		{"no Ethernet", "", "", ""},
		{"permanent", "0x1002", "0", "allwinner,sun20i-d1-emac"},
		{"stolen", "0x1002", "2", "allwinner,sun20i-d1-emac"},
		{"manually set", "0x1002", "3", "allwinner,sun20i-d1-emac"},
		{"active random", "0x1003", "1", "allwinner,sun20i-d1-emac"},
		{"other hardware", "0x1002", "1", "vendor,other-emac"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			// An absent Ethernet interface with a present Wi-Fi interface must
			// not trigger a SID lookup or MAC assignment.
			writeSysfs(t, root, "class/net/wlan0/addr_assign_type", []byte("1\n"))
			if tc.model != "" {
				ethernetFixture(t, root, tc.flags, tc.assignment, tc.model)
			}
			if err := prepareEthernetMAC(root, func(net.HardwareAddr) error {
				t.Fatal("unexpected MAC assignment")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPrepareEthernetMACRejectsBadSID(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		sid         []byte
	}{
		{"missing provider", "", nil},
		{"foreign provider", "vendor,other-sid", bytes.Repeat([]byte{1}, 16)},
		{"short read", "allwinner,sun20i-d1-sid", bytes.Repeat([]byte{1}, 15)},
		{"empty chip ID", "allwinner,sun20i-d1-sid", make([]byte, 16)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			ethernetFixture(t, root, "0x1002", "1", "allwinner,sun20i-d1-emac")
			if tc.model != "" {
				sidFixture(t, root, tc.model, tc.sid)
			}
			if err := prepareEthernetMAC(root, func(net.HardwareAddr) error {
				t.Fatal("invalid SID triggered MAC assignment")
				return nil
			}); err == nil {
				t.Fatal("expected SID failure")
			}
		})
	}
}

func TestPrepareEthernetMACReportsAssignmentFailure(t *testing.T) {
	root := t.TempDir()
	ethernetFixture(t, root, "0x1002", "1", "allwinner,sun20i-d1-emac")
	sidFixture(t, root, "allwinner,sun20i-d1-sid", bytes.Repeat([]byte{1}, 16))
	failed := errors.New("synthetic assignment failure")
	err := prepareEthernetMAC(root, func(net.HardwareAddr) error { return failed })
	if !errors.Is(err, failed) {
		t.Fatalf("assignment error lost: %v", err)
	}
}
