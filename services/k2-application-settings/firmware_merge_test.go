package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirmwareSettingsCLI(t *testing.T) {
	// Exercise the production flag dispatch in a subprocess so stdin/stdout,
	// exit status and normal device-free operation are covered together.
	if os.Getenv("K2_TEST_FIRMWARE_SETTINGS_CLI") == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
				break
			}
		}
		flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
		if err := run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	dir := t.TempDir()
	printer := filepath.Join(dir, "printer.cfg")
	overrides := filepath.Join(dir, "printer-overrides.cfg")
	cartographer := filepath.Join(dir, "cartographer.cfg")
	printWatch := filepath.Join(dir, "print-watch.cfg")
	printWatchDefaults := "[print_watch]\nenabled=true\nfailed_print_enabled=false\nno_extrusion_enabled=false\nthreshold=0.75\nfailed_print_threshold_capture_dir=/new/failed\nbed_debris_alert_capture_dir=/new/debris\n"
	for path, template := range map[string]string{
		printer: newPrinterDefaults, overrides: overrideTemplate, cartographer: cartographerDefaults, printWatch: printWatchDefaults,
	} {
		if err := os.WriteFile(path, []byte(template), 0600); err != nil {
			t.Fatal(err)
		}
	}
	managed := func(name, path string) []string {
		return []string{"-merge-settings", name, "-merge-template", path}
	}
	oldOverrides := "[include dxc2.cfg]\n[include micro-swiss-flowtech.cfg]\n[include cartographer.cfg]\n[external_rfid_reader]\nenabled: True\n[include custom.cfg]\n[box]\ncut_pos_x: 100\n"
	wantOverrides := strings.NewReplacer("# [include dxc2.cfg]", "[include dxc2.cfg]", "# [include micro-swiss-flowtech.cfg]", "[include micro-swiss-flowtech.cfg]", "# [include cartographer.cfg]", "[include cartographer.cfg]", "# [external_rfid_reader]\n# enabled: False", "[external_rfid_reader]\nenabled: True").Replace(overrideTemplate)
	oldCartographer := strings.NewReplacer("x_offset: 0.00", "x_offset: 1.25", "y_offset: -21.00", "y_offset: -19.5", "mesh_min: 15, 29", "mesh_min: 20, 35", "mesh_max: 335, 334", "mesh_max: 330, 331", "serial: /dev/k2-cartographer", "serial: /dev/custom", "horizontal_move_z: 5", "horizontal_move_z: 10").Replace(cartographerDefaults)
	wantCartographer := strings.NewReplacer("x_offset: 0.00", "x_offset: 1.25", "y_offset: -21.00", "y_offset: -19.5", "mesh_min: 15, 29", "mesh_min: 20, 35", "mesh_max: 335, 334", "mesh_max: 330, 331").Replace(cartographerDefaults)
	oldPrinter := "[box]\ncut_pos_y: 100\n\n" + savedCalibration
	wantPrinter := calibratedPrinterDefaults + "\n" + savedCalibration
	for _, tt := range []struct {
		label, input, want string
		args               []string
		invalid            bool
	}{
		{"legacy", oldPrinter, wantPrinter, []string{"-merge-printer", printer}, false},
		{"printer", oldPrinter, wantPrinter, managed("printer.cfg", printer), false},
		{"hardware", oldOverrides, wantOverrides, managed("printer-overrides.cfg", overrides), false},
		{"geometry", oldCartographer, wantCartographer, managed("cartographer.cfg", cartographer), false},
		{"print watch", "[print_watch]\nenabled=false\nfailed_print_enabled=True\nno_extrusion_enabled=1\nthreshold=0.99\nfailed_print_threshold_capture_dir=\nbed_debris_alert_capture_dir=/old/debris\n", strings.NewReplacer("enabled=true", "enabled=false", "failed_print_enabled=false", "failed_print_enabled=true", "no_extrusion_enabled=false", "no_extrusion_enabled=true", "failed_print_threshold_capture_dir=/new/failed", "failed_print_threshold_capture_dir=").Replace(printWatchDefaults), managed("print-watch.cfg", printWatch), false},
		{"print watch defaults", "[print_watch]\nenabled=false\nenabled=true\nfailed_print_enabled=bad\nthreshold=0.99\nbed_debris_alert_capture_dir=/old/debris\n", "", managed("print-watch.cfg", printWatch), false},
		{"print watch legacy JSON", `{"enabled":false,"bed_debris_alert_capture_dir":"","failed_print_threshold_capture_dir":"/old/path"}`, strings.NewReplacer("enabled=true", "enabled=false", "bed_debris_alert_capture_dir=/new/debris", "bed_debris_alert_capture_dir=").Replace(printWatchDefaults), managed("print-watch.cfg", printWatch), false},
		{"printer defaults", "[unknown]\nvalue: 1\n", "", managed("printer.cfg", printer), false},
		{"overrides defaults", overrideTemplate, "", managed("printer-overrides.cfg", overrides), false},
		{"geometry defaults", cartographerDefaults, "", managed("cartographer.cfg", cartographer), false},
		{"ambiguous hardware", "[include dxc2.cfg]\n# [include dxc2.cfg]\n", "", managed("printer-overrides.cfg", overrides), false},
		{"incomplete geometry", "[cartographer]\nx_offset: 4\n", "", managed("cartographer.cfg", cartographer), false},
		{"invalid geometry", strings.Replace(oldCartographer, "x_offset: 1.25", "x_offset: NaN", 1), "", managed("cartographer.cfg", cartographer), false},
		{"damaged calibration", autoSaveHeader, "", managed("printer.cfg", printer), true},
		{"unsupported file", "", "", managed("moonraker.conf", printer), true},
		{"path traversal", "", "", managed("../printer.cfg", printer), true},
		{"missing name", "", "", []string{"-merge-template", printer}, true},
		{"missing template", "", "", []string{"-merge-settings", "printer.cfg"}, true},
		{"empty legacy template", "", "", []string{"-merge-printer", ""}, true},
		{"conflicting modes", "", "", append(managed("printer.cfg", printer), "-merge-printer", printer), true},
		{"missing file", "", "", managed("printer.cfg", filepath.Join(dir, "missing")), true},
		{"directory", "", "", managed("printer.cfg", dir), true},
		{"oversized input", strings.Repeat("x", maxDefault+1), "", managed("printer.cfg", printer), true},
	} {
		t.Run(tt.label, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestFirmwareSettingsCLI$", "--"}, tt.args...)...)
			cmd.Env = append(os.Environ(), "K2_TEST_FIRMWARE_SETTINGS_CLI=1", "GORACE=atexit_sleep_ms=0")
			cmd.Stdin = strings.NewReader(tt.input)
			out, err := cmd.Output()
			if (err != nil) != tt.invalid || string(out) != tt.want {
				t.Fatalf("merge returned %q, %v; expected %q", string(out), err, tt.want)
			}
		})
	}
}

func TestFirmwareSettingsRejectsInvalidTemplates(t *testing.T) {
	dir := t.TempDir()
	for label, content := range map[string]string{
		"empty": "", "calibration": newPrinterDefaults + savedCalibration,
		"oversize": strings.Repeat("x", maxDefault+1), "invalid-utf8": "\xff", "nul": "abc\x00def",
	} {
		path := filepath.Join(dir, label)
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := mergeFirmwareSettings(strings.NewReader(""), &out, "printer.cfg", path); err == nil || out.Len() != 0 {
			t.Fatalf("accepted invalid template %s: %v", label, err)
		}
	}
}
