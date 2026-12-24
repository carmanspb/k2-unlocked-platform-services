package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
	"log"
)

const chamberLight = "output_pin chamber_led"

func (a *agent) subscribeLight() error {
	objects := map[string][]string{
		chamberLight:  {"value"},
		motionObject:  {"sample"},
		"print_watch": {"print_active"},
		"print_stats": {"state", "info"},
	}
	return a.Write(map[string]any{
		"jsonrpc": "2.0", "id": "chamber-light-subscribe",
		"method": "printer.objects.subscribe",
		"params": map[string]any{"objects": objects},
	})
}

func (a *agent) updateLight(raw json.RawMessage) error {
	var status map[string]struct{ Value *float64 }
	if err := json.Unmarshal(raw, &status); err != nil {
		return nil
	}
	if value := status[chamberLight].Value; value != nil {
		a.light = value
		return a.restoreLight()
	}
	return nil
}

func (a *agent) restoreLight() error {
	if a.light == nil || *a.light != 0 || a.lightRestoreFor != nil {
		return nil
	}
	s := a.service
	s.mu.Lock()
	monitoring := s.active || s.printing != nil
	s.mu.Unlock()
	if !monitoring {
		return nil
	}
	log.Print("chamber light is off during Print Watch monitoring, restoring it")
	a.lightRestoreFor = a.light
	return a.Write(map[string]any{
		"jsonrpc": "2.0", "id": "chamber-light-on",
		"method": "printer.gcode.script",
		"params": map[string]string{"script": "SET_PIN PIN=chamber_led VALUE=1"},
	})
}

// Live feature controls use a separate IPC session so they cannot race the
// agent's single-reader subscription or wait for an unchanged LED notification.
func restorePrintLight(ctx context.Context, socket string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	client := moonraker.New(conn)
	raw, err := client.Request(1, "printer.objects.query", map[string]any{"objects": map[string][]string{chamberLight: {"value"}}})
	if err != nil {
		return err
	}
	var response struct {
		Status map[string]struct{ Value *float64 }
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return err
	}
	value := response.Status[chamberLight].Value
	if value == nil || *value != 0 {
		return nil
	}
	raw, err = client.Request(2, "printer.gcode.script", map[string]string{"script": "SET_PIN PIN=chamber_led VALUE=1"})
	if err != nil {
		return err
	}
	var result string
	if json.Unmarshal(raw, &result) != nil || result != "ok" {
		return errors.New("chamber light command was not accepted")
	}
	return nil
}
