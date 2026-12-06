package main

import "testing"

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
