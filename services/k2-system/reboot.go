package main

import (
	"context"
	"net/http"
)

func (p *platform) rebootMethod(reboot func(context.Context) error) method {
	return p.powerMethod("reboot", func(ctx context.Context, _ string) error { return reboot(ctx) })
}

func (p *platform) powerMethod(action string, run func(context.Context, string) error) method {
	title, gerund := "Reboot", "rebooting"
	if action == "shutdown" {
		title, gerund = "Shutdown", "shutting down"
	}
	return p.changeMethod(p.outsidePackageUpdate(params(func(ctx context.Context, input struct {
		Confirm bool
		Action  string
	}) (any, error) {
		if (action == "reboot" && input.Action != "") || (action == "shutdown" && input.Action != "" && input.Action != "poweroff" && input.Action != "halt") {
			return nil, operationError{"invalid_params", "Choose poweroff or halt for shutdown."}
		}
		if input.Action == "" {
			input.Action = "poweroff"
		}
		if !input.Confirm {
			return nil, operationError{"invalid_params", "Confirm the " + action + " to continue."}
		}
		if err := p.preparePowerAction(ctx, title, gerund); err != nil {
			return nil, err
		}
		if err := run(ctx, input.Action); err != nil {
			return nil, operationError{action + "_failed", title + " failed. Try again."}
		}
		return map[string]bool{"accepted": true}, nil
	})))
}

func powerBlockReason(s printerStatus, gerund string) string {
	v := s.Status
	switch {
	case v.PrintStats.State == "printing":
		return "Finish or cancel the print before " + gerund + "."
	case v.PrintStats.State == "paused":
		return "Finish or cancel the paused print before " + gerund + "."
	case v.Motor.Homing:
		return "Wait for homing to finish before " + gerund + "."
	case v.CFS.Pending || v.CFS.Activity.Action == "load" || v.CFS.Activity.Action == "unload":
		return "Wait for the filament change to finish before " + gerund + "."
	case v.Idle.State == "Printing":
		return "Wait for the current operation to finish before " + gerund + "."
	}
	return ""
}

func (p *platform) preparePowerAction(ctx context.Context, title, gerund string) error {
	status, err := p.printer(ctx)
	if err != nil {
		return nil
	}
	if reason := powerBlockReason(status, gerund); reason != "" {
		return operationError{"printer_busy", reason}
	}
	if !klipperReady(status) || !status.Status.Config.Pending {
		return nil
	}
	var reply string
	if err = p.moon(ctx, http.MethodPost, "/printer/gcode/script?script=SAVE_CONFIG%20RESTART%3D0", &reply); err != nil || reply != "ok" {
		return operationError{"config_save_failed", "Could not save pending settings. " + title + " was stopped to preserve your calibration. Check the printer console and try again."}
	}
	status, err = p.printer(ctx)
	if err != nil {
		return nil
	}
	if reason := powerBlockReason(status, gerund); reason != "" {
		return operationError{"printer_busy", reason}
	}
	if status.Status.Config.Pending {
		return operationError{"config_save_failed", "Settings are still unsaved. Check the printer console before " + gerund + "."}
	}
	return nil
}
