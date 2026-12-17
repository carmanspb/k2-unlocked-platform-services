package main

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

func TestLocalControlsWithoutMoonraker(t *testing.T) {
	dir := t.TempDir()
	s := newService(config{PrintModelPath: filepath.Join(dir, "failed-print"), PrintResultURL: "http://localhost/result"})
	s.configPath = filepath.Join(dir, "settings.cfg")
	seed, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.configPath, seed, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "control.sock")
	listener, err := listenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0660 {
		t.Fatalf("unexpected socket permissions: %v, %v", info, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.serveControl(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("control socket after shutdown: %v", err)
		}
	})

	call := func(method, args string) control.Response {
		t.Helper()
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		req := control.Request{Version: 1, Method: method, Params: json.RawMessage(args)}
		if err := json.NewEncoder(conn).Encode(req); err != nil {
			t.Fatal(err)
		}
		var reply control.Response
		if err := json.NewDecoder(conn).Decode(&reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	expect := func(reply control.Response, feature string, available, enabled bool) {
		t.Helper()
		state, ok := reply.Result.(map[string]any)
		if reply.Error != nil || !ok || state["feature"] != feature ||
			state["available"] != available || state["enabled"] != enabled {
			t.Fatalf("unexpected %s response: %+v", feature, reply)
		}
	}
	expect(call("print_watch.get", `{"feature":"bed_debris"}`), "bed_debris", true, false)
	expect(call("print_watch.set", `{"feature":"bed_debris","enabled":true}`), "bed_debris", true, true)
	expect(call("print_watch.get", `{"feature":"bed_debris"}`), "bed_debris", true, true)
	expect(call("print_watch.get", `{"feature":"failed_print"}`), "failed_print", false, false)
	for _, ext := range []string{".param", ".bin"} {
		if err := os.WriteFile(s.config.PrintModelPath+ext, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	expect(call("print_watch.set", `{"feature":"failed_print","enabled":true}`), "failed_print", true, true)
	cfg, err := readConfig(s.configPath)
	if err != nil || !cfg.Enabled || !cfg.PrintEnabled {
		t.Fatalf("feature switches did not persist: %v, %v, %v", cfg.Enabled, cfg.PrintEnabled, err)
	}
	if reply := call("print_watch.set", `{"feature":"bed_debris"}`); reply.Error == nil || reply.Error.Code != "invalid_request" {
		t.Fatalf("unexpected malformed request response: %+v", reply)
	}
}
