package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestWiFiAssociationErrors(t *testing.T) {
	const prefix = "<3>CTRL-EVENT-SSID-TEMP-DISABLED "
	for _, test := range []struct {
		name, attach, status, event, code, message string
	}{
		{"suspected password mismatch", "OK", "wpa_state=SCANNING",
			prefix + `id=7 ssid="Demo" auth_failures=1 duration=10 reason=WRONG_KEY`,
			"wrong_password", "Check the Wi-Fi password and try again."},
		{"another network", "OK", "wpa_state=SCANNING",
			prefix + `id=70 ssid="Demo" auth_failures=1 duration=10 reason=WRONG_KEY`,
			"not_connected", "Could not connect to this network. Try again."},
		{"other failure", "OK", "wpa_state=SCANNING",
			prefix + `id=7 ssid="reason=WRONG_KEY" auth_failures=1 duration=10 reason=CONN_FAILED`,
			"not_connected", "Could not connect to this network. Try again."},
		{"no monitor", "FAIL", "wpa_state=SCANNING", "",
			"not_connected", "Could not connect to this network. Try again."},
		{"association succeeds", "OK", "wpa_state=COMPLETED\nid=7", "", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "wpa.sock")
			listener, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- serveAssociationTest(listener, test.attach, test.status, test.event)
			}()
			p := platform{runtime: dir, wpaSocket: path}
			w, close, err := p.connectSupplicant()
			if err != nil {
				t.Fatal(err)
			}
			defer close()
			monitor, stop := p.monitorSupplicant(t.Context())
			defer stop()
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			_, response := apiResult(nil, w.waitForAssociation(ctx, monitor, "7"))
			if test.code == "" {
				if response != nil {
					t.Fatalf("unexpected API error: %+v", response)
				}
			} else if response == nil || response.Code != test.code || response.Message != test.message {
				t.Fatalf("got API error %+v, want %s: %s", response, test.code, test.message)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func serveAssociationTest(listener *net.UnixConn, attach, status, event string) error {
	var request [64]byte
	n, monitor, err := listener.ReadFromUnix(request[:])
	if err != nil {
		return err
	}
	if string(request[:n]) != "ATTACH" {
		return fmt.Errorf("monitor sent %q, want ATTACH", request[:n])
	}
	if _, err := listener.WriteToUnix([]byte(attach), monitor); err != nil {
		return err
	}
	n, client, err := listener.ReadFromUnix(request[:])
	if err != nil {
		return err
	}
	if string(request[:n]) != "STATUS" || client.Name == monitor.Name {
		return fmt.Errorf("expected STATUS on a separate socket, got %q", request[:n])
	}
	if event != "" {
		if _, err := listener.WriteToUnix([]byte(event), monitor); err != nil {
			return err
		}
	}
	_, err = listener.WriteToUnix([]byte(status), client)
	return err
}

func TestWiFiStatusIncludesSignalWhenAvailable(t *testing.T) {
	rssi := -53
	for _, test := range []struct {
		name, response string
		want           *int
	}{
		{"reported", "RSSI=-53\nLINKSPEED=72\n", &rssi},
		{"unavailable", "FAIL\n", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "wpa.sock")
			listener, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				responses := map[string]string{"STATUS": "wpa_state=COMPLETED\nssid=Demo\n", "SIGNAL_POLL": test.response}
				for range responses {
					var request [64]byte
					n, remote, err := listener.ReadFromUnix(request[:])
					if err == nil {
						_, err = listener.WriteToUnix([]byte(responses[string(request[:n])]), remote)
					}
					if err != nil {
						done <- err
						return
					}
				}
				done <- nil
			}()
			p := platform{runtime: dir, wpaSocket: path, wifi: "lo"}
			result, err := p.wifiStatus(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var status struct {
				State string `json:"state"`
				RSSI  *int   `json:"rssi"`
			}
			if err := json.Unmarshal(data, &status); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if status.State != "COMPLETED" || (status.RSSI == nil) != (test.want == nil) ||
				(status.RSSI != nil && *status.RSSI != *test.want) {
				t.Fatalf("unexpected Wi-Fi status %s", data)
			}
		})
	}
}
