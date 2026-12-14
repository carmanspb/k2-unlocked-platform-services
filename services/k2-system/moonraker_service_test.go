package main

import (
	"context"
	"encoding/json"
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
	}
	methods := moonrakerServiceMethods(backing, []string{"k2-klipper"})
	backing["service.set"] = serviceScope(backing["service.set"], []string{"k2-camera"})
	if len(methods) != 2 || methods["web.set"] != nil {
		t.Fatal("Moonraker socket exposed an unrelated method")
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
