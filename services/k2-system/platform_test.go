package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

func TestHardwareOverlayRoundTrip(t *testing.T) {
	before := []byte("[include cartographer.cfg]\r\n[cartographer scan]\r\nvalue: 2\r\n[other]\r\nkeep: 1\r\n")
	disabled := renderOverlay(before, "cartographer", false)
	if enabled, err := overlayState(disabled, "cartographer"); err != nil || enabled {
		t.Fatalf("disabled overlay returned %v, %v", enabled, err)
	}
	if !bytes.Contains(disabled, []byte(disabledScanner+"value: 2\r\n")) ||
		!bytes.Contains(disabled, []byte("[other]\r\nkeep: 1")) {
		t.Fatalf("unexpected overlay edit: %q", disabled)
	}
	if got := renderOverlay(disabled, "cartographer", true); !bytes.Equal(got, before) {
		t.Fatalf("overlay failed to round trip: %q", got)
	}
}

func TestWiFiCredentials(t *testing.T) {
	ssid, credential, err := wifiCredentials("IEEE", "password")
	if err != nil || ssid != "49454545" || credential != "psk f42c6fc52df0ebef9ebb4b90b38a5f902e83fe1b135a70e23aed762e9710a12e" {
		t.Fatalf("WPA test vector did not match: %v", err)
	}
	if _, _, err := wifiCredentials("name", "password\n"); err == nil {
		t.Fatal("accepted an invalid WPA passphrase")
	}
}

func TestUSBGuard(t *testing.T) {
	var p platform
	if _, err := p.usbFormat(context.Background(), struct {
		ID      string
		Confirm bool
	}{}); err == nil {
		t.Fatal("accepted an unconfirmed USB format")
	}
	if _, err := p.exportSource(context.Background(), "logs", "../shadow"); err == nil {
		t.Fatal("accepted a traversing export path")
	}
	if got := devID(0x100302); got != "3:258" {
		t.Fatalf("device number = %q", got)
	}
}

func TestProtocolRejectsRequests(t *testing.T) {
	for _, item := range []struct{ request, code string }{
		{"{bad}\n", "invalid_request"},
		{"{\"version\":2,\"method\":\"sample\"}\n", "unsupported_version"},
		{"{\"version\":1,\"method\":\"sample\"}\n", "method_not_found"},
		{strings.Repeat("x", control.RequestLimit+1) + "\n", "invalid_request"},
	} {
		server, client := net.Pipe()
		go handle(server, nil)
		go func() { _, _ = client.Write([]byte(item.request)) }()
		var reply control.Response
		err := json.NewDecoder(client).Decode(&reply)
		_ = client.Close()
		if err != nil || reply.Error == nil || reply.Error.Code != item.code {
			t.Fatalf("expected %s, got %+v, %v", item.code, reply, err)
		}
	}
}

func TestMoonrakerIdle(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/printer/objects/query" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"result":{"status":{"webhooks":{"state":"ready"},"print_stats":{"state":"standby"},"idle_timeout":{"state":"Ready"},"configfile":{"settings":{"box":{"retract_length":40}}}}}}`))
	}))
	server.Start()
	defer server.Close()
	p := platform{moonraker: server.URL}
	status, err := p.printer(context.Background())
	if err != nil || !idle(status) || !verifyOverlay(status, "dxc2", true) {
		t.Fatalf("unexpected Moonraker status: %v", err)
	}
	status.Status.PrintStats.State = "printing"
	if idle(status) {
		t.Fatal("printing returned idle")
	}
}
