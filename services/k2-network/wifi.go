package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/radio"
)

const installedRadioPath = ".k2-unlocked/system/platform/wifi/radio"
const savedWiFiProfile = ".k2-unlocked/system/platform/network/wpa_supplicant.conf"
const wifiInterfaces = "\nauto wlan0\niface wlan0 inet dhcp\n    wifi-config-path /run/k2-unlocked/wpa_supplicant.conf\n"

var radioCountry = regexp.MustCompile(`^(00|[A-Z]{2})$`)
var radioMAC = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

func readSavedWiFi(storage *os.Root) ([]byte, error) {
	dir, err := bootfile.OpenDir(storage, filepath.Dir(savedWiFiProfile))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return bootfile.Read(dir, filepath.Base(savedWiFiProfile), 64<<10, true)
}

func runtimeWiFiProfile(storage *os.Root, country string, required bool) ([]byte, error) {
	saved, err := readSavedWiFi(storage)
	if !required && errors.Is(err, os.ErrNotExist) {
		return []byte("ctrl_interface=/run/wpa_supplicant\nupdate_config=1\ncountry=" + country + "\n"), nil
	}
	if err != nil {
		return nil, err
	}
	if len(saved) == 0 {
		return nil, errors.New("saved Wi-Fi profile is empty")
	}
	return saved, nil
}

func stageRadioFirmware(sys, installed *os.Root, temp string) error {
	prefix, err := radio.BroadcomFirmware(sys)
	if err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(temp, "brcm"), 0700); err != nil {
		return err
	}
	for _, input := range []struct {
		name, output string
		limit        int64
	}{
		{prefix + ".bin", "brcm/" + prefix + ".bin", 4 << 20},
		{prefix + ".txt", "brcm/" + prefix + ".txt", 128 << 10},
		{"radio-country.get", "radio-country.get", 4096},
	} {
		content, err := bootfile.Read(installed, input.name, input.limit, true)
		if err != nil {
			return err
		}
		if len(content) == 0 {
			return fmt.Errorf("radio input %s is empty", input.name)
		}
		if err := os.WriteFile(filepath.Join(temp, input.output), content, 0600); err != nil {
			return err
		}
	}
	return nil
}

func activateRadio(installed *os.Root, runtime, country, mac string) error {
	temp, err := os.MkdirTemp(runtime, "wifi-firmware-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	sys, err := os.OpenRoot("/sys")
	if err != nil {
		return err
	}
	defer sys.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	device, err := aicDevice(installed)
	if err != nil {
		return err
	}
	if device != "" {
		if err := stageAIC(installed, temp, device); err != nil {
			return err
		}
		return radio.EnsureAIC(ctx, sys, temp, country, mac, device, radio.RunCommand)
	}
	expected, err := bootfile.Read(installed, "radio-country.expected", 4096, true)
	if err != nil {
		return err
	}
	if len(expected) == 0 {
		return errors.New("radio country readback is empty")
	}
	if err := stageRadioFirmware(sys, installed, temp); err != nil {
		return err
	}
	return radio.Ensure(ctx, sys, temp, country, mac, expected, radio.RunCommand)
}

func prepareWiFi(storage, dst *os.Root, runtime string, required bool) error {
	installed, err := bootfile.OpenDir(storage, installedRadioPath)
	if !required && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer installed.Close()
	info, err := installed.Stat(".")
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return errors.New("installed Wi-Fi radio bundle must be a private root directory")
	}
	countryData, err := bootfile.Read(installed, "country", 8, true)
	if err != nil {
		return err
	}
	macData, err := bootfile.Read(installed, "expected_mac", 32, true)
	if err != nil {
		return err
	}
	country, mac := strings.TrimSpace(string(countryData)), strings.TrimSpace(string(macData))
	if !radioCountry.MatchString(country) || !radioMAC.MatchString(mac) {
		return errors.New("invalid installed Wi-Fi radio country or MAC address")
	}
	profile, err := runtimeWiFiProfile(storage, country, required)
	if err != nil {
		return err
	}
	baseline, err := bootfile.Read(dst, "interfaces", 64<<10, false)
	if err != nil {
		return err
	}
	if err := activateRadio(installed, runtime, country, mac); err != nil {
		return err
	}
	if err := bootfile.Publish(dst, "wpa_supplicant.conf", profile, 0600, true); err != nil {
		return err
	}
	return bootfile.Publish(dst, "interfaces", append(baseline, wifiInterfaces...), 0644, true)
}
