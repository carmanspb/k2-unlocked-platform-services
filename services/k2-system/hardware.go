package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const klipperDirectory = ".k2-unlocked/printer_data/config"
const overrides = "printer-overrides.cfg"
const disabledScanner = "# k2-touchscreen-disabled: "

var hardwareNames = map[string]bool{"dxc2": true, "cartographer": true, "micro-swiss-flowtech": true}
var klipperSection = regexp.MustCompile(`^[ \t]*\[([^\]]+)\]`)
var scannerSection = regexp.MustCompile(`^(mcu cartographer|cartographer( .+)?)$`)

func overlayInclude(name string) *regexp.Regexp {
	return regexp.MustCompile(`^([ \t]*)(#[ \t]*)?(\[include[ \t]+` + regexp.QuoteMeta(name) + `\.cfg\][ \t]*(?:[#;].*)?)$`)
}

func splitConfigLine(line string) (string, string) {
	content := strings.TrimRight(line, "\r\n")
	return content, line[len(content):]
}

func overlayState(source []byte, name string) (bool, error) {
	include := overlayInclude(name)
	found, enabled := 0, false
	for _, line := range strings.SplitAfter(string(source), "\n") {
		text, _ := splitConfigLine(line)
		match := include.FindStringSubmatch(text)
		if match != nil {
			found++
			enabled = match[2] == ""
		}
	}
	if found != 1 {
		return false, errors.New("expected one managed hardware include")
	}
	return enabled, nil
}

func renderOverlay(source []byte, name string, enabled bool) []byte {
	include := overlayInclude(name)
	var output strings.Builder
	inScanner := false
	for _, line := range strings.SplitAfter(string(source), "\n") {
		if name == "cartographer" {
			line = strings.TrimPrefix(line, disabledScanner)
		}
		text, ending := splitConfigLine(line)
		if s := klipperSection.FindStringSubmatch(text); s != nil {
			inScanner = scannerSection.MatchString(s[1])
		}
		if match := include.FindStringSubmatch(text); match != nil {
			output.WriteString(match[1])
			if !enabled {
				output.WriteString("# ")
			}
			output.WriteString(match[3] + ending)
			continue
		}
		trimmed := strings.TrimSpace(text)
		if name == "cartographer" && inScanner && !enabled && trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, ";") {
			output.WriteString(disabledScanner)
		}
		output.WriteString(line)
	}
	return []byte(output.String())
}

func overlaySource(root *os.Root, name string) ([]byte, bool, error) {
	if !hardwareNames[name] {
		return nil, false, operationError{"invalid_params", "Choose a supported hardware option."}
	}
	if _, err := bootfile.Read(root, name+".cfg", 1<<20, false); err != nil {
		return nil, false, operationError{"not_installed", "This hardware option is not installed on the printer."}
	}
	data, err := bootfile.Read(root, overrides, 1<<20, false)
	if err != nil {
		return nil, false, err
	}
	enabled, err := overlayState(data, name)
	return data, enabled, err
}

func (p *platform) configRoot() (*os.Root, error) {
	storage, err := udisk.Open(p.mount, p.device)
	if err != nil {
		return nil, err
	}
	defer storage.Close()
	return bootfile.OpenDir(storage, klipperDirectory)
}

func (p *platform) hardwareGet(_ context.Context, input struct{ ID string }) (any, error) {
	root, err := p.configRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	_, enabled, err := overlaySource(root, input.ID)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"enabled": enabled}
	if input.ID == "cartographer" {
		config, err := bootfile.Read(root, cartographerConfig, 1<<20, false)
		if err != nil {
			return nil, err
		}
		values, err := cartographerValues(config)
		if err != nil {
			return nil, err
		}
		for key, value := range values {
			result[key] = value
		}
	}
	return result, nil
}

func (p *platform) moon(ctx context.Context, method, path string, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.moonraker, "/")+path, nil)
	if err != nil {
		return err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Moonraker returned status %d", resp.StatusCode)
	}
	if result == nil {
		return nil
	}
	const limit = 2 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return errors.New("Moonraker response failed or exceeded its limit")
	}
	reply := struct {
		Result any `json:"result"`
	}{Result: result}
	return json.Unmarshal(raw, &reply)
}

type heaterStatus struct{ Target, Power *float64 }

func (h heaterStatus) off() bool {
	return h.Target != nil && h.Power != nil && *h.Target == 0 && *h.Power == 0
}

type printerStatus struct {
	Status struct {
		Extruder heaterStatus
		Bed      heaterStatus `json:"heater_bed"`
		Chamber  heaterStatus `json:"heater_generic chamber_heater"`
		Webhooks struct{ State string }
		Motor    struct {
			Ready  bool `json:"motor_ready"`
			Homing bool `json:"is_homing"`
		} `json:"motor_control"`
		PrintStats struct{ State string } `json:"print_stats"`
		Idle       struct{ State string } `json:"idle_timeout"`
		Config     struct {
			Settings map[string]map[string]json.RawMessage
			Pending  bool `json:"save_config_pending"`
		} `json:"configfile"`
		Filament struct {
			Detected *bool `json:"filament_detected"`
		} `json:"filament_switch_sensor filament_sensor"`
		Box struct {
			Operation struct{ State string }
			DataReady *bool                 `json:"data_ready"`
			Prompt    struct{ Kind string } `json:"filament_prompt"`
		}
		BoxAPI struct {
			Active       string `json:"active_request_id"`
			BackendReady *bool  `json:"backend_ready"`
		} `json:"box_api"`
		VirtualSD struct {
			Active *bool `json:"is_active"`
		} `json:"virtual_sdcard"`
		PauseResume struct {
			Paused *bool `json:"is_paused"`
		} `json:"pause_resume"`
		PrintWatch struct {
			PrintActive         *bool `json:"print_active"`
			StartupRetryPending bool  `json:"startup_retry_pending"`
			PauseRequested      bool  `json:"pause_requested"`
			FailedPromptActive  bool  `json:"failed_prompt_active"`
			NoExtrusionPrompt   bool  `json:"no_extrusion_prompt_active"`
			NoExtrusionParking  bool  `json:"no_extrusion_parking"`
		} `json:"print_watch"`
		CFS struct {
			Pending  bool                    `json:"change_pending"`
			Activity struct{ Action string } `json:"filament_activity"`
		} `json:"k2_cfs"`
	}
}

func (p *platform) printer(ctx context.Context) (printerStatus, error) {
	return p.queryPrinter(ctx, false)
}

func (p *platform) queryPrinter(ctx context.Context, firmwareInstall bool) (printerStatus, error) {
	return p.queryPrinterFields(ctx, firmwareInstall, false)
}

func (p *platform) queryPrinterFields(ctx context.Context, firmwareInstall, hardwareSettings bool) (printerStatus, error) {
	var result printerStatus
	fields := "save_config_pending"
	if hardwareSettings {
		fields += ",settings"
	}
	path := "/printer/objects/query?webhooks&print_stats&idle_timeout&motor_control=motor_ready,is_homing&configfile=" + fields + "&k2_cfs"
	if firmwareInstall {
		path += "&filament_switch_sensor%20filament_sensor=filament_detected&box=operation&box_api=active_request_id"
	}
	err := p.moon(ctx, http.MethodGet, path, &result)
	return result, err
}

func klipperReady(s printerStatus) bool {
	return s.Status.Webhooks.State == "ready"
}

func idle(s printerStatus) bool {
	return idleBlocker(s) == ""
}

func idleBlocker(s printerStatus) string {
	if !klipperReady(s) {
		return "The printer isn't ready. Check the home screen."
	}
	switch s.Status.PrintStats.State {
	case "standby", "complete", "cancelled", "error":
	case "printing", "paused":
		return "Finish or cancel the print."
	default:
		return "Can't check the print status. Try again."
	}
	if s.Status.CFS.Pending || s.Status.CFS.Activity.Action == "load" || s.Status.CFS.Activity.Action == "unload" {
		return "Wait for the filament change to finish."
	}
	switch s.Status.Idle.State {
	case "Idle", "Ready":
	case "Printing":
		return "The printer is busy. Try again in a moment."
	default:
		return "Can't tell if the printer is idle. Try again."
	}
	if s.Status.Config.Pending {
		return "Unsaved changes. Open Calibration and tap Save configuration."
	}
	return ""
}

func verifyOverlay(s printerStatus, name string, enabled bool) bool {
	if !klipperReady(s) {
		return false
	}
	settings := s.Status.Config.Settings
	switch name {
	case "cartographer":
		_, scanner := settings["cartographer"]
		_, mcu := settings["mcu cartographer"]
		return scanner == enabled && mcu == enabled
	case "dxc2":
		var value float64
		return json.Unmarshal(settings["box"]["retract_length"], &value) == nil && (value == 40) == enabled
	case "micro-swiss-flowtech":
		var value float64
		return json.Unmarshal(settings["extruder"]["max_temp"], &value) == nil && value > 0 && (!enabled || value == 350)
	}
	return false
}

func (p *platform) restartAndVerify(ctx context.Context, name string, enabled bool) error {
	if err := p.moon(ctx, http.MethodPost, "/printer/firmware_restart", nil); err != nil {
		return err
	}
	for {
		status, err := p.queryPrinterFields(ctx, false, true)
		if err == nil && verifyOverlay(status, name, enabled) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func replaceManagedConfig(root *os.Root, file string, old, data []byte) error {
	current, err := bootfile.Read(root, file, 1<<20, false)
	if err != nil || !bytes.Equal(current, old) {
		return errors.New("managed config changed during the operation")
	}
	info, err := root.Lstat(file)
	if err != nil {
		return err
	}
	name := ".k2-override-" + rand.Text()
	temp, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(name)
	owner := info.Sys().(*syscall.Stat_t)
	ownership := temp.Chown(int(owner.Uid), int(owner.Gid))
	mode := temp.Chmod(info.Mode().Perm())
	_, write := temp.Write(data)
	if err := errors.Join(ownership, mode, write, temp.Sync(), temp.Close()); err != nil {
		return err
	}
	current, err = bootfile.Read(root, file, 1<<20, false)
	if err != nil || !bytes.Equal(current, old) {
		return errors.New("managed config changed during the operation")
	}
	return root.Rename(name, file)
}

func replaceOverride(root *os.Root, old, data []byte) error {
	return replaceManagedConfig(root, overrides, old, data)
}

func (p *platform) hardwareSet(ctx context.Context, input struct {
	ID      string
	Enabled *bool
	Confirm bool
}) (any, error) {
	if p.activeHardwareDraft() != nil {
		return nil, operationError{"busy", "finish or discard the pending hardware change first"}
	}
	if !input.Confirm || input.Enabled == nil {
		return nil, operationError{"confirmation_required", "Choose whether to enable this hardware option and confirm the change."}
	}
	root, err := p.configRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	old, previous, err := overlaySource(root, input.ID)
	if err != nil {
		return nil, err
	}
	result := map[string]bool{"enabled": *input.Enabled}
	if previous == *input.Enabled {
		return result, nil
	}
	var info struct {
		Config string `json:"config_file"`
	}
	if err := p.moon(ctx, http.MethodGet, "/printer/info", &info); err != nil {
		return nil, err
	}
	active, err := filepath.EvalSymlinks(info.Config)
	if err != nil || active != filepath.Join(p.mount, klipperDirectory, "printer.cfg") {
		return nil, errors.New("Klipper is using an unmanaged configuration")
	}
	status, err := p.printer(ctx)
	if err != nil || !idle(status) {
		return nil, operationError{"printer_busy", "Wait until the printer is ready and idle."}
	}
	updated := renderOverlay(old, input.ID, *input.Enabled)
	if err := replaceOverride(root, old, updated); err != nil {
		return nil, err
	}
	apply, cancel := context.WithTimeout(ctx, 16*time.Second)
	err = p.restartAndVerify(apply, input.ID, *input.Enabled)
	cancel()
	if err == nil {
		return result, nil
	}
	recovery, stop := context.WithTimeout(context.Background(), 16*time.Second)
	defer stop()
	if err := replaceOverride(root, updated, old); err != nil {
		return nil, operationError{"rollback_failed", "The hardware change failed and the previous configuration could not be restored. Restart the printer before trying again."}
	}
	if err := p.restartAndVerify(recovery, input.ID, previous); err != nil {
		return nil, operationError{"rollback_failed", "The previous configuration was restored, but the printer has not recovered. Restart the printer before trying again."}
	}
	return nil, operationError{"rolled_back", "The hardware change failed. The previous configuration was restored."}
}
