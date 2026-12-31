package main

import (
	"context"
	"net/http"
)

// Ignore pending saves only during preflight. The worker still requires a
// clean configuration before stopping services or installing packages.
func updateBlockReason(s printerStatus, firmware bool) string {
	v := s.Status
	activity := "updating"
	if firmware {
		activity = "upgrading"
	}
	switch {
	case firmware && !klipperReady(s):
		return "Wait for Klipper to become ready before " + activity + "."
	case v.PrintStats.State == "printing":
		return "Wait for the print to finish before " + activity + "."
	case v.PrintStats.State == "paused":
		return "Finish or cancel the paused print before " + activity + "."
	case v.PrintStats.State == "error":
		return "Clear the print error before " + activity + "."
	case v.Motor.Homing:
		return "Wait for homing to finish before " + activity + "."
	case firmware && !v.Motor.Ready:
		return "Wait for the printer motors to become ready before " + activity + "."
	case v.CFS.Pending || v.CFS.Activity.Action == "load" || v.CFS.Activity.Action == "unload":
		return "Wait for the filament change to finish before " + activity + "."
	}
	s.Status.Config.Pending = false
	if (firmware && !updateIdle(s)) || (!firmware && v.Idle.State == "Printing") {
		return "Wait for the printer to finish its current operation before " + activity + "."
	}
	return ""
}

func (p *platform) prepareUpdate(ctx context.Context, firmware bool) (printerStatus, error) {
	operation := "update"
	if firmware {
		operation = "upgrade"
	}
	status, err := p.queryPrinter(ctx, firmware)
	if err != nil && !firmware {
		return status, nil
	}
	if err != nil {
		return status, operationError{"printer_unavailable", "Could not read printer status. Check the printer connection and try again."}
	}
	if reason := updateBlockReason(status, firmware); reason != "" {
		return status, operationError{"printer_busy", reason}
	}
	if !klipperReady(status) || !status.Status.Config.Pending {
		return status, nil
	}
	var reply string
	err = p.moon(ctx, http.MethodPost, "/printer/gcode/script?script=SAVE_CONFIG%20RESTART%3D0", &reply)
	if err != nil || reply != "ok" {
		return status, operationError{"config_save_failed", "Could not save pending settings. The " + operation + " was stopped to preserve your calibration. Check the printer console and try again."}
	}
	status, err = p.queryPrinter(ctx, firmware)
	if err != nil && !firmware {
		return status, nil
	}
	if err != nil {
		return status, operationError{"config_save_failed", "Could not verify that settings were saved. The " + operation + " was stopped. Check the printer connection and try again."}
	}
	if status.Status.Config.Pending {
		return status, operationError{"config_save_failed", "Settings are still unsaved. The " + operation + " was stopped to preserve your calibration. Check the printer console and try again."}
	}
	if reason := updateBlockReason(status, firmware); reason != "" {
		return status, operationError{"printer_busy", reason}
	}
	return status, nil
}
