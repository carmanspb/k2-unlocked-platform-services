package radio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fixtureMAC = "02:00:00:00:00:01"

func loadedRadio(t *testing.T) *os.Root {
	t.Helper()
	path := t.TempDir()
	files := map[string]string{
		"module/brcmfmac/parameters/ignore_country_ie": "N\n",
		"module/firmware_class/parameters/path":        "/original\n",
		"class/net/wlan0/address":                      fixtureMAC + "\n",
		"class/net/wlan0/device/modalias":              "sdio:c00v02D0dA9BF\n",
	}
	for name, data := range files {
		target := filepath.Join(path, name)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/bus/sdio/drivers/brcmfmac", filepath.Join(path, "class/net/wlan0/device/driver")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func radioReplies(ctx context.Context, name string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch name + " " + strings.Join(args, " ") {
	case "iw list":
		return []byte("Wiphy phy0\n"), nil
	case "iw reg get":
		return []byte("global\ncountry US: DFS-FCC\nphy#0\ncountry 99: DFS-UNSET\n"), nil
	case "iw dev wlan0 vendor recvbin 0x001018 0x1 /bundle/radio-country.get":
		return []byte("qualified radio country"), nil
	}
	return nil, errors.New("unexpected radio command")
}

func TestEnsureRunningRadioNeverResetsLink(t *testing.T) {
	sys := loadedRadio(t)
	var commands []string
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		commands = append(commands, name+" "+strings.Join(args, " "))
		return radioReplies(ctx, name, args...)
	}
	for range 2 {
		if err := Ensure(context.Background(), sys, "/bundle", "US", fixtureMAC, []byte("qualified radio country"), run); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"iw list", "iw reg get", "iw dev wlan0 vendor recvbin 0x001018 0x1 /bundle/radio-country.get"}
	if !reflect.DeepEqual(commands, append(want, want...)) {
		t.Fatalf("unexpected radio mutations: %v", commands)
	}
	data, _ := sys.ReadFile("module/firmware_class/parameters/path")
	if string(data) != "/original\n" {
		t.Fatal("firmware search path changed on reuse")
	}
}

func TestEnsureRunningRadioRejectsMismatchesWithoutReset(t *testing.T) {
	for _, kind := range []string{"address", "country-policy", "driver", "capabilities", "regulatory", "radio-country"} {
		t.Run(kind, func(t *testing.T) {
			sys := loadedRadio(t)
			if kind == "address" {
				if err := sys.WriteFile("class/net/wlan0/address", []byte("02:00:00:00:00:02"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "country-policy" {
				if err := sys.WriteFile("module/brcmfmac/parameters/ignore_country_ie", []byte("Y"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "driver" {
				if err := sys.Remove("class/net/wlan0/device/driver"); err != nil {
					t.Fatal(err)
				}
			}
			var mutation bool
			run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
				key := name + " " + strings.Join(args, " ")
				if name != "iw" || (key != "iw list" && key != "iw reg get" && !strings.Contains(key, " vendor recvbin ")) {
					mutation = true
				}
				if kind == "capabilities" && key == "iw list" {
					return []byte("Wiphy phy0\n4WAY_HANDSHAKE_STA_PSK\n"), nil
				}
				if kind == "regulatory" && key == "iw reg get" {
					return []byte("global\ncountry CA: DFS-FCC\n"), nil
				}
				if kind == "radio-country" && strings.Contains(key, " vendor recvbin ") {
					return []byte("wrong readback"), nil
				}
				return radioReplies(ctx, name, args...)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()
			if err := Ensure(ctx, sys, "/bundle", "US", fixtureMAC, []byte("qualified radio country"), run); err == nil || mutation {
				t.Fatalf("mismatch accepted or radio reset: %v", err)
			}
		})
	}
}

func TestEnsureColdRadioInitializesAndRestoresFirmwarePath(t *testing.T) {
	for _, alias := range []string{"sdio:c00v02D0dA9BF", "sdio:c00v02D0dA9A6"} {
		t.Run(alias, func(t *testing.T) { testColdRadio(t, alias) })
	}
}

func testColdRadio(t *testing.T, alias string) {
	sys := loadedRadio(t)
	if err := sys.WriteFile("class/net/wlan0/device/modalias", []byte(alias), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(sys.Name(), "module/brcmfmac")); err != nil {
		t.Fatal(err)
	}
	var changes []string
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		key := name + " " + strings.Join(args, " ")
		switch key {
		case "modprobe brcmfmac feature_disable=0x2000 ignore_country_ie=0":
			changes = append(changes, key)
			if err := os.MkdirAll(filepath.Join(sys.Name(), "module/brcmfmac/parameters"), 0700); err != nil {
				return nil, err
			}
			return nil, sys.WriteFile("module/brcmfmac/parameters/ignore_country_ie", []byte("N\n"), 0600)
		case "ip link set dev wlan0 down", "ip link set dev wlan0 address " + fixtureMAC, "iw reg set US":
			changes = append(changes, key)
			return nil, nil
		case "iw dev wlan0 link":
			return []byte("Not connected."), nil
		}
		return radioReplies(ctx, name, args...)
	}
	if err := Ensure(context.Background(), sys, "/bundle", "US", fixtureMAC, []byte("qualified radio country"), run); err != nil {
		t.Fatal(err)
	}
	data, _ := sys.ReadFile("module/firmware_class/parameters/path")
	if len(changes) != 4 || string(data) != "/original\n" {
		t.Fatalf("cold initialization or restoration failed: %v", changes)
	}
}

func TestEnsureRunningWorldCountryKeepsStockPolicy(t *testing.T) {
	sys := loadedRadio(t)
	if err := sys.WriteFile("module/brcmfmac/parameters/ignore_country_ie", []byte("Y\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "iw" && strings.Join(args, " ") == "reg get" {
			return []byte("global\ncountry 00: DFS-UNSET\nphy#0\ncountry 99: DFS-UNSET\n"), nil
		}
		return radioReplies(ctx, name, args...)
	}
	if err := Ensure(context.Background(), sys, "/bundle", "00", fixtureMAC, []byte("qualified radio country"), run); err != nil {
		t.Fatal(err)
	}
}

func TestBroadcomFirmwareSelection(t *testing.T) {
	sys := loadedRadio(t)
	for _, name := range []string{"mmc1:0001:1", "mmc1:0001:2"} {
		if err := os.MkdirAll(filepath.Join(sys.Name(), "bus/sdio/devices", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ first, second, want string }{
		{"c00v02D0dA9A6", "c02v02D0dA9A6", "brcmfmac43430-sdio"},
		{"c00v02D0dA9BF", "c02v02D0dA9BF", "brcmfmac43456-sdio"},
		{"c00v02D0dA9A6", "c00v02D0dA9A6", "brcmfmac43430-sdio"},
		{"c00vFFFFdA9A6", "c02v02D0dA9A6", ""},
	} {
		for fn, alias := range map[string]string{"1": tc.first, "2": tc.second} {
			if err := sys.WriteFile("bus/sdio/devices/mmc1:0001:"+fn+"/modalias", []byte("sdio:"+alias+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := BroadcomFirmware(sys)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%v: %q, %v", tc, got, err)
		}
	}
	for _, name := range []string{"mmc1:0001:1", "mmc2:0001:1"} {
		dir := "bus/sdio/devices/" + name
		if err := os.MkdirAll(filepath.Join(sys.Name(), dir), 0700); err != nil {
			t.Fatal(err)
		}
		if err := sys.WriteFile(dir+"/modalias", []byte("sdio:c00v02D0dA9A6\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := BroadcomFirmware(sys); err == nil {
		t.Fatal("accepted two matching cards")
	}
}
