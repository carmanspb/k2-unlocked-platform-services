package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirstBootWiFiProfileHasNoSavedNetworks(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	profile, err := runtimeWiFiProfile(root, "US", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"ctrl_interface=/run/wpa_supplicant\n", "update_config=1\n", "country=US\n"} {
		if !strings.Contains(string(profile), setting) {
			t.Errorf("expected %q in first-boot profile", setting)
		}
	}
	if strings.Contains(string(profile), "network=") {
		t.Fatal("first boot must not select a network")
	}
}

func TestWiFiProfileReusesSavedSettings(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, savedWiFiProfile)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const saved = "country=US\nnetwork={\n    ssid=\"fixture\"\n}\n"
	if err := os.WriteFile(path, []byte(saved), 0600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	profile, err := runtimeWiFiProfile(root, "US", false)
	if os.Geteuid() != 0 {
		if err == nil {
			t.Fatal("saved profile must be root-owned")
		}
		return
	}
	if err != nil || string(profile) != saved {
		t.Fatalf("saved profile not reused: %q, %v", profile, err)
	}
}
