package main

import (
	"encoding/json"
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
