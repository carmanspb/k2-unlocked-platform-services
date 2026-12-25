package main

import (
	"strings"
	"testing"
	"time"
)

const overrideTemplate = `# Enable only the hardware installed on this printer.
# [include dxc2.cfg]
# [include micro-swiss-flowtech.cfg]
# The settings service installs the matching model profile as cartographer.cfg.
# [include cartographer.cfg]

# To disable the default side-panel reader on a K2 Plus or K2 Pro:
# [external_rfid_reader]
# enabled: False

# Add machine-specific settings below. Klipper saves calibration in printer.cfg.
`

func updateOverrides(t *testing.T, f versionFixture, scoped bool, version string) {
	t.Helper()
	entries := append(append([]setting{}, versionEntries...), setting{Source: "overrides.cfg", Target: "printer-overrides.cfg"})
	var err error
	if scoped {
		err = updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "printer", entries, true)
	} else {
		err = updateVersion(f.defaults, f.target, f.storage, f.state, "K2Plus", entries, version, time.Now())
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestPrinterOverridesUpdateRetainsEnabledEntriesAndLocalValues(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		t.Run(map[bool]string{false: "versioned", true: "scoped"}[scoped], func(t *testing.T) {
			f := newVersionFixture(t)
			writeConfig(t, f.defaults, "overrides.cfg", overrideTemplate)
			updateOverrides(t, f, scoped, "1.0.0")
			expectConfig(t, f.target, "printer-overrides.cfg", overrideTemplate)
			old := "# previous template\n[include cartographer.cfg]\n# [include dxc2.cfg]\n[external_rfid_reader]\nenabled: False\n[box]\ncut_pos_y: 201.5\n[include custom-hardware.cfg]\n"
			writeConfig(t, f.target, "printer-overrides.cfg", old)
			newTemplate := "# Updated hardware choices\n" + strings.ReplaceAll(overrideTemplate, "# enabled: False", "# enabled: True\n# debounce: 0.5") + "# [include future-hardware.cfg]\n"
			writeConfig(t, f.defaults, "overrides.cfg", newTemplate)
			updateOverrides(t, f, scoped, "1.1.0")
			want := strings.ReplaceAll(newTemplate, "# [include cartographer.cfg]", "[include cartographer.cfg]")
			want = strings.ReplaceAll(want, "# [external_rfid_reader]\n# enabled: True", "[external_rfid_reader]\nenabled: False")
			want += "\n[box]\ncut_pos_y: 201.5\n\n[include custom-hardware.cfg]\n"
			expectConfig(t, f.target, "printer-overrides.cfg", want)
			archives := f.archives(t)
			if len(archives) != 1 || readArchive(t, archives[0])["config/printer-overrides.cfg"] != old {
				t.Fatal("override backup must contain the original live file")
			}
			updateOverrides(t, f, scoped, "1.1.0")
			expectConfig(t, f.target, "printer-overrides.cfg", want)
			if len(f.archives(t)) != 1 {
				t.Fatal("unchanged override defaults caused another replacement")
			}
			writeConfig(t, f.defaults, "overrides.cfg", newTemplate+"# next template revision\n")
			updateOverrides(t, f, scoped, "1.2.0")
			want = strings.Replace(want, "\n[box]", "# next template revision\n\n[box]", 1)
			expectConfig(t, f.target, "printer-overrides.cfg", want)
		})
	}
}

func TestUnrecordedOverridesUpdateRetainsEnabledIncludes(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer-overrides.cfg", "[include dxc2.cfg]\n")
	writeConfig(t, f.defaults, "overrides.cfg", overrideTemplate)
	updateOverrides(t, f, true, "1.0.0")
	expectConfig(t, f.target, "printer-overrides.cfg", strings.Replace(overrideTemplate, "# [include dxc2.cfg]", "[include dxc2.cfg]", 1))
}

func TestOverridesUpdateRetainsMultilineLocalSettings(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer-overrides.cfg", "[gcode_macro CUSTOM]\ngcode:\n    M118 custom message\n    G4 P500\n")
	writeConfig(t, f.defaults, "overrides.cfg", "# New template\n# [gcode_macro CUSTOM]\n# gcode:\n#     M118 default message\n#     G4 P100\n# description: optional description\n")
	updateOverrides(t, f, true, "1.0.0")
	expectConfig(t, f.target, "printer-overrides.cfg", "# New template\n[gcode_macro CUSTOM]\ngcode:\n    M118 custom message\n    G4 P500\n# description: optional description\n")
}

func TestOverridesUpdateAppendsLocalFieldsMissingFromTemplate(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer-overrides.cfg", "[external_rfid_reader]\nenabled: False\ncustom_option: 3\n")
	writeConfig(t, f.defaults, "overrides.cfg", "# Current template\n# [external_rfid_reader]\n# enabled: True\n")
	updateOverrides(t, f, true, "1.0.0")
	expectConfig(t, f.target, "printer-overrides.cfg", "# Current template\n[external_rfid_reader]\nenabled: False\ncustom_option: 3\n")
}

func TestInvalidOverridesStopBeforeAnyReplacement(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		f := newVersionFixture(t)
		writeConfig(t, f.defaults, "overrides.cfg", overrideTemplate)
		updateOverrides(t, f, scoped, "1.0.0")
		old := "enabled: False\n"
		writeConfig(t, f.target, "printer-overrides.cfg", old)
		writeConfig(t, f.defaults, "K2Plus.cfg", "new printer defaults")
		writeConfig(t, f.defaults, "overrides.cfg", "# New choices\n"+overrideTemplate)
		entries := append(append([]setting{}, versionEntries...), setting{Source: "overrides.cfg", Target: "printer-overrides.cfg"})
		var err error
		if scoped {
			err = updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "printer", entries, true)
		} else {
			err = updateVersion(f.defaults, f.target, f.storage, f.state, "K2Plus", entries, "1.1.0", time.Now())
		}
		if err == nil || !strings.Contains(err.Error(), "printer-overrides.cfg") {
			t.Fatalf("expected overrides preflight failure, got %v", err)
		}
		expectConfig(t, f.target, "printer.cfg", "plus")
		expectConfig(t, f.target, "printer-overrides.cfg", old)
		if len(f.archives(t)) != 0 {
			t.Fatal("invalid overrides should stop before backup and replacement")
		}
	}
}

func TestOverridesUpdateRetainsIndentedAndRepeatedSettings(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.target, "printer-overrides.cfg", "[external_rfid_reader]\n enabled: True\n[external_rfid_reader]\n enabled: False\n")
	writeConfig(t, f.defaults, "overrides.cfg", "# Current choices\n# [external_rfid_reader]\n# enabled: True\n")
	updateOverrides(t, f, true, "1.0.0")
	expectConfig(t, f.target, "printer-overrides.cfg", "# Current choices\n[external_rfid_reader]\n enabled: False\n")
}

func TestPrinterAndOverridesRollbackRetainsBothLiveFiles(t *testing.T) {
	f := newVersionFixture(t)
	printer := "[box]\n\n" + savedCalibration
	overrides := "[include cartographer.cfg]\n"
	writeConfig(t, f.target, "printer.cfg", printer)
	writeConfig(t, f.target, "printer-overrides.cfg", overrides)
	writeConfig(t, f.defaults, "K2Plus.cfg", newPrinterDefaults)
	writeConfig(t, f.defaults, "overrides.cfg", overrideTemplate)
	entries := []setting{versionEntries[0], {Source: "overrides.cfg", Target: "printer-overrides.cfg"}, versionEntries[1]}
	plan, err := planSettings(f.defaults, f.target, "K2Plus", entries)
	if err != nil {
		t.Fatal(err)
	}
	changes, next, err := changesForScope(f.target, plan, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, f.target, "common.cfg", "concurrent user edit")
	if err := applyScope(f.target, f.state, "printer.json", changes, next); err == nil {
		t.Fatal("expected concurrent edit to stop the update")
	}
	expectConfig(t, f.target, "printer.cfg", printer)
	expectConfig(t, f.target, "printer-overrides.cfg", overrides)
	expectConfig(t, f.target, "common.cfg", "concurrent user edit")
}

func TestOverridesKeepIncludePrecedence(t *testing.T) {
	for _, live := range []string{
		"[extruder]\nrotation_distance: 40\n[include micro-swiss-flowtech.cfg]\n",
		"[extruder]\nrotation_distance: 40\n[include micro-swiss-flowtech.cfg]\n[extruder]\ngear_ratio: 3:1\n",
		"[include cartographer.cfg]\n[include dxc2.cfg]\n",
	} {
		got, err := preserveOverrides([]byte(live), []byte(overrideTemplate))
		if err != nil || string(got) != live {
			t.Fatalf("changed include precedence: %q %v", got, err)
		}
	}
}
