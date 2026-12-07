package main

import (
	"context"
	"os"
	"syscall"
	"testing"
)

func TestDHCPClientArgsMatchesOnlySelectedInterface(t *testing.T) {
	for _, test := range []struct {
		args string
		want bool
	}{
		{"/sbin/udhcpc\x00-b\x00-i\x00wlan0\x00", true},
		{"/sbin/udhcpc\x00-b\x00-i\x00eth0\x00", false},
		{"/bin/other\x00-b\x00-i\x00wlan0\x00", false},
		{"/sbin/udhcpc\x00-i\x00", false},
	} {
		if got := dhcpClientArgs([]byte(test.args), "wlan0"); got != test.want {
			t.Errorf("dhcpClientArgs(%q) = %v, want %v", test.args, got, test.want)
		}
	}
}

func TestWiFiAddressExcludesLinkLocalAndIPv6(t *testing.T) {
	addresses := []string{"fe80::1/64", "169.254.1.4/16"}
	if got := wifiIPv4(addresses); got != "" {
		t.Fatalf("unexpected usable IPv4 address %q", got)
	}
	if got := wifiIPv4(append(addresses, "192.0.2.10/24")); got != "192.0.2.10" {
		t.Fatalf("got IPv4 address %q", got)
	}
}

func TestRenewWiFiLeaseClearsOldAddressBeforeRenewing(t *testing.T) {
	const lease = "192.0.2.10"
	address := lease
	signal := func(value os.Signal) error {
		switch value {
		case syscall.SIGUSR2:
			address = ""
		case syscall.SIGUSR1:
			if address != "" {
				t.Fatal("renewed before the previous address was removed")
			}
			address = lease
		default:
			t.Fatalf("unexpected signal %v", value)
		}
		return nil
	}
	current := func() (string, error) { return address, nil }
	if err := renewWiFiLease(t.Context(), signal, current); err != nil {
		t.Fatal(err)
	}
	got, err := waitForWiFiAddress(t.Context(), current, func(address string) bool { return address != "" })
	if err != nil || got != lease {
		t.Fatalf("reissued lease = %q, %v", got, err)
	}
}

func TestRenewWiFiLeaseDoesNotRenewIfOldAddressStays(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	signal := func(value os.Signal) error {
		if value != syscall.SIGUSR2 {
			t.Fatalf("unexpected signal %v while the old address remains", value)
		}
		cancel()
		return nil
	}
	current := func() (string, error) { return "192.0.2.10", nil }
	if err := renewWiFiLease(ctx, signal, current); err != context.Canceled {
		t.Fatalf("renewWiFiLease = %v, want cancellation", err)
	}
}
