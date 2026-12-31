package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const bridgeTemplate = "[bridge]\nmoonraker_url = http://127.0.0.1:7125\nstate_directory = /new/private\n[printer]\ncamera_base_url = http://127.0.0.1:1984\nmedia_port = 17128\n[lan]\nhttp_port = 8081\ndiscovery = true\ncamera = true\n[cloud]\nregion = global\nmqtt_transport = tcp\nfile_rename = true\nfile_previews = true\ntimelapse_upload = true\ndownload_hosts = new.example.invalid\n"

func TestBridgePreferenceTransfer(t *testing.T) {
	old := "[bridge]\nmoonraker_url = http://old.invalid\nstate_directory = /old/state\n[printer]\nmac = 000000000000\n[lan]\ndiscovery=false\ncamera=false\nread_only=true\ndiscovery_only=true\nhttp_port=9999\n[cloud]\nregion=cn\nmqtt_transport=tls\nfile_rename=false\nfile_previews=false\ntimelapse_upload=false\ndownload_hosts=old.invalid\ntk_file=private.tk\n"
	want := strings.NewReplacer("discovery = true", "discovery = false", "camera = true", "camera = false",
		"[cloud]", "discovery_only = true\nread_only = true\n[cloud]", "region = global", "region = cn",
		"mqtt_transport = tcp", "mqtt_transport = tls", "file_rename = true", "file_rename = false",
		"file_previews = true", "file_previews = false", "timelapse_upload = true", "timelapse_upload = false").Replace(bridgeTemplate)
	if got := string(transferBridgePreferences([]byte(old), []byte(bridgeTemplate))); got != want {
		t.Fatalf("unexpected migration: %q", got)
	}
	for _, invalid := range []string{"", "[cloud]\nregion=unknown\nmqtt_transport=invalid\nfile_previews=0\n", "[cloud]\nregion=cn\nregion=global\n", "[cloud]\nregion=cn\n[cloud]\nregion=global\n"} {
		if got := string(transferBridgePreferences([]byte(invalid), []byte(bridgeTemplate))); got != bridgeTemplate {
			t.Fatalf("invalid or missing preference changed template: %q", got)
		}
	}
	// The incoming camera default must not conflict with an explicitly chosen discovery-only mode.
	discoveryOnly := strings.NewReplacer("camera = true", "camera = false", "[cloud]", "discovery_only = true\n[cloud]").Replace(bridgeTemplate)
	if got := string(transferBridgePreferences([]byte("[lan]\ndiscovery_only=true\n"), []byte(bridgeTemplate))); got != discoveryOnly {
		t.Fatalf("discovery only conflicts with incoming camera default: %q", got)
	}
	path := filepath.Join(t.TempDir(), "creality-bridge.cfg")
	if err := os.WriteFile(path, []byte(bridgeTemplate), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := mergeFirmwareSettings(strings.NewReader(old), &out, "creality-bridge.cfg", path); err != nil || out.String() != want {
		t.Fatalf("full firmware merge mismatch: %v %q", err, out.String())
	}
}

func TestBridgeScopedUpgradePreservesRegionAndModes(t *testing.T) {
	f := newVersionFixture(t)
	const path = "k2-unlocked-services/creality-bridge.cfg"
	for dir, root := range map[string]*os.Root{"creality-bridge": f.defaults, "k2-unlocked-services": f.target} {
		if err := root.MkdirAll(dir, 0770); err != nil {
			t.Fatal(err)
		}
	}
	const src = "creality-bridge/creality-bridge.cfg"
	entries := []setting{{Source: src, Target: path}}
	writeConfig(t, f.defaults, src, bridgeTemplate)
	if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "creality-bridge", entries, true); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.target, path, strings.Replace(bridgeTemplate, "region = global", "region = cn", 1))
	updated := strings.Replace(bridgeTemplate, "new.example.invalid", "newer.example.invalid", 1)
	writeConfig(t, f.defaults, src, updated)
	if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "creality-bridge", entries, true); err != nil {
		t.Fatal(err)
	}
	expectConfig(t, f.target, path, strings.Replace(updated, "region = global", "region = cn", 1))
}
