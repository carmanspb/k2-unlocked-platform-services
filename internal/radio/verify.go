package radio

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Ensure reuses an already qualified radio without resetting an active link.
// Prepare remains the cold-boot-only entry point for developer trials.
func Ensure(ctx context.Context, sys *os.Root, bundlePath, country, mac string, expected []byte, run radioCommand) error {
	if _, err := sys.Stat("module/brcmfmac"); errors.Is(err, os.ErrNotExist) {
		return Prepare(ctx, sys, bundlePath, country, mac, expected, run)
	} else if err != nil {
		return err
	}
	return Verify(ctx, sys, bundlePath, country, mac, expected, run)
}

func broadcomPrefix(alias string) string {
	switch strings.TrimSpace(alias) {
	case "sdio:c00v02D0dA9BF":
		return "brcmfmac43456-sdio"
	case "sdio:c00v02D0dA9A6":
		return "brcmfmac43430-sdio"
	}
	return ""
}

// BroadcomFirmware selects the WLAN function before loading brcmfmac.
// Never infer the chip from the printer model or the files left on UDISK.
func BroadcomFirmware(sys *os.Root) (string, error) {
	dir, err := sys.Open("bus/sdio/devices")
	if err != nil {
		return "", err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return "", err
	}
	selected := ""
	for _, name := range names {
		// Both SDIO functions can advertise the same class and device ID.
		if !strings.HasSuffix(name, ":1") {
			continue
		}
		data, err := sys.ReadFile("bus/sdio/devices/" + name + "/modalias")
		if err != nil {
			return "", err
		}
		prefix := broadcomPrefix(string(data))
		if prefix == "" {
			continue
		}
		if selected != "" {
			return "", errors.New("ambiguous Broadcom WLAN functions")
		}
		selected = prefix
	}
	if selected == "" {
		return "", errors.New("no supported Broadcom WLAN function")
	}
	return selected, nil
}

func verifyHardware(sys *os.Root, country string) error {
	modal, err := sys.ReadFile("class/net/wlan0/device/modalias")
	driver, driverErr := sys.Readlink("class/net/wlan0/device/driver")
	if err != nil || driverErr != nil || filepath.Base(driver) != "brcmfmac" ||
		broadcomPrefix(string(modal)) == "" {
		return errors.New("unsupported developer Wi-Fi radio")
	}
	ignoreExpected := "N"
	if country == "00" {
		ignoreExpected = "Y"
	}
	ignored, err := sys.ReadFile("module/brcmfmac/parameters/ignore_country_ie")
	if err != nil || strings.TrimSpace(string(ignored)) != ignoreExpected {
		return errors.New("radio country policy failed verification")
	}
	return nil
}

// Verify checks the current radio without changing its link, MAC, or country.
func Verify(ctx context.Context, sys *os.Root, bundlePath, country, mac string, expected []byte, run radioCommand) error {
	if err := verifyHardware(sys, country); err != nil {
		return err
	}
	if err := verifyNetwork(ctx, sys, country, mac, run); err != nil {
		return err
	}
	output, err := run(ctx, "iw", "dev", "wlan0", "vendor", "recvbin", "0x001018", "0x1", filepath.Join(bundlePath, "radio-country.get"))
	if err != nil {
		return err
	}
	if !bytes.Equal(output, expected) {
		return errors.New("radio-country readback disagrees with staged profile")
	}
	return nil
}

func verifyNetwork(ctx context.Context, sys *os.Root, country, mac string, run radioCommand) error {
	address, err := sys.ReadFile("class/net/wlan0/address")
	if err != nil || strings.TrimSpace(string(address)) != mac {
		return errors.New("radio interface address failed verification")
	}
	capabilities, err := run(ctx, "iw", "list")
	if err != nil || !bytes.Contains(capabilities, []byte("Wiphy phy")) ||
		bytes.Contains(capabilities, []byte("4WAY_HANDSHAKE_STA_PSK")) {
		return errors.New("unsupported radio firmware capabilities")
	}
	if err := waitFor(ctx, func() bool {
		output, err := run(ctx, "iw", "reg", "get")
		return err == nil && RegulatoryMatch(string(output), country)
	}); err != nil {
		return err
	}
	return nil
}
