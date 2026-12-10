package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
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
	for _, test := range []struct{ ssid, password, message string }{
		{"", "password", "Check the network name and password, then try again."},
		{"name", "short", "Check the network name and password, then try again."},
		{"name", "password\n", "The password contains an unsupported character."},
	} {
		if _, _, err := wifiCredentials(test.ssid, test.password); err == nil || err.Error() != test.message {
			t.Fatalf("wifiCredentials(%q) error = %v, want %q", test.ssid, err, test.message)
		}
	}
}

func TestWiFiConnectMessagesKeepCodesAndScope(t *testing.T) {
	for _, test := range []struct{ code, message, want string }{
		{"busy", "another platform change is in progress", "Another change is in progress. Try again in a few seconds."},
		{"invalid_params", "Some required settings are missing or invalid. Check them and try again.", "Could not start the connection. Try again."},
		{"invalid_params", "The password contains an unsupported character.", "The password contains an unsupported character."},
		{"operation_failed", "the local operation failed", "Connection failed. Try again."},
		{"not_connected", "Could not connect to this network. Try again.", "Could not connect to this network. Try again."},
		{"rollback_failed", "Wi-Fi settings could not be restored. Restart the printer before trying again.", "Wi-Fi settings could not be restored. Restart the printer before trying again."},
	} {
		t.Run(test.code+"/"+test.message, func(t *testing.T) {
			run := func(context.Context, json.RawMessage) (any, *control.APIError) {
				return nil, apiError(test.code, test.message)
			}
			_, got := wifiConnectMessages(run)(t.Context(), nil)
			if got.Code != test.code || got.Message != test.want {
				t.Fatalf("Wi-Fi error = %+v, want %s: %s", got, test.code, test.want)
			}
			_, shared := run(t.Context(), nil)
			if shared.Message != test.message {
				t.Fatalf("shared method error was changed: %+v", shared)
			}
		})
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
		_, _ = w.Write([]byte(`{"result":{"status":{"webhooks":{"state":"ready"},"print_stats":{"state":"standby"},"idle_timeout":{"state":"Ready"},"k2_motor_bus":{},"motor_control":{"motor_ready":false},"configfile":{"settings":{"box":{"retract_length":40}}}}}}`))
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

func TestHardwareReadinessDoesNotDependOnMotorInitialization(t *testing.T) {
	var status printerStatus
	status.Status.Webhooks.State = "ready"
	status.Status.PrintStats.State = "standby"
	status.Status.Idle.State = "Ready"
	status.Status.Config.Settings = map[string]map[string]json.RawMessage{
		"box": {"retract_length": json.RawMessage("40")},
	}
	if !idle(status) || !verifyOverlay(status, "dxc2", true) {
		t.Fatal("idle hardware change was blocked without a motor signal")
	}
	status.Status.Webhooks.State = "shutdown"
	if idle(status) || verifyOverlay(status, "dxc2", true) {
		t.Fatal("hardware change was allowed before Klipper was ready")
	}
}

func TestOperationalLoggingKeepsCredentialsPrivate(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	const secret = "synthetic-secret-should-not-be-logged"
	methods := map[string]method{
		"wifi.connect": wifiConnectMessages(func(_ context.Context, _ json.RawMessage) (any, *control.APIError) {
			return apiResult(nil, operationFailure{"wifi.connect: verify saved private profile", fmt.Errorf("%s: %w", secret, bootfile.ErrPrivateFile)})
		}),
	}
	server, client := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); handle(server, methods) }()
	_, err := client.Write([]byte(fmt.Sprintf(`{"version":1,"method":"wifi.connect","params":{"ssid":%q,"password":%q}}`+"\n", secret, secret)))
	if err != nil {
		t.Fatal(err)
	}
	var reply control.Response
	err = json.NewDecoder(client).Decode(&reply)
	client.Close()
	<-done
	if err != nil || reply.Error == nil || reply.Error.Code != "operation_failed" || reply.Error.Message != "Connection failed. Try again." {
		t.Fatalf("unexpected response: %+v, %v", reply, err)
	}
	if strings.Contains(logs.String(), secret) {
		t.Fatal("credentials leaked into operational log")
	}
	for _, expected := range []string{"wifi.connect: verify saved private profile", "private file ownership or permissions rejected", "API method wifi.connect failed: operation_failed"} {
		if !strings.Contains(logs.String(), expected) {
			t.Fatalf("missing diagnostic %q in %q", expected, logs.String())
		}
	}
}
