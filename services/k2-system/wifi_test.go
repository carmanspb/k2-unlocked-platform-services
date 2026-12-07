package main

import (
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
)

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
