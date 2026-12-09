package main

import (
	"encoding/json"
	"io/fs"
	"os"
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
		{Source: "klipper/{model}.cfg", Target: "klipper/printer.cfg"},
		{Source: "klipper/cartographer-{model}.cfg", Target: "klipper/cartographer.cfg"},
		{Source: "klipper/cartographer-macros.cfg", Target: "klipper/cartographer-macros.cfg"},
		{Source: "klipper/printer-overrides.cfg", Target: "klipper/printer-overrides.cfg"},
	}
	for filename, data := range map[string]string{
		"klipper/K2Plus.cfg": "plus", "klipper/K2Pro.cfg": "pro",
		"klipper/cartographer-K2Plus.cfg": "plus probe", "klipper/cartographer-K2Pro.cfg": "pro probe",
		"klipper/cartographer-macros.cfg": "macro v1", "klipper/printer-overrides.cfg": "",
		"moonraker/moonraker.conf": "moonraker default",
	} {
		writeConfig(t, f.defaults, filename, data)
	}
	writeConfig(t, f.target, "moonraker/moonraker.conf", "user moonraker")
	apply := func() {
		t.Helper()
		if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "printer", entries, true); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	expectConfig(t, f.target, "klipper/printer.cfg", "plus")
	expectConfig(t, f.target, "klipper/cartographer.cfg", "plus probe")
	expectConfig(t, f.target, "klipper/cartographer-macros.cfg", "macro v1")
	writeConfig(t, f.target, "klipper/printer.cfg", "user printer")
	writeConfig(t, f.target, "klipper/printer-overrides.cfg", "printer calibration")
	writeConfig(t, f.target, "klipper/cartographer.cfg", "user coil offsets and serial")
	writeConfig(t, f.defaults, "klipper/cartographer-macros.cfg", "macro v2")
	writeConfig(t, f.defaults, "klipper/cartographer-K2Plus.cfg", "new plus probe")
	writeConfig(t, f.defaults, "klipper/printer-overrides.cfg", "new template")
	apply()
	expectConfig(t, f.target, "klipper/printer.cfg", "user printer")
	expectConfig(t, f.target, "klipper/cartographer-macros.cfg", "macro v2")
	expectConfig(t, f.target, "klipper/printer-overrides.cfg", "printer calibration")
	expectConfig(t, f.target, "klipper/cartographer.cfg", "user coil offsets and serial")
	expectConfig(t, f.target, "moonraker/moonraker.conf", "user moonraker")
	backupEntries, err := fs.ReadDir(f.backups.FS(), ".")
	if err != nil || len(backupEntries) != 1 {
		t.Fatalf("expected one backup before changed defaults, got %v (%v)", backupEntries, err)
	}
	if !strings.Contains(backupEntries[0].Name(), "config-vprinter-") {
		t.Fatalf("backup was not scoped to printer settings: %s", backupEntries[0].Name())
	}
	if err := f.target.Remove("klipper/cartographer.cfg"); err != nil {
		t.Fatal(err)
	}
	apply()
	expectConfig(t, f.target, "klipper/cartographer.cfg", "new plus probe")
}

func TestScopedUpdateRollsBackEarlierChangesWhenLaterFileFails(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "klipper/printer.cfg", "old")
	plan, err := planSettings(f.defaults, f.target, "K2Plus", versionEntries)
	if err != nil {
		t.Fatal(err)
	}
	changes, next, err := changesForScope(f.target, plan, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a concurrent edit to the second file after the complete plan was prepared.
	writeConfig(t, f.target, "klipper/common.cfg", "concurrent user edit")
	if err := applyScope(f.target, f.state, "printer.json", changes, next); err == nil {
		t.Fatal("expected second file installation to fail")
	}
	expectConfig(t, f.target, "klipper/printer.cfg", "old")
	expectConfig(t, f.target, "klipper/common.cfg", "concurrent user edit")
	if _, err := f.state.Stat("printer.json"); !os.IsNotExist(err) {
		t.Fatalf("failed update recorded new state: %v", err)
	}
}

func TestScopedManifestCannotAddressOtherApplications(t *testing.T) {
	f := newVersionFixture(t)
	if err := f.defaults.Mkdir("manifests", 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal([]setting{{Source: "camera/camera.json", Target: "moonraker/moonraker.conf"}})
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
	writeConfig(t, f.target, "klipper/printer.cfg", "printer calibration")
	writeConfig(t, f.target, "moonraker/moonraker.conf", "local configuration")
	writeConfig(t, f.defaults, "moonraker/moonraker.conf", "default v1")
	entries := []setting{{Source: "moonraker/moonraker.conf", Target: "moonraker/moonraker.conf"}}
	apply := func(explicit bool) {
		t.Helper()
		if err := updateScope(f.defaults, f.target, f.storage, f.state, "K2Pro", "moonraker", entries, explicit); err != nil {
			t.Fatal(err)
		}
	}
	apply(false)
	expectConfig(t, f.target, "moonraker/moonraker.conf", "local configuration")
	apply(true)
	expectConfig(t, f.target, "moonraker/moonraker.conf", "local configuration")
	writeConfig(t, f.defaults, "moonraker/moonraker.conf", "default v2")
	apply(true)
	expectConfig(t, f.target, "moonraker/moonraker.conf", "default v2")
	expectConfig(t, f.target, "klipper/printer.cfg", "printer calibration")
}

func TestMixedManifestsKeepLegacyVersionedPrinterUpdates(t *testing.T) {
	f := newVersionFixture(t)
	if err := f.target.MkdirAll("moonraker", 0770); err != nil {
		t.Fatal(err)
	}
	moonraker := setting{Source: "moonraker.conf", Target: "moonraker/moonraker.conf"}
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
	expectConfig(t, f.target, "klipper/printer.cfg", "new printer default")
	expectConfig(t, f.target, moonraker.Target, "scoped local configuration")
	expectConfig(t, f.state, versionFile, "1.0.1\n")
}
