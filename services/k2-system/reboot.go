package main

import (
	"context"
	"net/http"
)

func (p *platform) rebootMethod(reboot func(context.Context) error) method {
	return p.changeMethod(p.outsidePackageUpdate(params(func(ctx context.Context, input struct{ Confirm bool }) (any, error) {
		if !input.Confirm {
			return nil, operationError{"invalid_params", "Confirm the reboot to continue."}
		}
		if err := p.prepareReboot(ctx); err != nil {
			return nil, err
		}
		if err := reboot(ctx); err != nil {
			return nil, operationError{"reboot_failed", "Reboot failed. Try again."}
		}
		return map[string]bool{"accepted": true}, nil
	})))
}

func rebootBlockReason(s printerStatus) string {
	v := s.Status
	switch {
	case v.PrintStats.State == "printing":
		return "Finish or cancel the print before rebooting."
	case v.PrintStats.State == "paused":
		return "Finish or cancel the paused print before rebooting."
	case v.Motor.Homing:
		return "Wait for homing to finish before rebooting."
	case v.CFS.Pending || v.CFS.Activity.Action == "load" || v.CFS.Activity.Action == "unload":
		return "Wait for the filament change to finish before rebooting."
	case v.Idle.State == "Printing":
		return "Wait for the current operation to finish before rebooting."
	}
	return ""
}

func (p *platform) prepareReboot(ctx context.Context) error {
	status, err := p.printer(ctx)
	if err != nil {
		return nil
	}
	if reason := rebootBlockReason(status); reason != "" {
		return operationError{"printer_busy", reason}
	}
	if !klipperReady(status) || !status.Status.Config.Pending {
		return nil
	}
	var reply string
	if err = p.moon(ctx, http.MethodPost, "/printer/gcode/script?script=SAVE_CONFIG%20RESTART%3D0", &reply); err != nil || reply != "ok" {
		return operationError{"config_save_failed", "Could not save pending settings. Reboot was stopped to preserve your calibration. Check the printer console and try again."}
	}
	status, err = p.printer(ctx)
	if err != nil {
		return nil
	}
	if reason := rebootBlockReason(status); reason != "" {
		return operationError{"printer_busy", reason}
	}
	if status.Status.Config.Pending {
		return operationError{"config_save_failed", "Settings are still unsaved. Check the printer console before rebooting."}
	}
	return nil
}
