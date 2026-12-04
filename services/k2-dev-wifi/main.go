package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

type input struct {
	name  string
	limit int64
}

var inputs = []input{
	{"country", 8}, {"expected_mac", 32}, {"interfaces", 64 << 10},
	{"wpa_supplicant.conf", 64 << 10}, {"brcmfmac43456-sdio.bin", 4 << 20},
	{"brcmfmac43456-sdio.txt", 128 << 10}, {"radio-country.get", 4096},
	{"radio-country.expected", 4096},
}

var countryCode = regexp.MustCompile(`^(00|[A-Z]{2})$`)
var macAddress = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

func loadProfile(storage *os.Root) (map[string][]byte, error) {
	const path = ".k2-unlocked/system/platform/wifi/staged"
	info, err := storage.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != 0 {
		return nil, errors.New("staged Wi-Fi profile must be a private root directory")
	}
	profile, err := bootfile.OpenDir(storage, path)
	if err != nil {
		return nil, err
	}
	defer profile.Close()
	data := make(map[string][]byte)
	for _, item := range inputs {
		content, err := bootfile.Read(profile, item.name, item.limit, true)
		if err != nil {
			return nil, err
		}
		if len(content) == 0 {
			return nil, fmt.Errorf("staged Wi-Fi file %s is empty", item.name)
		}
		data[item.name] = content
	}
	return data, validateProfile(data)
}

func validateProfile(data map[string][]byte) error {
	country := strings.TrimSpace(string(data["country"]))
	mac := strings.TrimSpace(string(data["expected_mac"]))
	if !countryCode.MatchString(country) || !macAddress.MatchString(mac) {
		return errors.New("invalid radio country or interface address")
	}
	lines := strings.Split(string(data["wpa_supplicant.conf"]), "\n")
	matches := 0
	for _, line := range lines {
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(key) == "country" {
			if strings.TrimSpace(value) != country {
				return errors.New("Wi-Fi configuration country disagrees with the staged radio country")
			}
			matches++
		}
	}
	if matches != 1 {
		return errors.New("Wi-Fi configuration must specify one country")
	}
	return nil
}

type radioCommand func(context.Context, string, ...string) ([]byte, error)

func runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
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

func regulatoryMatch(output, country string) bool {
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

func prepareRadio(ctx context.Context, sys *os.Root, bundlePath, country, mac string, expected []byte, run radioCommand) (result error) {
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
	modal, err := sys.ReadFile("class/net/wlan0/device/modalias")
	driver, driverErr := sys.Readlink("class/net/wlan0/device/driver")
	if err != nil || driverErr != nil || filepath.Base(driver) != "brcmfmac" ||
		strings.TrimSpace(string(modal)) != "sdio:c00v02D0dA9BF" {
		return errors.New("unsupported developer Wi-Fi radio")
	}
	ignoreExpected := "N"
	if ignore == "1" {
		ignoreExpected = "Y"
	}
	ignored, err := sys.ReadFile("module/brcmfmac/parameters/ignore_country_ie")
	if err != nil || strings.TrimSpace(string(ignored)) != ignoreExpected {
		return errors.New("radio country policy failed verification")
	}
	for _, args := range [][]string{
		{"ip", "link", "set", "dev", "wlan0", "down"},
		{"ip", "link", "set", "dev", "wlan0", "address", mac},
		{"iw", "reg", "set", country},
	} {
		if _, err := run(ctx, args[0], args[1:]...); err != nil {
			return err
		}
	}
	address, err := sys.ReadFile("class/net/wlan0/address")
	if err != nil || strings.TrimSpace(string(address)) != mac {
		return errors.New("radio interface address failed verification")
	}
	link, err := run(ctx, "iw", "dev", "wlan0", "link")
	if err != nil || strings.TrimSpace(string(link)) != "Not connected." {
		return errors.New("radio must be disconnected during preparation")
	}
	capabilities, err := run(ctx, "iw", "list")
	if err != nil || !bytes.Contains(capabilities, []byte("Wiphy phy")) ||
		bytes.Contains(capabilities, []byte("4WAY_HANDSHAKE_STA_PSK")) {
		return errors.New("unsupported radio firmware capabilities")
	}
	if err := waitFor(ctx, func() bool {
		output, err := run(ctx, "iw", "reg", "get")
		return err == nil && regulatoryMatch(string(output), country)
	}); err != nil {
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

func run() error {
	mount := flag.String("mount", udisk.Mount, "UDISK mount")
	device := flag.String("device", udisk.Device, "expected UDISK device")
	runtime := flag.String("runtime", "/run/k2-unlocked", "runtime directory")
	flag.Parse()

	storage, err := udisk.Open(*mount, *device)
	if err != nil {
		return err
	}
	defer storage.Close()
	data, err := loadProfile(storage)
	if err != nil || data == nil {
		return err
	}
	dst, err := os.OpenRoot(*runtime)
	if err != nil {
		return err
	}
	defer dst.Close()
	if _, err := bootfile.Read(dst, "interfaces", 64<<10, false); err != nil {
		return fmt.Errorf("baseline interface settings unavailable: %w", err)
	}
	bundlePath, err := os.MkdirTemp(*runtime, "wifi-firmware-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(bundlePath)
	bundle, err := os.OpenRoot(bundlePath)
	if err != nil {
		return err
	}
	defer bundle.Close()
	if err := bundle.Mkdir("brcm", 0700); err != nil {
		return err
	}
	for _, name := range []string{"brcmfmac43456-sdio.bin", "brcmfmac43456-sdio.txt", "radio-country.get"} {
		path := name
		if name != "radio-country.get" {
			path = filepath.Join("brcm", name)
		}
		if err := bootfile.Publish(bundle, path, data[name], 0600, false); err != nil {
			return err
		}
	}
	sys, err := os.OpenRoot("/sys")
	if err != nil {
		return err
	}
	defer sys.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := prepareRadio(ctx, sys, bundlePath, strings.TrimSpace(string(data["country"])), strings.TrimSpace(string(data["expected_mac"])), data["radio-country.expected"], runCommand); err != nil {
		return err
	}
	if err := bootfile.Publish(dst, "wpa_supplicant.conf", data["wpa_supplicant.conf"], 0600, true); err != nil {
		return err
	}
	return bootfile.Publish(dst, "interfaces", data["interfaces"], 0644, true)
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
