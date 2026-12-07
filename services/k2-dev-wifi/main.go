package main

import (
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
	"github.com/carmanspb/k2-unlocked-platform-services/internal/radio"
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
	if err := radio.Prepare(ctx, sys, bundlePath, strings.TrimSpace(string(data["country"])), strings.TrimSpace(string(data["expected_mac"])), data["radio-country.expected"], radio.RunCommand); err != nil {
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
