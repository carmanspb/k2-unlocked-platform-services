package main

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

func TestMoonrakerServiceMethods(t *testing.T) {
	called := false
	backing := map[string]method{
		"service.get": func(context.Context, json.RawMessage) (any, *control.APIError) {
			return map[string]bool{"running": true}, nil
		},
		"service.set": func(context.Context, json.RawMessage) (any, *control.APIError) {
			called = true
			return map[string]bool{"running": true}, nil
		},
		"web.set": func(context.Context, json.RawMessage) (any, *control.APIError) {
			t.Fatal("unrelated method exposed")
			return nil, nil
		},
		"timelapse.get": func(context.Context, json.RawMessage) (any, *control.APIError) {
			return map[string]bool{"enabled": false}, nil
		},
		"timelapse.set": func(_ context.Context, params json.RawMessage) (any, *control.APIError) {
			if string(params) != `{"enabled":true}` {
				t.Fatalf("unexpected timelapse parameters: %s", params)
			}
			return map[string]bool{"enabled": true}, nil
		},
	}
	p := platform{}
	methods := p.moonrakerServiceMethods(backing, []string{"k2-klipper"})
	backing["service.set"] = serviceScope(backing["service.set"], []string{"k2-camera"})
	if len(methods) != 4 || methods["web.set"] != nil {
		t.Fatal("Moonraker socket exposed an unrelated method")
	}
	for _, tc := range []struct {
		method  string
		params  json.RawMessage
		enabled bool
	}{
		{"timelapse.get", nil, false},
		{"timelapse.set", json.RawMessage(`{"enabled":true}`), true},
	} {
		response, err := methods[tc.method](context.Background(), tc.params)
		if err != nil || response.(map[string]bool)["enabled"] != tc.enabled {
			t.Fatalf("%s: got %v, %v", tc.method, response, err)
		}
	}
	for _, action := range []string{"enable", "disable", "", "reboot"} {
		called = false
		_, err := methods["service.set"](context.Background(),
			json.RawMessage(`{"id":"k2-klipper","action":"`+action+`"}`))
		if err == nil || called {
			t.Fatalf("action %q was not rejected", action)
		}
	}
	for _, action := range []string{"start", "stop", "restart"} {
		called = false
		_, err := methods["service.set"](context.Background(),
			json.RawMessage(`{"id":"k2-klipper","action":"`+action+`"}`))
		if err != nil || !called {
			t.Fatalf("action %q was not forwarded", action)
		}
	}
	called = false
	_, err := methods["service.set"](context.Background(),
		json.RawMessage(`{"id":"k2-camera","action":"restart"}`))
	if err == nil || called {
		t.Fatal("unapproved service was forwarded")
	}
}

func TestMoonrakerPrintWatchUsesLocalSocket(t *testing.T) {
	dir := t.TempDir()
	p := platform{runtime: dir, etc: dir, printWatchSocket: filepath.Join(dir, "watch.sock")}
	listener, err := net.Listen("unix", p.printWatchSocket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, listener, map[string]method{
			"print_watch.get": func(_ context.Context, params json.RawMessage) (any, *control.APIError) {
				if string(params) != `{"feature":"failed_print"}` {
					t.Errorf("unexpected read arguments: %s", params)
				}
				return map[string]bool{"available": true, "enabled": true}, nil
			},
			"print_watch.set": func(_ context.Context, params json.RawMessage) (any, *control.APIError) {
				if string(params) != `{"feature":"failed_print","enabled":false}` {
					t.Errorf("unexpected write arguments: %s", params)
				}
				return map[string]bool{"available": true, "enabled": false}, nil
			},
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	methods := p.moonrakerServiceMethods(nil, []string{"k2-print-watch"})
	for _, tc := range []struct {
		method  string
		params  json.RawMessage
		enabled bool
	}{
		{"print_watch.get", json.RawMessage(`{"feature":"failed_print"}`), true},
		{"print_watch.set", json.RawMessage(`{"feature":"failed_print","enabled":false}`), false},
	} {
		result, apiErr := methods[tc.method](t.Context(), tc.params)
		if apiErr != nil {
			t.Fatal(apiErr)
		}
		var state map[string]bool
		if err := json.Unmarshal(result.(json.RawMessage), &state); err != nil {
			t.Fatal(err)
		}
		if !state["available"] || state["enabled"] != tc.enabled {
			t.Fatalf("%s: unexpected state %v", tc.method, state)
		}
	}
}
