package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"regexp"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

var validHostname = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func applyHostname(socket string, apply func([]byte) error) error {
	var result struct{ Hostname string }
	if err := control.Call(context.Background(), socket, "factory.hostname", &result); err != nil {
		return err
	}
	if !validHostname.MatchString(result.Hostname) {
		return errors.New("system API returned an invalid hostname")
	}
	return apply([]byte(result.Hostname))
}

func prepareInterfaces(src, dst *os.Root, private bool) error {
	data, err := bootfile.Read(src, "interfaces", 64<<10, false)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("interface profile is empty")
	}
	wifi, err := bootfile.Read(src, "wpa_supplicant.conf", 64<<10, private)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if len(wifi) == 0 {
			return errors.New("supplicant profile is empty")
		}
		if err := bootfile.Publish(dst, "wpa_supplicant.conf", wifi, 0600, true); err != nil {
			return err
		}
	}
	return bootfile.Publish(dst, "interfaces", data, 0644, true)
}

func run() error {
	socket := flag.String("socket", control.Socket, "system API socket")
	mount := flag.String("mount", udisk.Mount, "UDISK mount")
	device := flag.String("device", udisk.Device, "expected UDISK device")
	profile := flag.String("profile", "/etc/k2-unlocked/network", "bundled network profile directory")
	persistent := flag.Bool("persistent", false, "read the network profile from verified UDISK")
	wifi := flag.Bool("wifi", false, "prepare Wi-Fi from the installed radio bundle")
	ssh := flag.Bool("ssh", false, "prepare persistent Dropbear credentials")
	sshOnly := flag.Bool("ssh-only", false, "prepare Dropbear credentials without configuring networking")
	sshReport := flag.Bool("ssh-report", false, "record the SSH preparation result on verified UDISK")
	runtime := flag.String("runtime", "/run/k2-unlocked", "runtime directory")
	passwordHash := flag.String("password-hash", "/etc/k2-unlocked/root-password.sha512", "packaged initial root password hash")
	flag.Parse()

	if *sshOnly {
		return runSSH(*mount, *device, *passwordHash, *runtime, *sshReport)
	}
	if err := applyHostname(*socket, syscall.Sethostname); err != nil {
		return fmt.Errorf("prepare hostname: %w", err)
	}
	if err := os.MkdirAll(*runtime, 0755); err != nil {
		return err
	}
	dst, err := os.OpenRoot(*runtime)
	if err != nil {
		return err
	}
	defer dst.Close()

	var storage *os.Root
	if *persistent || *ssh || *wifi {
		storage, err = udisk.Open(*mount, *device)
		if err != nil {
			return err
		}
		defer storage.Close()
	}
	var src *os.Root
	if *persistent {
		src, err = bootfile.OpenDir(storage, ".k2-unlocked/system/platform/network")
	} else {
		src, err = os.OpenRoot(*profile)
	}
	if err != nil {
		return err
	}
	defer src.Close()
	if err := prepareInterfaces(src, dst, *persistent); err != nil {
		return fmt.Errorf("prepare interfaces: %w", err)
	}
	if storage != nil {
		if err := prepareWiFi(storage, dst, *runtime); err != nil {
			log.Printf("Wi-Fi preparation unavailable: %v", err)
		}
	}
	if *ssh {
		return prepareStoredSSH(storage, dst, *passwordHash, *runtime, false)
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
