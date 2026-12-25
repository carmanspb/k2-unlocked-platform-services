package main

import (
	"strings"
	"testing"
	"time"
)

// Match the block emitted by Klipper's ConfigAutoSave, including multiline mesh data.
const savedCalibration = `#*# <---------------------- SAVE_CONFIG ---------------------->
#*# DO NOT EDIT THIS BLOCK OR BELOW. The contents are auto-generated.
#*#
#*# [box]
#*# cut_pos_x = -7.25
#*#
#*# [extruder]
#*# pid_kp = 21.125
#*#
#*# [bed_mesh default]
#*# points =
#*# 	0.01, 0.02
#*# 	0.03, 0.04
#*# x_count = 2
`

const newPrinterDefaults = `[box]
cut_pos_x: -6.0
cut_pos_y: 200
[extruder]
pid_kp: 14.296
pid_ki: 1.271
[bed_mesh default]
points:
    0.0, 0.0
    0.0, 0.0
x_count: 2
`

const calibratedPrinterDefaults = `[box]
#cut_pos_x: -6.0
cut_pos_y: 200
[extruder]
#pid_kp: 14.296
pid_ki: 1.271
[bed_mesh default]
#points:
#    0.0, 0.0
#    0.0, 0.0
#x_count: 2
`

func printerUpdate(t *testing.T, f versionFixture, scoped bool, model, version string) {
	t.Helper()
	var err error
	if scoped {
		err = updateScope(f.defaults, f.target, f.storage, f.state, model, "printer", versionEntries, true)
	} else {
		err = f.update(t, model, version)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestPrinterUpdateCarriesSavedCalibration(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		for _, model := range []string{"K2Plus", "K2Pro"} {
			for _, ending := range []string{"\n", "\r\n"} {
				t.Run(model+"/"+map[bool]string{false: "versioned", true: "scoped"}[scoped]+"/"+map[string]string{"\n": "LF", "\r\n": "CRLF"}[ending], func(t *testing.T) {
					f := newVersionFixture(t)
					printerUpdate(t, f, scoped, model, "1.0.0")
					block := strings.ReplaceAll(savedCalibration, "\n", ending)
					old := "[box]\n#cut_pos_x: -6.0\n\n" + block
					writeConfig(t, f.target, "printer.cfg", old)
					writeConfig(t, f.defaults, model+".cfg", newPrinterDefaults)
					printerUpdate(t, f, scoped, model, "1.1.0")
					expectConfig(t, f.target, "printer.cfg", calibratedPrinterDefaults+"\n"+block)
					archives := f.archives(t)
					if len(archives) != 1 || readArchive(t, archives[0])["config/printer.cfg"] != old {
						t.Fatal("backup did not retain the exact pre-update configuration")
					}
					printerUpdate(t, f, scoped, model, "1.1.0")
					expectConfig(t, f.target, "printer.cfg", calibratedPrinterDefaults+"\n"+block)
					if len(f.archives(t)) != 1 {
						t.Fatal("unchanged defaults caused another replacement")
					}
					if scoped {
						state, err := readScopeState(f.state, "printer.json")
						if err != nil || state["printer.cfg"] != settingsDigest([]byte(newPrinterDefaults)) {
							t.Fatal("scope state must track bundled defaults rather than calibration", err)
						}
					}
					writeConfig(t, f.defaults, model+".cfg", newPrinterDefaults+"# another update\n")
					printerUpdate(t, f, scoped, model, "1.2.0")
					expectConfig(t, f.target, "printer.cfg", calibratedPrinterDefaults+"# another update\n\n"+block)
				})
			}
		}
	}
}

func TestUnrecordedPrinterUpdateCarriesSavedCalibration(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		f := newVersionFixture(t)
		writeConfig(t, f.target, "printer.cfg", "[box]\n\n"+savedCalibration)
		// A bundled autosave must never introduce a second block or replace the live one.
		writeConfig(t, f.defaults, "K2Plus.cfg", newPrinterDefaults+"\n"+strings.ReplaceAll(savedCalibration, "-7.25", "-5.0"))
		printerUpdate(t, f, scoped, "K2Plus", "1.0.0")
		expectConfig(t, f.target, "printer.cfg", calibratedPrinterDefaults+"\n"+savedCalibration)
	}
}

func TestInvalidSavedCalibrationStopsPrinterUpdate(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		for _, old := range []string{
			"[box]\n#*# <---------------------- SAVE_CONFIG ---------------------->\n#*# [box]\n#*# cut_pos_x = -7.25\n",
			"[box]\n\n" + savedCalibration + "\n" + savedCalibration,
			"[box]\n\n" + savedCalibration + "\n" + autoSaveHeader,
			"[box]\n\n" + savedCalibration + "[box]\ncut_pos_x: -5.0\n",
		} {
			f := newVersionFixture(t)
			printerUpdate(t, f, scoped, "K2Plus", "1.0.0")
			writeConfig(t, f.target, "printer.cfg", old)
			writeConfig(t, f.defaults, "K2Plus.cfg", newPrinterDefaults)
			writeConfig(t, f.defaults, "common.cfg", "updated common")
			entries := []setting{versionEntries[1], versionEntries[0]}
			var err error
			if scoped {
				err = updateScope(f.defaults, f.target, f.storage, f.state, "K2Plus", "printer", entries, true)
			} else {
				err = updateVersion(f.defaults, f.target, f.storage, f.state, "K2Plus", entries, "1.1.0", time.Now())
			}
			if err == nil || !strings.Contains(err.Error(), "SAVE_CONFIG") {
				t.Fatalf("expected SAVE_CONFIG validation failure, got %v", err)
			}
			expectConfig(t, f.target, "printer.cfg", old)
			expectConfig(t, f.target, "common.cfg", "shared")
			if len(f.archives(t)) != 0 {
				t.Fatal("invalid calibration should fail preflight")
			}
		}
	}
}

func TestSavedCalibrationWithoutFinalNewlineKeepsUnrelatedDefaults(t *testing.T) {
	f := newVersionFixture(t)
	block := strings.TrimSuffix(savedCalibration, "\n")
	writeConfig(t, f.target, "printer.cfg", "[box]\n\n"+block)
	writeConfig(t, f.defaults, "K2Plus.cfg", "[extruder]\nPID_KP = 14.296 ; bundled value\npid_ki: 1.271\n[box]\n# cut_pos_x: already commented\ncut_pos_y: 200\n[gcode_macro CUSTOM]\ngcode:\n    M118 cut_pos_x: unchanged\n")
	printerUpdate(t, f, true, "K2Plus", "1.0.0")
	expectConfig(t, f.target, "printer.cfg", "[extruder]\n#PID_KP = 14.296 ; bundled value\npid_ki: 1.271\n[box]\n# cut_pos_x: already commented\ncut_pos_y: 200\n[gcode_macro CUSTOM]\ngcode:\n    M118 cut_pos_x: unchanged\n\n"+block)
}

func TestSavedCalibrationChangedAfterPlanningIsNotReplaced(t *testing.T) {
	for _, scoped := range []bool{false, true} {
		f := newVersionFixture(t)
		writeConfig(t, f.target, "printer.cfg", "[box]\n\n"+savedCalibration)
		writeConfig(t, f.defaults, "K2Plus.cfg", newPrinterDefaults)
		plan, err := planSettings(f.defaults, f.target, "K2Plus", versionEntries)
		if err != nil {
			t.Fatal(err)
		}
		changes, next, err := changesForScope(f.target, plan, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := preparePrinterUpdate(f.target, plan); err != nil {
			t.Fatal(err)
		}
		concurrent := "[box]\n\n" + strings.ReplaceAll(savedCalibration, "-7.25", "-7.50")
		writeConfig(t, f.target, "printer.cfg", concurrent)
		if scoped {
			err = applyScope(f.target, f.state, "printer.json", changes, next)
		} else {
			err = applySettings(f.target, plan, true)
		}
		if err == nil {
			t.Fatal("replaced calibration saved after the update was prepared")
		}
		expectConfig(t, f.target, "printer.cfg", concurrent)
	}
}

func TestOversizedSavedCalibrationStopsPrinterUpdate(t *testing.T) {
	f := newVersionFixture(t)
	old := "[box]\n\n" + savedCalibration
	writeConfig(t, f.target, "printer.cfg", old)
	writeConfig(t, f.defaults, "K2Plus.cfg", "#"+strings.Repeat("x", maxDefault-1))
	if err := f.update(t, "K2Plus", "1.0.0"); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("expected combined size limit error, got %v", err)
	}
	expectConfig(t, f.target, "printer.cfg", old)
}

func TestFirmwareMergeUsesSameCalibrationAsAPK(t *testing.T) {
	f := newVersionFixture(t)
	writeConfig(t, f.defaults, "model.cfg", newPrinterDefaults)
	path := f.defaults.Name() + "/model.cfg"
	for _, tt := range []struct {
		old, want string
		invalid   bool
	}{
		{"", "", false}, {"[box]\n", "", false},
		{"[old]\n\n" + savedCalibration, calibratedPrinterDefaults + "\n" + savedCalibration, false},
		{autoSaveHeader + "#*# [probe]\n#*# invalid\n", "", true},
		{autoSaveHeader + "#*# [include custom.cfg]\n#*# x = 1\n", "", true},
		{autoSaveHeader, "", true},
	} {
		var out strings.Builder
		err := mergeFirmwarePrinter(strings.NewReader(tt.old), &out, path)
		if (err != nil) != tt.invalid || out.String() != tt.want {
			t.Fatalf("merge returned %q, %v", out.String(), err)
		}
	}
}

func TestIndentedPrinterDefaultsRespectSavedValues(t *testing.T) {
	template := "[extruder]\n control: pid\n pid_kp: 12\n pid_ki: 1\n[gcode_macro CUSTOM]\n gcode:\n    pid_kp: keep\n"
	want := strings.Replace(template, " pid_kp: 12", "# pid_kp: 12", 1)
	if got := string(commentSavedDefaults([]byte(template), []byte(savedCalibration))); got != want {
		t.Fatalf("merged %q", got)
	}
}
