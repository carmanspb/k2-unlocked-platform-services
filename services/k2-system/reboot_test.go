package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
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
