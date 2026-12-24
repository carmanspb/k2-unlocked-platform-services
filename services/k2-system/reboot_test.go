package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSystemPowerActions(t *testing.T) {
	for _, action := range []string{"reboot", "shutdown"} {
		t.Run(action, func(t *testing.T) { testSystemPowerAction(t, action) })
	}
}

func testSystemPowerAction(t *testing.T, action string) {
	for _, tc := range []struct {
		name, params, printerState, errorCode, webhook string
		homing, commandFailed                          bool
	}{
		{name: "unconfirmed", params: `{}`, printerState: "standby", errorCode: "invalid_params"},
		{name: "extra arguments", params: `{"confirm":true,"force":true}`, printerState: "standby", errorCode: "invalid_params"},
		{name: "printing", params: `{"confirm":true}`, printerState: "printing", errorCode: "printer_busy"},
		{name: "paused", params: `{"confirm":true}`, printerState: "paused", errorCode: "printer_busy"},
		{name: "homing", params: `{"confirm":true}`, printerState: "standby", homing: true, errorCode: "printer_busy"},
		{name: "unavailable", params: `{"confirm":true}`},
		{name: "command failure", params: `{"confirm":true}`, printerState: "standby", commandFailed: true, errorCode: "reboot_failed"},
		{name: "idle", params: `{"confirm":true}`, printerState: "standby"},
		{name: "Klipper shutdown", params: `{"confirm":true}`, printerState: "standby", webhook: "shutdown"},
		{name: "known paused while not ready", params: `{"confirm":true}`, printerState: "paused", webhook: "shutdown", errorCode: "printer_busy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.printerState == "" {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				webhook := tc.webhook
				if webhook == "" {
					webhook = "ready"
				}
				fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":%q},"print_stats":{"state":%q},"idle_timeout":{"state":"Ready"},"motor_control":{"is_homing":%t}}}}`, webhook, tc.printerState, tc.homing)
			}))
			defer server.Close()
			p := platform{runtime: t.TempDir(), moonraker: server.URL}
			calls := 0
			reboot := p.powerMethod(action, func(context.Context, string) error {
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
			if err == nil || err.Code != strings.ReplaceAll(tc.errorCode, "reboot", action) || calls > 1 || (calls == 1) != tc.commandFailed {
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
		{name: "homing", status: `"motor_control":{"is_homing":true}`, message: "Wait for homing to finish before rebooting."},
		{name: "filament change", status: `"k2_cfs":{"change_pending":true}`, message: "Wait for the filament change to finish before rebooting."},
		{name: "filament unload", status: `"k2_cfs":{"filament_activity":{"action":"unload"}}`, message: "Wait for the filament change to finish before rebooting."},
		{name: "hardware draft", draft: true},
		{name: "printing", status: `"print_stats":{"state":"printing"}`, message: "Finish or cancel the print before rebooting."},
		{name: "paused", status: `"print_stats":{"state":"paused"}`, message: "Finish or cancel the paused print before rebooting."},
		{name: "unknown print state", status: `"print_stats":{}`},
		{name: "busy Klipper", status: `"idle_timeout":{"state":"Printing"}`, message: "Wait for the current operation to finish before rebooting."},
		{name: "unknown idle state", status: `"idle_timeout":{}`},
		{name: "Klipper shutdown", status: `"webhooks":{"state":"shutdown"}`},
		{name: "Moonraker unavailable", status: "unavailable"},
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
			calls := 0
			reboot := p.rebootMethod(func(context.Context) error { calls++; return nil })
			result, err := reboot(t.Context(), json.RawMessage(`{"confirm":true}`))
			if tc.message == "" {
				if err != nil || result == nil || calls != 1 {
					t.Fatalf("calls=%d result=%v err=%v", calls, result, err)
				}
				return
			}
			if calls != 0 || result != nil || err == nil || err.Code != "printer_busy" || err.Message != tc.message {
				t.Fatalf("result = %v, error = %v, want printer_busy: %s", result, err, tc.message)
			}
		})
	}
}

func TestSystemRebootAllowsUnappliedHardwareDraft(t *testing.T) {
	p := platform{runtime: t.TempDir(), moonraker: "http://127.0.0.1:0", hardwareDraft: &hardwareDraft{token: "draft", expires: time.Now().Add(time.Minute)}}
	calls := 0
	reboot := p.rebootMethod(func(context.Context) error { calls++; return nil })
	_, err := reboot(t.Context(), json.RawMessage(`{"confirm":true}`))
	if err != nil || calls != 1 || p.hardwareDraft == nil || p.hardwareDraft.token != "draft" {
		t.Fatalf("calls=%d draft=%v err=%v", calls, p.hardwareDraft, err)
	}
}

func TestSystemPowerActionsSavePendingConfigWithoutRestart(t *testing.T) {
	for _, action := range []string{"reboot", "shutdown"} {
		t.Run(action, func(t *testing.T) { testSystemPowerActionSavesPendingConfig(t, action) })
	}
}

func testSystemPowerActionSavesPendingConfig(t *testing.T, action string) {
	for _, scenario := range []string{"saved", "write_failed", "still_pending", "print_started"} {
		t.Run(scenario, func(t *testing.T) {
			saved, saves, calls := false, 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/printer/gcode/script" {
					if r.Method != http.MethodPost || r.URL.Query().Get("script") != "SAVE_CONFIG RESTART=0" {
						t.Errorf("unexpected save: %s %s", r.Method, r.URL)
					}
					saves++
					if scenario == "write_failed" {
						http.Error(w, "cannot write", http.StatusBadRequest)
						return
					}
					saved = true
					w.Write([]byte(`{"result":"ok"}`))
					return
				}
				if r.URL.Path != "/printer/objects/query" {
					t.Errorf("unexpected request: %s", r.URL)
				}
				pending := !saved || scenario == "still_pending"
				state := "standby"
				if saved && scenario == "print_started" {
					state = "printing"
				}
				fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":"ready"},"print_stats":{"state":%q},"idle_timeout":{"state":"Ready"},"configfile":{"save_config_pending":%t}}}}`, state, pending)
			}))
			defer srv.Close()
			p := platform{runtime: t.TempDir(), moonraker: srv.URL}
			reboot := p.powerMethod(action, func(context.Context, string) error { calls++; return nil })
			_, err := reboot(t.Context(), json.RawMessage(`{"confirm":true}`))
			if saves != 1 {
				t.Fatalf("save calls=%d", saves)
			}
			if scenario == "saved" {
				if err != nil || calls != 1 {
					t.Fatalf("reboot calls=%d err=%v", calls, err)
				}
			} else {
				want := "config_save_failed"
				if scenario == "print_started" {
					want = "printer_busy"
				}
				if err == nil || err.Code != want || calls != 0 {
					t.Fatalf("reboot calls=%d err=%v", calls, err)
				}
			}
		})
	}
}

func TestSystemRebootRetainsSoftwareUpdateLock(t *testing.T) {
	p := platform{runtime: t.TempDir()}
	lock, err := p.packageLock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = p.savePackages(packageState{Updating: true}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	reboot := p.rebootMethod(func(context.Context) error { calls++; return nil })
	_, apiErr := reboot(t.Context(), json.RawMessage(`{"confirm":true}`))
	if apiErr == nil || apiErr.Code != "busy" || calls != 0 {
		t.Fatalf("calls=%d err=%v", calls, apiErr)
	}
}

func TestShutdownActions(t *testing.T) {
	for _, tc := range []struct{ params, want, code string }{
		{`{"confirm":true}`, "poweroff", ""},
		{`{"confirm":true,"action":"poweroff"}`, "poweroff", ""},
		{`{"confirm":true,"action":"halt"}`, "halt", ""},
		{`{"confirm":true,"action":"reboot"}`, "", "invalid_params"},
		{`{"confirm":true,"action":"poweroff -f"}`, "", "invalid_params"},
	} {
		t.Run(tc.params, func(t *testing.T) {
			p := platform{runtime: t.TempDir(), moonraker: "http://127.0.0.1:0"}
			called := ""
			shutdown := p.powerMethod("shutdown", func(_ context.Context, action string) error { called = action; return nil })
			result, err := shutdown(t.Context(), json.RawMessage(tc.params))
			if called != tc.want || (tc.code == "" && (err != nil || result == nil)) || (tc.code != "" && (err == nil || err.Code != tc.code)) {
				t.Fatalf("action=%q result=%v err=%v", called, result, err)
			}
		})
	}
}

func TestShutdownRetainsSoftwareUpdateLock(t *testing.T) {
	p := platform{runtime: t.TempDir()}
	lock, err := p.packageLock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = p.savePackages(packageState{Updating: true}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	shutdown := p.powerMethod("shutdown", func(context.Context, string) error { calls++; return nil })
	_, apiErr := shutdown(t.Context(), json.RawMessage(`{"confirm":true}`))
	if apiErr == nil || apiErr.Code != "busy" || calls != 0 {
		t.Fatalf("calls=%d err=%v", calls, apiErr)
	}
}
