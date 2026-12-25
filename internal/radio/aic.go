package radio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var aicAlias = regexp.MustCompile(`^sdio:c[0-9A-Fa-f]{2}vC8A1d(C08D|0082)$`)

func matchAIC(sys *os.Root, device string) error {
	dir, err := sys.Open("bus/sdio/devices")
	if err != nil {
		return err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	card := ""
	for _, name := range names {
		data, err := sys.ReadFile("bus/sdio/devices/" + name + "/modalias")
		if err != nil {
			return err
		}
		match := aicAlias.FindStringSubmatch(strings.TrimSpace(string(data)))
		if match == nil {
			continue
		}
		// Multiple functions on the same SDIO card share one firmware bundle.
		idx := strings.LastIndexByte(name, ':')
		if idx <= 0 || match[1] != device || (card != "" && card != name[:idx]) {
			return errors.New("ambiguous or mismatched AIC radio")
		}
		card = name[:idx]
	}
	if card == "" {
		return errors.New("installed AIC radio not detected")
	}
	return nil
}

func verifyAIC(sys *os.Root, device string) error {
	alias, err := sys.ReadFile("class/net/wlan0/device/modalias")
	driver, driverErr := sys.Readlink("class/net/wlan0/device/driver")
	match := aicAlias.FindStringSubmatch(strings.TrimSpace(string(alias)))
	if err != nil || driverErr != nil || filepath.Base(driver) != "aicwf_sdio" || match == nil || match[1] != device {
		return errors.New("unexpected AIC interface binding")
	}
	return nil
}

// EnsureAIC prepares a known SDIO radio only when the stock bundle matches.
// A repeated invocation must preserve the existing connection.
func EnsureAIC(ctx context.Context, sys *os.Root, bundlePath, country, mac, device string, run radioCommand) (result error) {
	if err := matchAIC(sys, device); err != nil {
		return err
	}
	if _, err := sys.Stat("module/aic8800_fdrv"); err == nil {
		if err := verifyAIC(sys, device); err != nil {
			return err
		}
		return verifyNetwork(ctx, sys, country, mac, run)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, path := range []string{"module/aic8800_bsp", "module/brcmfmac", "class/net/wlan0"} {
		if _, err := sys.Stat(path); !errors.Is(err, os.ErrNotExist) {
			return errors.New("radio already in use")
		}
	}
	const parameter = "module/firmware_class/parameters/path"
	prior, err := sys.ReadFile(parameter)
	if err != nil {
		return err
	}
	if err = sys.WriteFile(parameter, []byte(bundlePath+"\n"), 0); err != nil {
		return err
	}
	defer func() {
		result = errors.Join(result, sys.WriteFile(parameter, prior, 0))
		if result != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			for _, name := range []string{"aic8800_fdrv", "aic8800_bsp"} {
				if _, err := sys.Stat("module/" + name); err == nil {
					_, err = run(cleanup, "modprobe", "-r", name)
					result = errors.Join(result, err)
				}
			}
		}
	}()
	// modprobe resolves cfg80211 and the BSP from modules.dep.
	if _, err = run(ctx, "modprobe", "aic8800_fdrv"); err != nil {
		return err
	}
	if err = waitFor(ctx, func() bool { return verifyAIC(sys, device) == nil }); err != nil {
		return err
	}
	if err = configureLink(ctx, country, mac, run); err != nil {
		return err
	}
	return verifyNetwork(ctx, sys, country, mac, run)
}
