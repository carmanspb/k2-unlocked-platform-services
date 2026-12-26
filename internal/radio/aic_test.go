package radio

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestEnsureAIC(t *testing.T) {
	for _, device := range []string{"C08D", "0082"} {
		t.Run(device, func(t *testing.T) {
			sys, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer sys.Close()
			mkdir := func(path string) {
				t.Helper()
				if err := sys.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, value string) {
				t.Helper()
				if err := sys.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			alias := "sdio:c07vC8A1d" + device
			mkdir("module/firmware_class/parameters")
			write("module/firmware_class/parameters/path", "/original")
			mkdir("bus/sdio/devices/mmc1:0001:1")
			write("bus/sdio/devices/mmc1:0001:1/modalias", alias)
			calls := 0
			run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
				calls++
				switch name + " " + strings.Join(args, " ") {
				case "modprobe aic8800_fdrv":
					path, _ := sys.ReadFile("module/firmware_class/parameters/path")
					if string(path) != "/bundle\n" {
						t.Fatal("missing firmware search path")
					}
					mkdir("module/aic8800_fdrv")
					mkdir("class/net/wlan0/device")
					write("class/net/wlan0/device/modalias", alias)
					write("class/net/wlan0/address", fixtureMAC)
					if err := sys.Symlink("/bus/sdio/drivers/aicwf_sdio", "class/net/wlan0/device/driver"); err != nil {
						t.Fatal(err)
					}
					return nil, nil
				case "ip link set dev wlan0 down", "ip link set dev wlan0 address " + fixtureMAC, "iw reg set US":
					return nil, nil
				case "iw dev wlan0 link":
					return []byte("Not connected."), nil
				}
				return radioReplies(ctx, name, args...)
			}
			ensure := func(id string, fn radioCommand) error {
				return EnsureAIC(context.Background(), sys, "/bundle", "US", fixtureMAC, id, fn)
			}
			if ensure("FFFF", run) == nil || calls != 0 {
				t.Fatal("mismatched bundle reached modprobe")
			}
			fail := errors.New("load failure")
			if err := ensure(device, func(context.Context, string, ...string) ([]byte, error) { return nil, fail }); !errors.Is(err, fail) {
				t.Fatal(err)
			}
			if path, _ := sys.ReadFile("module/firmware_class/parameters/path"); string(path) != "/original\n" {
				t.Fatal("firmware search path leaked")
			}
			if err := ensure(device, run); err != nil {
				t.Fatal(err)
			}
			if err := ensure(device, radioReplies); err != nil {
				t.Fatal("running link changed", err)
			}
			mkdir("bus/sdio/devices/mmc2:0001:1")
			write("bus/sdio/devices/mmc2:0001:1/modalias", alias)
			if err := ensure(device, radioReplies); err == nil {
				t.Fatal("multiple cards accepted")
			}
		})
	}
}
