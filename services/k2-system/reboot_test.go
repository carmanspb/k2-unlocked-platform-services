package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSystemReboot(t *testing.T) {
	for _, tc := range []struct {
		name, params, printerState, errorCode string
		homing, commandFailed                 bool
	}{
		{name: "unconfirmed", params: `{}`, printerState: "standby", errorCode: "invalid_params"},
		{name: "extra arguments", params: `{"confirm":true,"force":true}`, printerState: "standby", errorCode: "invalid_params"},
		{name: "printing", params: `{"confirm":true}`, printerState: "printing", errorCode: "printer_busy"},
		{name: "paused", params: `{"confirm":true}`, printerState: "paused", errorCode: "printer_busy"},
		{name: "homing", params: `{"confirm":true}`, printerState: "standby", homing: true, errorCode: "printer_busy"},
		{name: "unavailable", params: `{"confirm":true}`, errorCode: "printer_busy"},
		{name: "command failure", params: `{"confirm":true}`, printerState: "standby", commandFailed: true, errorCode: "reboot_failed"},
		{name: "idle", params: `{"confirm":true}`, printerState: "standby"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.printerState == "" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":"ready"},"print_stats":{"state":%q},"idle_timeout":{"state":"Ready"},"motor_control":{"is_homing":%t}}}}`, tc.printerState, tc.homing)
			}))
			defer server.Close()
			p := platform{runtime: t.TempDir(), moonraker: server.URL}
			calls := 0
			reboot := p.rebootMethod(func(context.Context) error {
				calls++
				if tc.commandFailed {
					return errors.New("command failed")
				}
				return nil
			})
			result, err := reboot(t.Context(), json.RawMessage(tc.params))
			if tc.errorCode == "" {
				if err != nil || result == nil || !result.(map[string]bool)["accepted"] || calls != 1 {
					t.Fatalf("result = %v, error = %v, reboot calls = %d", result, err, calls)
				}
				return
			}
			if err == nil || err.Code != tc.errorCode || calls > 1 || (calls == 1) != tc.commandFailed {
				t.Fatalf("error = %v, reboot calls = %d, want %s", err, calls, tc.errorCode)
			}
		})
	}
}

func TestSystemRebootExplainsBlocker(t *testing.T) {
	for _, tc := range []struct {
		name, status, message string
		draft                 bool
	}{
		{name: "unsaved configuration", status: `"configfile":{"save_config_pending":true}`, message: "Unsaved changes. Open Calibration and tap Save configuration."},
		{name: "homing", status: `"motor_control":{"is_homing":true}`, message: "Wait for homing to finish."},
		{name: "filament change", status: `"k2_cfs":{"change_pending":true}`, message: "Wait for the filament change to finish."},
		{name: "filament unload", status: `"k2_cfs":{"filament_activity":{"action":"unload"}}`, message: "Wait for the filament change to finish."},
		{name: "hardware draft", draft: true, message: "Apply or discard your hardware changes."},
		{name: "printing", status: `"print_stats":{"state":"printing"}`, message: "Finish or cancel the print."},
		{name: "paused", status: `"print_stats":{"state":"paused"}`, message: "Finish or cancel the print."},
		{name: "unknown print state", status: `"print_stats":{}`, message: "Can't check the print status. Try again."},
		{name: "busy Klipper", status: `"idle_timeout":{"state":"Printing"}`, message: "The printer is busy. Try again in a moment."},
		{name: "unknown idle state", status: `"idle_timeout":{}`, message: "Can't tell if the printer is idle. Try again."},
		{name: "Klipper shutdown", status: `"webhooks":{"state":"shutdown"}`, message: "The printer isn't ready. Check the home screen."},
		{name: "Moonraker unavailable", status: "unavailable", message: "Can't read the printer status. Try again."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.status == "unavailable" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				status := map[string]json.RawMessage{
					"webhooks":     json.RawMessage(`{"state":"ready"}`),
					"print_stats":  json.RawMessage(`{"state":"standby"}`),
					"idle_timeout": json.RawMessage(`{"state":"Ready"}`),
				}
				if err := json.Unmarshal([]byte("{"+tc.status+"}"), &status); err != nil {
					t.Errorf("invalid test status: %v", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"status": status}}); err != nil {
					t.Errorf("write test status: %v", err)
				}
			}))
			defer server.Close()
			p := platform{runtime: t.TempDir(), moonraker: server.URL}
			if tc.draft {
				p.hardwareDraft = &hardwareDraft{expires: time.Now().Add(time.Minute)}
			}
			reboot := p.rebootMethod(func(context.Context) error {
				t.Fatal("reboot called despite a blocker")
				return nil
			})
			result, err := reboot(t.Context(), json.RawMessage(`{"confirm":true}`))
			if result != nil || err == nil || err.Code != "printer_busy" || err.Message != tc.message {
				t.Fatalf("result = %v, error = %v, want printer_busy: %s", result, err, tc.message)
			}
		})
	}
}
