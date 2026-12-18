package main

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
)

func TestChamberLightUpdates(t *testing.T) {
	for _, tc := range []struct {
		name        string
		bed, print  bool
		value       string
		wantRestore bool
	}{
		{"idle", false, false, "0", false},
		{"bed debris", true, false, "0", true},
		{"failed print", false, true, "0", true},
		{"K2 Plus on", false, true, "1", false},
		{"K2 Pro dimmed", false, true, "0.3", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, remote := net.Pipe()
			defer local.Close()
			defer remote.Close()
			deadline := time.Now().Add(time.Second)
			local.SetDeadline(deadline)
			remote.SetDeadline(deadline)
			s := newService(config{})
			s.active = tc.bed
			if tc.print {
				s.printing = &printSession{}
			}
			a := &agent{Client: moonraker.New(local), service: s}
			event := rpcMessage{Method: "notify_status_update",
				Params: json.RawMessage(`[{"output_pin chamber_led":{"value":` + tc.value + `}},1]`)}
			done := make(chan error, 1)
			go func() { done <- a.dispatch(config{}, event) }()
			if tc.wantRestore {
				got, err := moonraker.New(remote).Read()
				if err != nil {
					t.Fatal(err)
				}
				if got.Method != "printer.gcode.script" ||
					string(got.Params) != `{"script":"SET_PIN PIN=chamber_led VALUE=1"}` {
					t.Fatalf("unexpected restore request: %+v", got)
				}
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
