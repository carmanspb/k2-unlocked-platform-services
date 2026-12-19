package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const filamentSensor = "filament_switch_sensor filament_sensor"
const clearSensor = `,"filament_switch_sensor filament_sensor":{"filament_detected":false}`

var firmwareStates = []struct {
	name, fields, code string
}{
	{"missing sensor", "", "filament_unknown"},
	{"unknown sensor", `,"filament_switch_sensor filament_sensor":{"filament_detected":null}`, "filament_unknown"},
	{"loaded", `,"filament_switch_sensor filament_sensor":{"filament_detected":true}`, "filament_loaded"},
	{"unloading", clearSensor + `,"box":{"operation":{"state":"running","kind":"unload"}}`, "printer_busy"},
	{"request active", clearSensor + `,"box_api":{"active_request_id":"abc:1"}`, "printer_busy"},
	{"legacy unload", clearSensor + `,"k2_cfs":{"filament_activity":{"action":"unload"}}`, "printer_busy"},
	{"no CFS", clearSensor, ""},
	{"idle CFS", clearSensor + `,"box":{"operation":null},"box_api":{"active_request_id":null}`, ""},
}

func firmwarePrinterReply(fields string) string {
	return `{"id":1,"result":{"status":{"motor_control":{"motor_ready":true},"webhooks":{"state":"ready"},
    "print_stats":{"state":"standby"},"idle_timeout":{"state":"Ready"},
    "extruder":{"target":0,"power":0},"heater_bed":{"target":0,"power":0},
    "heater_generic chamber_heater":{"target":0,"power":0}` + fields + `}}}`
}

func TestFirmwareFilamentPreflight(t *testing.T) {
	for _, tc := range firmwareStates {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get(filamentSensor) != "filament_detected" || q.Get("box") != "operation" || q.Get("box_api") != "active_request_id" {
					t.Error("missing filament checks", q)
				}
				fmt.Fprint(w, firmwarePrinterReply(tc.fields))
			}))
			defer srv.Close()
			p := platform{moonraker: srv.URL, runtime: t.TempDir(), etc: t.TempDir()}
			methods := map[string]method{}
			p.register(methods)
			request, _ := json.Marshal(installRequest{ID: strings.Repeat("a", 64), Confirmed: true})
			_, failure := methods["firmware.install"](t.Context(), request)
			want := tc.code
			if want == "" {
				want = "stale" // Empty /etc reaches the offer check without a network request.
			}
			if failure == nil || failure.Code != want {
				t.Fatalf("expected %s, got %v", want, failure)
			}
		})
	}
}

func TestFirmwareFilamentHandoff(t *testing.T) {
	p := platform{runtime: t.TempDir()}
	dir := filepath.Join(p.runtime, "klipper")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "klippy.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for _, tc := range firmwareStates {
		t.Run(tc.name, func(t *testing.T) {
			ready := make(chan bool, 1)
			go func() { ready <- p.klipperReadyForUpdate(true) }()
			listener.(*net.UnixListener).SetDeadline(time.Now().Add(3 * time.Second))
			c, err := listener.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(3 * time.Second))
			raw, err := bufio.NewReader(c).ReadBytes(3)
			if err != nil {
				t.Fatal(err)
			}
			var req struct {
				Params struct{ Objects map[string][]string }
			}
			if err = json.Unmarshal(raw[:len(raw)-1], &req); err != nil {
				t.Fatal(err)
			}
			for object, field := range map[string]string{filamentSensor: "filament_detected", "box": "operation", "box_api": "active_request_id"} {
				if fields := req.Params.Objects[object]; len(fields) != 1 || fields[0] != field {
					t.Error("missing", object, field)
				}
			}
			fmt.Fprint(c, firmwarePrinterReply(tc.fields), "\x03")
			if <-ready != (tc.code == "") {
				t.Fatal("incorrect handoff decision")
			}
		})
	}
}
