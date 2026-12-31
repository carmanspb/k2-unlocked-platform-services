package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func readyUpdateStatus() printerStatus {
	var s printerStatus
	s.Status.Webhooks.State = "ready"
	s.Status.PrintStats.State = "cancelled"
	s.Status.Idle.State = "Ready"
	s.Status.Motor.Ready = true
	return s
}

func TestUpdateSavesPendingCalibrationWithoutRestart(t *testing.T) {
	for _, firmware := range []bool{false, true} {
		t.Run(map[bool]string{false: "packages", true: "firmware"}[firmware], func(t *testing.T) {
			status := readyUpdateStatus()
			status.Status.Config.Pending = true
			queries, saves := 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/printer/objects/query":
					queries++
					json.NewEncoder(w).Encode(map[string]any{"result": status})
				case "/printer/gcode/script":
					if r.Method != http.MethodPost || r.URL.Query().Get("script") != "SAVE_CONFIG RESTART=0" {
						t.Errorf("unexpected command: %s %s", r.Method, r.URL)
					}
					saves++
					status.Status.Config.Pending = false
					w.Write([]byte(`{"result":"ok"}`))
				default:
					t.Errorf("unexpected request: %s", r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL}
			got, err := p.prepareUpdate(t.Context(), firmware)
			if err != nil || got.Status.Config.Pending || queries != 2 || saves != 1 {
				t.Fatalf("queries=%d saves=%d pending=%v err=%v", queries, saves, got.Status.Config.Pending, err)
			}
		})
	}
}

func TestUpdateSaveFailuresStopInstallation(t *testing.T) {
	for _, failure := range []string{"write_failed", "still_pending", "connection_lost", "printing_after_save"} {
		t.Run(failure, func(t *testing.T) {
			status := readyUpdateStatus()
			status.Status.Config.Pending = true
			saved := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/printer/gcode/script" {
					saved = true
					if failure == "write_failed" {
						http.Error(w, "cannot save", http.StatusBadRequest)
						return
					}
					w.Write([]byte(`{"result":"ok"}`))
					return
				}
				if saved {
					if failure == "connection_lost" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					if failure == "printing_after_save" {
						status.Status.Config.Pending = false
						status.Status.PrintStats.State = "printing"
					}
				}
				json.NewEncoder(w).Encode(map[string]any{"result": status})
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL}
			_, err := p.prepareUpdate(t.Context(), failure == "connection_lost")
			var oe operationError
			if !saved || !errors.As(err, &oe) || !strings.Contains(oe.message, map[string]string{
				"write_failed": "Could not save", "still_pending": "still unsaved", "connection_lost": "Could not verify", "printing_after_save": "print to finish",
			}[failure]) {
				t.Fatalf("saved=%v err=%v", saved, err)
			}
		})
	}
}

func TestUpdateReadinessExplainsBlockersWithoutSaving(t *testing.T) {
	cases := []struct {
		name, message string
		change        func(*printerStatus)
	}{
		{"printing", "print to finish", func(s *printerStatus) { s.Status.PrintStats.State = "printing" }},
		{"paused", "paused print", func(s *printerStatus) { s.Status.PrintStats.State = "paused" }},
		{"error", "print error", func(s *printerStatus) { s.Status.PrintStats.State = "error" }},
		{"homing", "homing", func(s *printerStatus) { s.Status.Motor.Homing = true }},
		{"filament", "filament change", func(s *printerStatus) { s.Status.CFS.Pending = true }},
		{"loading", "filament change", func(s *printerStatus) { s.Status.CFS.Activity.Action = "load" }},
		{"unloading", "filament change", func(s *printerStatus) { s.Status.CFS.Activity.Action = "unload" }},
		{"operation", "current operation", func(s *printerStatus) { s.Status.Idle.State = "Printing" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := readyUpdateStatus()
			s.Status.Config.Pending = true
			tc.change(&s)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("saved while busy: %s", r.URL)
				}
				json.NewEncoder(w).Encode(map[string]any{"result": s})
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL}
			_, err := p.prepareUpdate(t.Context(), false)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatal(err)
			}
		})
	}
}

func TestUpdateWithoutPendingChangesDoesNotSave(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/printer/objects/query" {
			t.Errorf("unexpected request: %s", r.URL)
		}
		json.NewEncoder(w).Encode(map[string]any{"result": readyUpdateStatus()})
	}))
	defer srv.Close()
	p := platform{moonraker: srv.URL}
	if _, err := p.prepareUpdate(t.Context(), false); err != nil || requests != 1 {
		t.Fatalf("requests=%d err=%v", requests, err)
	}
}

func TestPackagesStartReportsSaveFailure(t *testing.T) {
	saves := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/printer/gcode/script" {
			saves++
			http.Error(w, "config write failed", http.StatusBadRequest)
			return
		}
		status := readyUpdateStatus()
		status.Status.Config.Pending = true
		json.NewEncoder(w).Encode(map[string]any{"result": status})
	}))
	defer srv.Close()
	p := platform{runtime: t.TempDir(), etc: t.TempDir(), moonraker: srv.URL}
	lock, err := p.packageLock()
	if err != nil {
		t.Fatal(err)
	}
	if err = p.savePackages(packageState{ID: "test", Packages: []packageChange{{Name: "k2-system"}}}); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	_, err = p.startPackages(t.Context(), startPackages{ID: "test"})
	var oe operationError
	if saves != 1 || !errors.As(err, &oe) || oe.code != "config_save_failed" {
		t.Fatalf("saves=%d error=%v", saves, err)
	}
	state, err := p.readPackages()
	if err != nil || state.Updating || state.ID != "test" {
		t.Fatalf("update started or plan lost: %+v %v", state, err)
	}
}

func TestUpdateExplainsUnavailablePrinter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("attempted save without status")
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	p := platform{moonraker: srv.URL}
	if _, err := p.prepareUpdate(t.Context(), false); err != nil {
		t.Fatalf("unavailable Klipper blocked package update: %v", err)
	}
	_, err := p.prepareUpdate(t.Context(), true)
	var oe operationError
	if !errors.As(err, &oe) || oe.code != "printer_unavailable" || !strings.Contains(oe.message, "connection") {
		t.Fatal(err)
	}
}

func TestPackagesDoNotRequireKlipperOrReadyMotors(t *testing.T) {
	for _, change := range []struct {
		name string
		edit func(*printerStatus)
	}{
		{"motors_starting", func(s *printerStatus) { s.Status.Motor.Ready = false }},
		{"klipper_starting", func(s *printerStatus) { s.Status.Webhooks.State = "startup" }},
		{"klipper_shutdown", func(s *printerStatus) { s.Status.Webhooks.State = "shutdown" }},
		{"unknown_print_state", func(s *printerStatus) { s.Status.PrintStats.State = "" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			status := readyUpdateStatus()
			change.edit(&status)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected save")
				}
				json.NewEncoder(w).Encode(map[string]any{"result": status})
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL}
			if _, err := p.prepareUpdate(t.Context(), false); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPackagesCheckKnownActivityEvenWhenKlipperIsNotReady(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*printerStatus)
	}{
		{"printing", func(s *printerStatus) { s.Status.PrintStats.State = "printing" }},
		{"paused", func(s *printerStatus) { s.Status.PrintStats.State = "paused" }},
		{"print_error", func(s *printerStatus) { s.Status.PrintStats.State = "error" }},
		{"filament", func(s *printerStatus) { s.Status.CFS.Pending = true }},
		{"homing", func(s *printerStatus) { s.Status.Motor.Homing = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := readyUpdateStatus()
			status.Status.Webhooks.State = "shutdown"
			tc.change(&status)
			if updateBlockReason(status, false) == "" {
				t.Fatal("known activity was ignored")
			}
		})
	}
}

func TestPackageAndFirmwareReadinessTerminology(t *testing.T) {
	status := readyUpdateStatus()
	status.Status.PrintStats.State = "printing"
	if got := updateBlockReason(status, false); got != "Wait for the print to finish before updating." {
		t.Fatal(got)
	}
	if got := updateBlockReason(status, true); got != "Wait for the print to finish before upgrading." {
		t.Fatal(got)
	}
	var installerStatus printerStatus
	if got := firmwareFilamentCheck(installerStatus); got == nil || !strings.Contains(got.Error(), "before upgrading the firmware") {
		t.Fatal(got)
	}
	status = readyUpdateStatus()
	status.Status.Config.Pending = true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/printer/gcode/script" {
			http.Error(w, "save failed", 400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"result": status})
	}))
	defer srv.Close()
	p := platform{moonraker: srv.URL}
	for _, tc := range []struct {
		firmware bool
		term     string
	}{{false, "update"}, {true, "upgrade"}} {
		_, err := p.prepareUpdate(t.Context(), tc.firmware)
		var result operationError
		if !errors.As(err, &result) || result.code != "config_save_failed" || !strings.Contains(result.message, "The "+tc.term+" was stopped") {
			t.Fatal(err)
		}
	}
}
