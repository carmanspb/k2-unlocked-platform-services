package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func profileRoot(t *testing.T) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestNetworkPreparationPreservesLiveWiFiOnFailure(t *testing.T) {
	src, dst := profileRoot(t), profileRoot(t)
	base := []byte("auto lo\niface lo inet loopback\nauto eth0\niface eth0 inet dhcp\n")
	live := append(append([]byte{}, base...), []byte(wifiInterfaces)...)
	if err := src.WriteFile("interfaces", base, 0644); err != nil {
		t.Fatal(err)
	}
	if err := dst.WriteFile("interfaces", live, 0644); err != nil {
		t.Fatal(err)
	}
	if err := dst.WriteFile("wpa_supplicant.conf", []byte("synthetic prior profile"), 0600); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("radio readback failed")
	err := prepareNetworkProfile(src, dst, dst.Name(), false, func(staged *os.Root) error {
		if err := staged.WriteFile("interfaces", []byte("partial profile"), 0644); err != nil {
			return err
		}
		if err := staged.WriteFile("wpa_supplicant.conf", []byte("partial credentials"), 0600); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("failure lost: %v", err)
	}
	got, _ := dst.ReadFile("interfaces")
	profile, _ := dst.ReadFile("wpa_supplicant.conf")
	if string(got) != string(live) || string(profile) != "synthetic prior profile" {
		t.Fatal("live profile changed after preparation failed")
	}
	leftovers, _ := filepath.Glob(filepath.Join(dst.Name(), "network-profile-*"))
	if len(leftovers) != 0 {
		t.Fatal("private staging directory leaked")
	}
}

func TestFirstBootPreparationFailureKeepsWiredFallback(t *testing.T) {
	src, dst := profileRoot(t), profileRoot(t)
	const base = "auto eth0\niface eth0 inet dhcp\n"
	if err := src.WriteFile("interfaces", []byte(base), 0644); err != nil {
		t.Fatal(err)
	}
	err := prepareNetworkProfile(src, dst, dst.Name(), false, func(staged *os.Root) error {
		if err := staged.WriteFile("interfaces", []byte("partial profile"), 0644); err != nil {
			return err
		}
		return errors.New("radio unavailable")
	})
	got, readErr := dst.ReadFile("interfaces")
	if err != nil || readErr != nil || string(got) != base {
		t.Fatalf("initial wired fallback failed: %q, %v, %v", got, err, readErr)
	}
}

func TestRepeatedNetworkPreparationPublishesCompleteProfiles(t *testing.T) {
	src, dst := profileRoot(t), profileRoot(t)
	const base = "auto eth0\niface eth0 inet dhcp\n"
	if err := src.WriteFile("interfaces", []byte(base), 0644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := prepareNetworkProfile(src, dst, dst.Name(), false, func(staged *os.Root) error {
			if err := staged.WriteFile("wpa_supplicant.conf", []byte("synthetic configured profile"), 0600); err != nil {
				return err
			}
			return staged.WriteFile("interfaces", []byte(base+wifiInterfaces), 0644)
		})
		if err != nil {
			t.Fatal(err)
		}
		got, _ := dst.ReadFile("interfaces")
		if string(got) != base+wifiInterfaces {
			t.Fatal("Wi-Fi interface missing or duplicated")
		}
		info, _ := dst.Stat("wpa_supplicant.conf")
		if info.Mode().Perm() != 0600 {
			t.Fatal("Wi-Fi credentials are not private")
		}
	}
}

func TestEthernetOnlyProfileDoesNotNeedRadio(t *testing.T) {
	src, dst := profileRoot(t), profileRoot(t)
	const base = "auto eth0\niface eth0 inet dhcp\n"
	if err := src.WriteFile("interfaces", []byte(base), 0644); err != nil {
		t.Fatal(err)
	}
	if err := prepareConfiguredProfile(nil, dst, src.Name(), dst.Name(), false, false); err != nil {
		t.Fatal(err)
	}
	got, _ := dst.ReadFile("interfaces")
	if string(got) != base {
		t.Fatal("Ethernet-only profile changed")
	}
}
