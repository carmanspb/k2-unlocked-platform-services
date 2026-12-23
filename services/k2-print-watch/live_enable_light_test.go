package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
)

func TestLiveEnableRestoresChamberLight(t *testing.T) {
	for _, value := range []string{"0", "0.3"} {
		t.Run(value, func(t *testing.T) {
			s, _ := alertPrintService(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"result":{"accepted":true}}`)) })
			s.printEnabled = false
			s.setPrintEligible(true)
			s.config.MoonrakerSocket = filepath.Join(t.TempDir(), "moon.sock")
			listener, err := net.Listen("unix", s.config.MoonrakerSocket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			seen := make(chan []string, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				client := moonraker.New(conn)
				request, err := client.Read()
				if err != nil {
					return
				}
				methods := []string{request.Method}
				_ = client.Write(map[string]any{"id": request.ID, "result": json.RawMessage(`{"status":{"output_pin chamber_led":{"value":` + value + `}}}`)})
				if value == "0" {
					request, err = client.Read()
					if err != nil {
						return
					}
					methods = append(methods, request.Method+":"+string(request.Params))
					_ = client.Write(map[string]any{"id": request.ID, "result": "ok"})
				}
				seen <- methods
			}()
			reply := s.handleControl(context.Background(), []byte(`{"version":1,"method":"print_watch.set","params":{"feature":"failed_print","enabled":true}}`))
			if reply.Error != nil {
				t.Fatal(reply.Error)
			}
			select {
			case methods := <-seen:
				if methods[0] != "printer.objects.query" {
					t.Fatal(methods)
				}
				if value == "0" && (len(methods) != 2 || methods[1] != `printer.gcode.script:{"script":"SET_PIN PIN=chamber_led VALUE=1"}`) {
					t.Fatal(methods)
				}
				if value != "0" && len(methods) != 1 {
					t.Fatal("changed an already lit chamber")
				}
			case <-time.After(time.Second):
				t.Fatal("live enable did not reconcile chamber lighting")
			}
			if !s.status().FailedPrint.Monitoring {
				t.Fatal("monitoring did not start after lighting")
			}
		})
	}
}

func TestLiveEnableReportsUnavailableLightControl(t *testing.T) {
	s := loadingPrintService(t)
	s.printEnabled = false
	s.setPrintEligible(true)
	s.config.MoonrakerSocket = filepath.Join(t.TempDir(), "missing.sock")
	if err := s.setPrintEnabled(context.Background(), true); err == nil {
		t.Fatal("enabled camera monitoring without checking the light")
	}
	if s.status().FailedPrint.Monitoring {
		t.Fatal("started a runner after lighting failed")
	}
}
