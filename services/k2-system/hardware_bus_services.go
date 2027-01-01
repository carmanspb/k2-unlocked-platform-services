package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

const hardwareBusService = "k2-hardware-bus"
const klipperService = "k2-klipper"

// This is the same OpenRC service API used by Fluidd and Mainsail. When the
// hardware bus is installed, restart the owner and its sole client in order.
// A normal Klipper disconnect can terminate the daemon, so a standalone
// Klipper restart must not depend on a stale OpenRC started marker.
func (p *platform) hardwareBusInstalled() (bool, error) {
	s, err := os.Lstat(filepath.Join(p.etc, "init.d", hardwareBusService))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	owner, ok := s.Sys().(*syscall.Stat_t)
	return s.Mode().IsRegular() && s.Mode().Perm()&0111 != 0 && s.Mode().Perm()&0022 == 0 && ok &&
		owner.Uid == uint32(os.Geteuid()), nil
}

// Assembly owns /etc/conf.d/k2-system, which may predate Hardware Bus
// on an independently updated installation. Extend only the existing
// Klipper service scope when the exact installed native service is present;
// never scan for or expose arbitrary OpenRC services.
func (p *platform) moonrakerServiceNames(configured []string) ([]string, error) {
	if !slices.Contains(configured, klipperService) || slices.Contains(configured, hardwareBusService) {
		return configured, nil
	}
	installed, err := p.hardwareBusInstalled()
	if err != nil {
		return nil, err
	}
	if installed {
		return append(configured, hardwareBusService), nil
	}
	return configured, nil
}

func serviceRunning(id string) (bool, error) {
	_, err := os.Stat(filepath.Join("/run/openrc/started", id))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Do not interrupt printing, homing or filament activity. Existing printer
// status is the authority; absent/unknown status is not evidence of idle.
func (p *platform) hardwareBusIdle(ctx context.Context) error {
	// Query the current printer state explicitly, including whether a job is
	// still active and whether motion is settled. A known terminal shutdown
	// is a valid recovery entry point, not a requirement to first get Ready.
	var r struct {
		Status struct {
			Webhooks   struct{ State string }
			PrintStats struct{ State string } `json:"print_stats"`
			Idle       struct{ State string } `json:"idle_timeout"`
			Motor      struct {
				Homing *bool `json:"is_homing"`
			} `json:"motor_control"`
			VirtualSD struct {
				Active *bool `json:"is_active"`
			} `json:"virtual_sdcard"`
			PauseResume struct {
				Paused *bool `json:"is_paused"`
			} `json:"pause_resume"`
			Toolhead struct {
				PrintTime          *float64 `json:"print_time"`
				EstimatedPrintTime *float64 `json:"estimated_print_time"`
			}
			Box struct {
				Operation json.RawMessage            `json:"operation"`
				Prompt    map[string]json.RawMessage `json:"filament_prompt"`
			}
			BoxAPI struct {
				Active       json.RawMessage `json:"active_request_id"`
				BackendReady *bool           `json:"backend_ready"`
			} `json:"box_api"`
		}
	}
	path := "/printer/objects/query?webhooks&print_stats&idle_timeout&motor_control=is_homing&virtual_sdcard=is_active&pause_resume=is_paused&toolhead=print_time,estimated_print_time&box=operation,filament_prompt&box_api=active_request_id,backend_ready"
	if err := p.moon(ctx, "GET", path, &r); err != nil {
		return operationError{"printer_busy", "Can't verify that the printer is idle. Try again."}
	}
	s := r.Status
	if s.Webhooks.State != "ready" && s.Webhooks.State != "shutdown" && s.Webhooks.State != "error" {
		return operationError{"printer_busy", "Can't verify the printer state. Try again."}
	}
	switch s.PrintStats.State {
	case "standby", "complete", "cancelled", "error":
	default:
		return operationError{"printer_busy", "Finish or cancel the print."}
	}
	if s.VirtualSD.Active == nil || *s.VirtualSD.Active || s.PauseResume.Paused == nil || *s.PauseResume.Paused {
		return operationError{"printer_busy", "Finish or cancel the print."}
	}
	if s.Motor.Homing == nil || *s.Motor.Homing || s.Toolhead.PrintTime == nil || s.Toolhead.EstimatedPrintTime == nil ||
		*s.Toolhead.PrintTime > *s.Toolhead.EstimatedPrintTime || (s.Idle.State != "Idle" && s.Idle.State != "Ready") {
		return operationError{"printer_busy", "Wait for motion to finish."}
	}
	// Klipper publishes a null operation/request when idle, and an empty
	// prompt object when there is no attendance. A failed operation is
	// terminal; running/waiting/unknown operation states are not. Backend
	// readiness may be false during a genuine fault that needs restart.
	var operation struct{ State string }
	if len(s.Box.Operation) == 0 || json.Unmarshal(s.Box.Operation, &operation) != nil ||
		(string(s.Box.Operation) != "null" && operation.State != "failed") ||
		s.Box.Prompt == nil || len(s.Box.Prompt) != 0 ||
		len(s.BoxAPI.Active) == 0 || string(s.BoxAPI.Active) != "null" || s.BoxAPI.BackendReady == nil {
		return operationError{"printer_busy", "Wait for the filament change to finish."}
	}
	return nil
}

// The state check and sequence run under the existing service.set change
// lock. Native startup independently validates actual wire ownership and
// journal; this code never clears a dirty journal or forces a service result.
func pairedServiceAction(id, action string, klipperRunning bool,
	guard func() error, command func(string, string) error) error {
	if action != "start" && action != "stop" && action != "restart" {
		return operationError{"invalid_params", "Choose start, stop, or restart."}
	}
	if action == "start" && klipperRunning {
		// Do not restart or attach a new UART owner underneath a live client.
		if id == hardwareBusService {
			return operationError{"printer_busy", "Restart Hardware Bus and Klipper together instead."}
		}
		return nil
	}
	if klipperRunning {
		if err := guard(); err != nil {
			return err
		}
		if err := command(klipperService, "stop"); err != nil {
			return err
		}
	}
	// Clear a stale started marker by a normal OpenRC stop, never by deleting
	// the service's own state. This also handles the daemon exiting on the
	// preceding Klipper owner disconnect.
	if action != "start" || id == klipperService {
		if err := command(hardwareBusService, "stop"); err != nil {
			return err
		}
	}
	if action == "stop" {
		return nil
	}
	if err := command(hardwareBusService, "start"); err != nil {
		return err
	}
	if id == klipperService || klipperRunning {
		return command(klipperService, "start")
	}
	return nil
}

func (p *platform) pairedService(ctx context.Context, id, action string) error {
	running, err := serviceRunning(klipperService)
	if err != nil {
		return err
	}
	return pairedServiceAction(id, action, running,
		func() error { return p.hardwareBusIdle(ctx) },
		func(id, action string) error {
			_, err := checkedCommand(ctx, "rc-service", id, action)
			return err
		})
}

// Use this for the existing hardware settings transaction too, after its
// current idle/configuration validation. Older firmware retains its original
// OpenRC Klipper-only restart when no native service is installed.
func (p *platform) restartKlipperServices(ctx context.Context) error {
	installed, err := p.hardwareBusInstalled()
	if err != nil {
		return err
	}
	if installed {
		return p.pairedService(ctx, klipperService, "restart")
	}
	_, err = checkedCommand(ctx, "rc-service", klipperService, "restart")
	return err
}
