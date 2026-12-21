package main

import "context"

func (p *platform) rebootMethod(reboot func(context.Context) error) method {
	return p.changeMethod(p.outsidePackageUpdate(params(func(ctx context.Context, input struct{ Confirm bool }) (any, error) {
		if !input.Confirm {
			return nil, operationError{"invalid_params", "Confirm the system reboot and try again."}
		}
		status, err := p.printer(ctx)
		if err != nil || !idle(status) || status.Status.Motor.Homing || p.activeHardwareDraft() != nil {
			return nil, operationError{"printer_busy", "Wait until the printer is ready and idle before rebooting."}
		}
		if err := reboot(ctx); err != nil {
			return nil, operationError{"reboot_failed", "Could not reboot the system. Try again."}
		}
		return map[string]bool{"accepted": true}, nil
	})))
}
