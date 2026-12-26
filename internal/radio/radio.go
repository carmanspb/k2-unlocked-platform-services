package radio

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
)

type radioCommand func(context.Context, string, ...string) ([]byte, error)

func RunCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	return command.Run(ctx, 256<<10, name, args...)
}

func waitFor(ctx context.Context, test func() bool) error {
	for attempt := range 5 {
		if test() {
			return nil
		}
		if attempt == 4 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("radio readiness timed out")
}

func RegulatoryMatch(output, country string) bool {
	var section string
	var managed bool
	globals := 0
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "global":
			section, managed = "global", false
		case strings.HasPrefix(line, "phy#"):
			section, managed = "phy", strings.Contains(line, "self-managed")
		case strings.HasPrefix(line, "country "):
			fields := strings.Fields(line)
			if len(fields) < 2 {
				return false
			}
			code := strings.TrimSuffix(fields[1], ":")
			switch section {
			case "global":
				globals++
				if code != country {
					return false
				}
			case "phy":
				if code != country && (managed || (code != "00" && code != "99")) {
					return false
				}
			default:
				return false
			}
		}
	}
	return globals == 1
}

func Prepare(ctx context.Context, sys *os.Root, bundlePath, country, mac string, expected []byte, run radioCommand) (result error) {
	const parameter = "module/firmware_class/parameters/path"
	if _, err := sys.Stat("module/brcmfmac"); !errors.Is(err, os.ErrNotExist) {
		return errors.New("brcmfmac must be unloaded before developer radio preparation")
	}
	priorPath, err := sys.ReadFile(parameter)
	if err != nil {
		return err
	}
	if err := sys.WriteFile(parameter, []byte(bundlePath+"\n"), 0); err != nil {
		return err
	}
	loaded := false
	defer func() {
		restore := sys.WriteFile(parameter, priorPath, 0)
		if result != nil || restore != nil {
			var unload error
			if loaded {
				cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_, unload = run(cleanup, "modprobe", "-r", "brcmfmac")
			}
			result = errors.Join(result, restore, unload)
		}
	}()
	ignore := "0"
	if country == "00" {
		ignore = "1"
	}
	if _, err := run(ctx, "modprobe", "brcmfmac", "feature_disable=0x2000", "ignore_country_ie="+ignore); err != nil {
		return err
	}
	loaded = true
	if err := waitFor(ctx, func() bool {
		_, err := sys.Stat("class/net/wlan0/address")
		return err == nil
	}); err != nil {
		return err
	}
	return configureRadio(ctx, sys, bundlePath, country, mac, expected, run)
}

func configureRadio(ctx context.Context, sys *os.Root, bundlePath, country, mac string, expected []byte, run radioCommand) error {
	if err := verifyHardware(sys, country); err != nil {
		return err
	}
	if err := configureLink(ctx, country, mac, run); err != nil {
		return err
	}
	return Verify(ctx, sys, bundlePath, country, mac, expected, run)
}

func configureLink(ctx context.Context, country, mac string, run radioCommand) error {
	for _, args := range [][]string{
		{"ip", "link", "set", "dev", "wlan0", "down"},
		{"ip", "link", "set", "dev", "wlan0", "address", mac},
		{"iw", "reg", "set", country},
	} {
		if _, err := run(ctx, args[0], args[1:]...); err != nil {
			return err
		}
	}
	link, err := run(ctx, "iw", "dev", "wlan0", "link")
	if err != nil || strings.TrimSpace(string(link)) != "Not connected." {
		return errors.New("radio must be disconnected during preparation")
	}
	return nil
}
