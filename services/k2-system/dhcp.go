package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/command"
)

func dhcpClientArgs(cmdline []byte, iface string) bool {
	args := strings.Split(string(bytes.TrimSuffix(cmdline, []byte{0})), "\x00")
	if len(args) < 3 || filepath.Base(args[0]) != "udhcpc" {
		return false
	}
	for i, arg := range args[:len(args)-1] {
		if arg == "-i" && args[i+1] == iface {
			return true
		}
	}
	return false
}

func refreshDHCP(ctx context.Context, iface string, current func() (string, error)) (string, error) {
	if iface == "" || filepath.Base(iface) != iface || strings.HasPrefix(iface, "-") {
		return "", errors.New("invalid DHCP interface")
	}
	// Use the same client and PID file as Alpine's ifupdown-ng DHCP executor.
	pidfile := "/run/udhcpc." + iface + ".pid"
	data, err := os.ReadFile(pidfile)
	if err == nil {
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if parseErr != nil || pid <= 1 {
			return "", errors.New("invalid DHCP process ID")
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			return "", err
		}
		defer process.Release()
		args, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err == nil {
			if !dhcpClientArgs(args, iface) {
				return "", errors.New("DHCP process does not match the Wi-Fi interface")
			}
			return "", renewWiFiLease(ctx, process.Signal, current)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	previous, err := current()
	if err != nil {
		return "", err
	}
	_, err = command.Run(ctx, 4096, "/sbin/udhcpc", "-b", "-R", "-p", pidfile, "-i", iface)
	return previous, err
}

func renewWiFiLease(ctx context.Context, signal func(os.Signal) error, current func() (string, error)) error {
	address, err := current()
	if err != nil {
		return err
	}
	if address != "" {
		// Release the old lease and let udhcpc deconfigure it before renewal.
		if err := signal(syscall.SIGUSR2); err != nil {
			return err
		}
		if _, err := waitForWiFiAddress(ctx, current, func(address string) bool { return address == "" }); err != nil {
			return err
		}
	}
	return signal(syscall.SIGUSR1)
}

func wifiIPv4(addresses []string) string {
	index := slices.IndexFunc(addresses, func(value string) bool {
		prefix, err := netip.ParsePrefix(value)
		return err == nil && prefix.Addr().Is4() && prefix.Addr().IsGlobalUnicast()
	})
	if index < 0 {
		return ""
	}
	address, _, _ := strings.Cut(addresses[index], "/")
	return address
}

func waitForWiFiAddress(ctx context.Context, current func() (string, error), accept func(string) bool) (string, error) {
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if address, err := current(); err == nil && accept(address) {
			return address, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-tick.C:
		}
	}
}

func (p *platform) addressAfterJoin(ctx context.Context) map[string]any {
	result := map[string]any{"connected": true, "address": "", "dhcp": "pending"}
	wait, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	current := func() (string, error) {
		status, err := networkStatus(p.wifi)
		return wifiIPv4(status.Addresses), err
	}
	previous, err := refreshDHCP(wait, p.wifi, current)
	if err != nil {
		result["dhcp"] = "unavailable"
		return result
	}
	address, err := waitForWiFiAddress(wait, current, func(address string) bool {
		if address == "" {
			previous = ""
		}
		return address != "" && address != previous
	})
	if err == nil {
		result["address"], result["dhcp"] = address, "address_available"
	}
	return result
}
