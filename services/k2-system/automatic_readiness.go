package main

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

// Use existing Klipper ownership telemetry, not the UI's selected-file state.
// Older Klipper releases lack filament_prompt; their preflight cannot wait for
// that prompt. The rest of the fields are also exposed by Stable 5.6.0.
const automaticOwnershipObjects = `,"virtual_sdcard":["is_active"],"pause_resume":["is_paused"],"box":["operation","data_ready","filament_prompt"],"box_api":["active_request_id","backend_ready"],"print_watch":["print_active","startup_retry_pending","pause_requested","failed_prompt_active","no_extrusion_prompt_active","no_extrusion_parking"]`

const automaticPrinterQuery = "/printer/objects/query?webhooks&print_stats&idle_timeout&motor_control=motor_ready,is_homing&configfile=save_config_pending&k2_cfs&virtual_sdcard=is_active&pause_resume=is_paused&box=operation,data_ready,filament_prompt&box_api=active_request_id,backend_ready&print_watch=print_active,startup_retry_pending,pause_requested,failed_prompt_active,no_extrusion_prompt_active,no_extrusion_parking"

func automaticPackageIdle(s printerStatus) bool {
	v := s.Status
	if !klipperReady(s) || updateBlockReason(s, false) != "" || !v.Motor.Ready ||
		(v.PrintStats.State != "standby" && v.PrintStats.State != "complete" && v.PrintStats.State != "cancelled") ||
		(v.Idle.State != "Idle" && v.Idle.State != "Ready") ||
		v.VirtualSD.Active == nil || *v.VirtualSD.Active || v.PauseResume.Paused == nil || *v.PauseResume.Paused ||
		v.Box.DataReady == nil || !*v.Box.DataReady || v.BoxAPI.BackendReady == nil || !*v.BoxAPI.BackendReady ||
		v.Box.Prompt.Kind != "" || v.Box.Operation.State == "running" || v.Box.Operation.State == "waiting" || v.BoxAPI.Active != "" ||
		v.PrintWatch.PrintActive == nil || *v.PrintWatch.PrintActive || v.PrintWatch.StartupRetryPending || v.PrintWatch.PauseRequested ||
		v.PrintWatch.FailedPromptActive || v.PrintWatch.NoExtrusionPrompt || v.PrintWatch.NoExtrusionParking || v.CFS.Activity.Action == "rfid_refresh" {
		return false
	}
	return true
}

// Confirmation must finish before an unattended package transaction changes
// the target rootfs. An ordinary downloaded firmware has no pending marker.
func (p *platform) automaticPackageReady(ctx context.Context) bool {
	if !p.automaticPackages() {
		return false
	}
	root, err := p.openFirmwarePreference()
	if err != nil {
		return false
	}
	defer root.Close()
	dir, err := bootfile.OpenDir(root, firmwareFolder)
	if err == nil {
		_, err = dir.Lstat("pending.json")
		dir.Close()
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	var status printerStatus
	return p.moon(ctx, http.MethodGet, automaticPrinterQuery, &status) == nil && automaticPackageIdle(status)
}
