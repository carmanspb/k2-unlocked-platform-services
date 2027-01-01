package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

func TestPairedServiceOrder(t *testing.T) {
	for _, tc := range []struct {
		id, action string
		running    bool
		want       []string
	}{
		{hardwareBusService, "restart", true, []string{"guard", "k2-klipper stop", "k2-hardware-bus stop", "k2-hardware-bus start", "k2-klipper start"}},
		{klipperService, "restart", true, []string{"guard", "k2-klipper stop", "k2-hardware-bus stop", "k2-hardware-bus start", "k2-klipper start"}},
		{hardwareBusService, "restart", false, []string{"k2-hardware-bus stop", "k2-hardware-bus start"}},
		{klipperService, "start", false, []string{"k2-hardware-bus stop", "k2-hardware-bus start", "k2-klipper start"}},
		{hardwareBusService, "stop", true, []string{"guard", "k2-klipper stop", "k2-hardware-bus stop"}},
		{klipperService, "stop", true, []string{"guard", "k2-klipper stop", "k2-hardware-bus stop"}},
	} {
		t.Run(tc.id+"/"+tc.action+fmt.Sprint(tc.running), func(t *testing.T) {
			var got []string
			err := pairedServiceAction(tc.id, tc.action, tc.running,
				func() error { got = append(got, "guard"); return nil },
				func(id, a string) error { got = append(got, id+" "+a); return nil })
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestPairedServiceStopsOnFailure(t *testing.T) {
	for _, fail := range []string{"guard", "k2-klipper stop", "k2-hardware-bus stop", "k2-hardware-bus start"} {
		var got []string
		step := func(s string) error {
			got = append(got, s)
			if s == fail {
				return errors.New("failure")
			}
			return nil
		}
		err := pairedServiceAction(hardwareBusService, "restart", true, func() error { return step("guard") },
			func(id, a string) error { return step(id + " " + a) })
		if err == nil || got[len(got)-1] != fail {
			t.Fatalf("did not stop at %s: %v %v", fail, got, err)
		}
	}
	if err := pairedServiceAction(hardwareBusService, "start", true, func() error { t.Fatal("guard"); return nil },
		func(string, string) error { t.Fatal("command"); return nil }); err == nil {
		t.Fatal("start underneath active client")
	}
}

func TestHardwareBusIdleGuard(t *testing.T) {
	for _, tc := range []struct {
		state, print, idle, activity string
		homing, pending              bool
		want                         bool
	}{
		{"ready", "standby", "Idle", "", false, false, true},
		{"ready", "printing", "Printing", "", false, false, false},
		{"ready", "paused", "Ready", "", false, false, false},
		{"ready", "standby", "Ready", "", true, false, false},
		{"ready", "complete", "Ready", "load", false, false, false},
		{"ready", "cancelled", "Ready", "", false, true, false},
		{"shutdown", "error", "Idle", "", false, false, true},
		{"ready", "standby", "", "", false, false, false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"result":{"status":{"webhooks":{"state":%q},"print_stats":{"state":%q},"idle_timeout":{"state":%q},"motor_control":{"is_homing":%t},"virtual_sdcard":{"is_active":false},"pause_resume":{"is_paused":false},"toolhead":{"print_time":1,"estimated_print_time":2},"k2_cfs":{"change_pending":%t,"filament_activity":{"action":%q}}}}}`, tc.state, tc.print, tc.idle, tc.homing, tc.pending, tc.activity)
		}))
		p := platform{moonraker: s.URL}
		err := p.hardwareBusIdle(t.Context())
		s.Close()
		if (err == nil) != tc.want {
			t.Fatalf("%+v got %v", tc, err)
		}
	}
}

func TestMoonrakerHardwareBusRestartUsesScopedPair(t *testing.T) {
	p := platform{}
	var order []string
	methods := p.moonrakerServiceMethods(map[string]method{
		"service.set": func(_ context.Context, params json.RawMessage) (any, *control.APIError) {
			var r struct{ ID, Action string }
			if err := json.Unmarshal(params, &r); err != nil {
				t.Fatal(err)
			}
			err := pairedServiceAction(r.ID, r.Action, true, func() error { order = append(order, "idle"); return nil },
				func(id, a string) error { order = append(order, id+" "+a); return nil })
			if err != nil {
				t.Fatal(err)
			}
			return map[string]bool{"running": true}, nil
		},
	}, []string{hardwareBusService})
	_, err := methods["service.set"](t.Context(), json.RawMessage(`{"id":"k2-hardware-bus","action":"restart"}`))
	if err != nil || !reflect.DeepEqual(order, []string{"idle", "k2-klipper stop", "k2-hardware-bus stop", "k2-hardware-bus start", "k2-klipper start"}) {
		t.Fatalf("%v %v", order, err)
	}
	order = nil
	_, err = methods["service.set"](t.Context(), json.RawMessage(`{"id":"k2-hardware-bus","action":"enable"}`))
	if err == nil || len(order) != 0 {
		t.Fatal("invalid action reached backend")
	}
}

func TestHardwareBusIdleGuardRequiresCurrentSafetyFacts(t *testing.T) {
	for _, status := range []string{
		`{"webhooks":{"state":"ready"},"print_stats":{"state":"complete"},"idle_timeout":{"state":"Idle"},"motor_control":{"is_homing":false},"virtual_sdcard":{"is_active":true},"pause_resume":{"is_paused":false},"toolhead":{"print_time":1,"estimated_print_time":2},"k2_cfs":{"change_pending":false}}`,
		`{"webhooks":{"state":"shutdown"},"print_stats":{"state":"error"},"idle_timeout":{"state":"Idle"},"motor_control":{"is_homing":false},"virtual_sdcard":{"is_active":false},"pause_resume":{"is_paused":true},"toolhead":{"print_time":1,"estimated_print_time":2},"k2_cfs":{"change_pending":false}}`,
		`{"webhooks":{"state":"ready"},"print_stats":{"state":"standby"},"idle_timeout":{"state":"Ready"},"motor_control":{"is_homing":false},"virtual_sdcard":{"is_active":false},"pause_resume":{"is_paused":false},"toolhead":{"print_time":3,"estimated_print_time":2},"k2_cfs":{"change_pending":false}}`,
		`{"webhooks":{"state":"shutdown"},"print_stats":{"state":"error"},"idle_timeout":{"state":"Idle"}}`,
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"result":{"status":%s}}`, status)
		}))
		p := platform{moonraker: s.URL}
		err := p.hardwareBusIdle(t.Context())
		s.Close()
		if err == nil {
			t.Fatalf("unsafe or incomplete state accepted: %s", status)
		}
	}
}
