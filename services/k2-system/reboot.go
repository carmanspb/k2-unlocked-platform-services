package main

import "context"

func (p *platform) rebootMethod(reboot func(context.Context) error) method {
	return p.changeMethod(p.outsidePackageUpdate(params(func(ctx context.Context, input struct{ Confirm bool }) (any, error) {
		if !input.Confirm {
			return nil, operationError{"invalid_params", "Confirm the reboot to continue."}
		}
		status, err := p.printer(ctx)
		if err != nil {
			return nil, operationError{"printer_busy", "Can't read the printer status. Try again."}
		}
		if status.Status.Motor.Homing {
			return nil, operationError{"printer_busy", "Wait for homing to finish."}
		}
		if blocker := idleBlocker(status); blocker != "" {
			return nil, operationError{"printer_busy", blocker}
		}
		if p.activeHardwareDraft() != nil {
			return nil, operationError{"printer_busy", "Apply or discard your hardware changes."}
		}
		if err := reboot(ctx); err != nil {
			return nil, operationError{"reboot_failed", "Reboot failed. Try again."}
		}
		return map[string]bool{"accepted": true}, nil
	})))
}
