package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScopedSettingsRestoreAndUpdateOnlyChangedDefaults(t *testing.T) {
	f := newVersionFixture(t)
	for _, root := range []*os.Root{f.defaults, f.target} {
		for _, dir := range []string{"klipper", "moonraker"} {
			if err := root.MkdirAll(dir, 0770); err != nil {
				t.Fatal(err)
			}
		}
	}
	entries := []setting{
		{Source: "klipper/{model}.cfg", Target: "printer.cfg"},
		{Source: "klipper/cartographer-{model}.cfg", Target: "cartographer.cfg"},
		{Source: "klipper/cartographer-macros.cfg", Target: "cartographer-macros.cfg"},
		{Source: "klipper/printer-overrides.cfg", Target: "printer-overrides.cfg"},
	}
	for filename, data := range map[string]string{
		"klipper/K2Plus.cfg": "plus", "klipper/K2Pro.cfg": "pro",
		"klipper/cartographer-K2Plus.cfg": "plus probe", "klipper/cartographer-K2Pro.cfg": "pro probe",
		"klipper/cartographer-macros.cfg": "macro v1", "klipper/printer-overrides.cfg": "",
		"moonraker/moonraker.conf": "moonraker default",
	} {
		writeConfig(t, f.defaults, filename, data)
	}
	writeConfig(t, f.target, "moonraker.conf", "user moonraker")
	apply := func() {
		t.Helper()
		if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "printer", entries, true); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	expectConfig(t, f.target, "printer.cfg", "plus")
	expectConfig(t, f.target, "cartographer.cfg", "plus probe")
	expectConfig(t, f.target, "cartographer-macros.cfg", "macro v1")
	writeConfig(t, f.target, "printer.cfg", "user printer")
	if err := f.target.MkdirAll("creality-bridge", 0770); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.target, "creality-bridge/creality-bridge.json", "private registration")
	writeConfig(t, f.target, "printer-overrides.cfg", "[box]\ncut_pos_x: -7.25\n")
	writeConfig(t, f.target, "cartographer.cfg", "user coil offsets and serial")
	writeConfig(t, f.defaults, "klipper/cartographer-macros.cfg", "macro v2")
	writeConfig(t, f.defaults, "klipper/cartographer-K2Plus.cfg", "new plus probe")
	writeConfig(t, f.defaults, "klipper/printer-overrides.cfg", "# new template\n# [box]\n# cut_pos_x: -6.0\n")
	apply()
	expectConfig(t, f.target, "printer.cfg", "user printer")
	expectConfig(t, f.target, "cartographer-macros.cfg", "macro v2")
	expectConfig(t, f.target, "printer-overrides.cfg", "# new template\n[box]\ncut_pos_x: -7.25\n")
	expectConfig(t, f.target, "cartographer.cfg", "user coil offsets and serial")
	expectConfig(t, f.target, "moonraker.conf", "user moonraker")
	backupEntries, err := fs.ReadDir(f.backups.FS(), ".")
	if err != nil || len(backupEntries) != 1 {
		t.Fatalf("expected one backup before changed defaults, got %v (%v)", backupEntries, err)
	}
	if !strings.HasPrefix(backupEntries[0].Name(), "k2-unlocked-before-update-printer-") {
		t.Fatalf("backup was not scoped to printer settings: %s", backupEntries[0].Name())
	}
	archive := readArchive(t, filepath.Join(f.backups.Name(), backupEntries[0].Name()))
	if _, included := archive["config/creality-bridge/creality-bridge.json"]; included {
		t.Fatal("printer backup included Bridge registration")
	}
	if err := f.target.Remove("cartographer.cfg"); err != nil {
		t.Fatal(err)
	}
	apply()
	expectConfig(t, f.target, "cartographer.cfg", "new plus probe")
}

func TestReadScopeStateMigratesLegacyDigestKeys(t *testing.T) {
	state, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	for _, test := range []struct{ name, old, target string }{
		{"printer.json", "klipper/printer.cfg", "printer.cfg"},
		{"moonraker.json", "moonraker/moonraker.conf", "moonraker.conf"},
		{"creality-bridge.json", "creality-bridge/creality-bridge.json", "k2-unlocked-services/creality-bridge.json"},
	} {
		oldDigest := settingsDigest([]byte("original default"))
		encoded, err := json.Marshal(map[string]string{test.old: oldDigest})
		if err != nil {
			t.Fatal(err)
		}
		writeConfig(t, state, test.name, string(encoded))
		result, err := readScopeState(state, test.name)
		if err != nil || result[test.target] != oldDigest || len(result) != 1 {
			t.Fatalf("%s migrated state = %v, %v", test.name, result, err)
		}
		persisted, err := state.ReadFile(test.name)
		if err != nil || !strings.Contains(string(persisted), test.target) || strings.Contains(string(persisted), test.old) {
			t.Fatalf("%s persisted state = %q, %v", test.name, persisted, err)
		}
	}
}

func TestServiceScopeBacksUpOnlyItsLiveSetting(t *testing.T) {
	f := newVersionFixture(t)
	for _, root := range []*os.Root{f.defaults, f.target} {
		if err := root.MkdirAll("k2-unlocked-services", 0770); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.defaults.MkdirAll("camera", 0770); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.defaults, "camera/K2Plus.cfg", "default v2")
	writeConfig(t, f.target, "k2-unlocked-services/camera.cfg", "local camera")
	writeConfig(t, f.target, "k2-unlocked-services/creality-bridge.json", "private bridge")
	previous, err := json.Marshal(map[string]string{"k2-unlocked-services/camera.cfg": settingsDigest([]byte("default v1"))})
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.state, "camera.json", string(previous))
	entries := []setting{{Source: "camera/K2Plus.cfg", Target: "k2-unlocked-services/camera.cfg"}}
	if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "camera", entries, true); err != nil {
		t.Fatal(err)
	}
	expectConfig(t, f.target, "k2-unlocked-services/camera.cfg", "default v2")
	entriesOnDisk, err := fs.ReadDir(f.backups.FS(), ".")
	if err != nil || len(entriesOnDisk) != 1 {
		t.Fatalf("expected one camera backup: %v, %v", entriesOnDisk, err)
	}
	archive := readArchive(t, filepath.Join(f.backups.Name(), entriesOnDisk[0].Name()))
	if string(archive["config/k2-unlocked-services/camera.cfg"]) != "local camera" {
		t.Fatalf("camera backup missing live setting: %v", archive)
	}
	if _, ok := archive["config/k2-unlocked-services/creality-bridge.json"]; ok {
		t.Fatal("camera backup included Bridge setting")
	}
}

func TestScopedUpdateRollsBackEarlierChangesWhenLaterFileFails(t *testing.T) {
	f := newVersionFixture(t)
	old := "[box]\n\n" + savedCalibration
	writeConfig(t, f.target, "printer.cfg", old)
	writeConfig(t, f.defaults, "K2Plus.cfg", newPrinterDefaults)
	plan, err := planSettings(f.defaults, f.target, "K2Plus", versionEntries)
	if err != nil {
		t.Fatal(err)
	}
	changes, next, err := changesForScope(f.target, plan, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a concurrent edit to the second file after the complete plan was prepared.
	writeConfig(t, f.target, "common.cfg", "concurrent user edit")
	if err := applyScope(f.target, f.state, "printer.json", changes, next); err == nil {
		t.Fatal("expected second file installation to fail")
	}
	expectConfig(t, f.target, "printer.cfg", old)
	expectConfig(t, f.target, "common.cfg", "concurrent user edit")
	if _, err := f.state.Stat("printer.json"); !os.IsNotExist(err) {
		t.Fatalf("failed update recorded new state: %v", err)
	}
}

func TestScopedManifestCannotAddressOtherApplications(t *testing.T) {
	f := newVersionFixture(t)
	if err := f.defaults.Mkdir("manifests", 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal([]setting{{Source: "camera/K2Plus.cfg", Target: "moonraker.conf"}})
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.defaults, "manifests/camera.json", string(data))
	if _, err := loadScopes(f.defaults, "camera"); err == nil || !strings.Contains(err.Error(), "outside camera scope") {
		t.Fatalf("expected scoped mapping rejection, got %v", err)
	}
}

func TestScopedMoonrakerUpgradeDoesNotReplacePrinterAndBootPreservesExisting(t *testing.T) {
	f := newVersionFixture(t)
	for _, root := range []*os.Root{f.defaults, f.target} {
		if err := root.MkdirAll("moonraker", 0770); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(t, f.target, "printer.cfg", "printer calibration")
	writeConfig(t, f.target, "moonraker.conf", "local configuration")
	writeConfig(t, f.defaults, "moonraker/moonraker.conf", "default v1")
	entries := []setting{{Source: "moonraker/moonraker.conf", Target: "moonraker.conf"}}
	apply := func(explicit bool) {
		t.Helper()
		if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Pro", "moonraker", entries, explicit); err != nil {
			t.Fatal(err)
		}
	}
	apply(false)
	expectConfig(t, f.target, "moonraker.conf", "local configuration")
	apply(true)
	expectConfig(t, f.target, "moonraker.conf", "local configuration")
	writeConfig(t, f.defaults, "moonraker/moonraker.conf", "default v2")
	apply(true)
	expectConfig(t, f.target, "moonraker.conf", "default v2")
	expectConfig(t, f.target, "printer.cfg", "printer calibration")
}

func TestMixedManifestsKeepLegacyVersionedPrinterUpdates(t *testing.T) {
	f := newVersionFixture(t)
	if err := f.target.MkdirAll("moonraker", 0770); err != nil {
		t.Fatal(err)
	}
	moonraker := setting{Source: "moonraker.conf", Target: "moonraker.conf"}
	legacy := append(append([]setting{}, versionEntries...), moonraker)
	entries := remainingLegacy(legacy, map[string][]setting{"moonraker": {moonraker}})
	if len(entries) != len(versionEntries) {
		t.Fatalf("expected only legacy printer mappings: %+v", entries)
	}
	writeConfig(t, f.target, moonraker.Target, "scoped local configuration")
	if err := updateVersion(f.defaults, f.target, f.storage, f.state, "K2Plus", entries, "1.0.0", time.Now()); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.defaults, "K2Plus.cfg", "new printer default")
	if err := updateVersion(f.defaults, f.target, f.storage, f.state, "K2Plus", entries, "1.0.1", time.Now()); err != nil {
		t.Fatal(err)
	}
	expectConfig(t, f.target, "printer.cfg", "new printer default")
	expectConfig(t, f.target, moonraker.Target, "scoped local configuration")
	expectConfig(t, f.state, versionFile, "1.0.1\n")
}

func TestBridgeCFGUpgradeKeepsRegistrationKeyOutOfBackup(t *testing.T) {
	f := newVersionFixture(t)
	const dir = "k2-unlocked-services/"
	const cfg = dir + "creality-bridge.cfg"
	const key = dir + "RespberryKey.tk"
	const legacy = dir + "creality-bridge.json"
	if !targetInScope("creality-bridge", cfg) || !targetInScope("creality-bridge", legacy) || targetInScope("creality-bridge", key) {
		t.Fatal("unexpected bridge scope")
	}
	if err := f.target.MkdirAll("k2-unlocked-services", 0770); err != nil {
		t.Fatal(err)
	}
	if err := f.defaults.MkdirAll("creality-bridge", 0770); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.target, key, "synthetic key")
	writeConfig(t, f.target, legacy, "old settings")
	writeConfig(t, f.defaults, "creality-bridge/creality-bridge.cfg", "new settings")
	entries := []setting{{Source: "creality-bridge/creality-bridge.cfg", Target: cfg}}
	if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "creality-bridge", entries, true); err != nil {
		t.Fatal(err)
	}
	expectConfig(t, f.target, cfg, "new settings")
	expectConfig(t, f.target, legacy, "old settings")
	expectConfig(t, f.target, key, "synthetic key")
	if err := backupPrinterConfigs(f.target, f.backups, "previous", time.Now()); err != nil {
		t.Fatal(err)
	}
	files, err := fs.ReadDir(f.backups.FS(), ".")
	if err != nil || len(files) != 1 {
		t.Fatalf("backups: %v, %v", files, err)
	}
	archive := readArchive(t, filepath.Join(f.backups.Name(), files[0].Name()))
	if _, ok := archive["config/"+key]; ok || string(archive["config/"+cfg]) != "new settings" {
		t.Fatal("expected CFG only, without the TK file")
	}
}

func TestTimelapseSeedAndUpgrade(t *testing.T) {
	f := newVersionFixture(t)
	const src = "timelapse/timelapse.cfg"
	const dst = "k2-unlocked-services/timelapse.cfg"
	for dir, root := range map[string]*os.Root{"timelapse": f.defaults, "manifests": f.defaults, "k2-unlocked-services": f.target} {
		if err := root.MkdirAll(dir, 0770); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(t, f.defaults, "manifests/timelapse.json", `[{"source":"timelapse/timelapse.cfg","target":"k2-unlocked-services/timelapse.cfg"}]`)
	scopes, err := loadScopes(f.defaults, "timelapse")
	if err != nil {
		t.Fatal(err)
	}
	apply := func(content string) {
		writeConfig(t, f.defaults, src, content)
		if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "timelapse", scopes["timelapse"], true); err != nil {
			t.Fatal(err)
		}
	}
	apply("original")
	expectConfig(t, f.target, dst, "original")
	writeConfig(t, f.target, dst, "edited")
	apply("new")
	expectConfig(t, f.target, dst, "edited")
}

func TestPrintWatchThresholdUpgrade(t *testing.T) {
	const target = "k2-unlocked-services/print-watch.cfg"
	const source = "print-watch/print-watch.cfg"
	const defaults = "[print_watch]\nthreshold=0.75\nfailed_print_threshold=0.67\nfailed_print_enabled=false\n"
	const live = "[print_watch]\nthreshold=0.78\nenabled=true\nfailed_print_enabled=true\nno_extrusion_enabled=true\n"
	for _, test := range []struct {
		name, old, want string
		tracked         bool
	}{
		{"fresh", "", defaults, false},
		{"legacy", live + "failed_print_threshold=0.75\n", live + "failed_print_threshold=0.67\n", false},
		{"upgrade", live + "failed_print_threshold=0.75\n", live + "failed_print_threshold=0.67\n", true},
		{"override", live + "failed_print_threshold=0.84\n", live + "failed_print_threshold=0.84\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newVersionFixture(t)
			if err := f.target.MkdirAll("k2-unlocked-services", 0770); err != nil {
				t.Fatal(err)
			}
			if err := f.defaults.MkdirAll("print-watch", 0770); err != nil {
				t.Fatal(err)
			}
			writeConfig(t, f.defaults, source, defaults)
			if test.old != "" {
				writeConfig(t, f.target, target, test.old)
			}
			if test.tracked {
				previous, _ := json.Marshal(map[string]string{target: settingsDigest([]byte(strings.Replace(defaults, "0.67", "0.75", 1)))})
				writeConfig(t, f.state, "print-watch.json", string(previous))
			}
			for _, explicit := range []bool{test.tracked, true} {
				if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "print-watch", []setting{{Source: source, Target: target}}, explicit); err != nil {
					t.Fatal(err)
				}
				expectConfig(t, f.target, target, test.want)
			}
		})
	}
}
