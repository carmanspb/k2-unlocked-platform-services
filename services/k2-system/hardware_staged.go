package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

const cartographerConfig = "cartographer.cfg"

type hardwareDraft struct {
	token    string
	expires  time.Time
	original map[string][]byte
	edited   map[string][]byte
}

func configValue(source []byte, section, key string) (string, error) {
	active, found, value := false, 0, ""
	for _, line := range strings.SplitAfter(string(source), "\n") {
		text, _ := splitConfigLine(line)
		if match := klipperSection.FindStringSubmatch(text); match != nil {
			active = strings.TrimSpace(match[1]) == section
			continue
		}
		if !active || strings.HasPrefix(strings.TrimSpace(text), "#") || strings.HasPrefix(strings.TrimSpace(text), ";") {
			continue
		}
		name, field, ok := strings.Cut(text, ":")
		if ok && strings.TrimSpace(name) == key {
			found++
			value = strings.TrimSpace(strings.SplitN(field, "#", 2)[0])
			value = strings.TrimSpace(strings.SplitN(value, ";", 2)[0])
		}
	}
	if found != 1 || value == "" {
		return "", operationError{"invalid_config", "expected one managed Cartographer setting"}
	}
	return value, nil
}

func renderConfigValue(source []byte, section, key, value string) ([]byte, error) {
	var output strings.Builder
	active, found := false, 0
	for _, line := range strings.SplitAfter(string(source), "\n") {
		text, ending := splitConfigLine(line)
		if match := klipperSection.FindStringSubmatch(text); match != nil {
			active = strings.TrimSpace(match[1]) == section
		}
		name, field, ok := strings.Cut(text, ":")
		if active && ok && strings.TrimSpace(name) == key && !strings.HasPrefix(strings.TrimSpace(text), "#") && !strings.HasPrefix(strings.TrimSpace(text), ";") {
			found++
			comment := ""
			if at := strings.IndexAny(field, "#;"); at >= 0 {
				comment = " " + strings.TrimSpace(field[at:])
			}
			output.WriteString(name + ": " + value + comment + ending)
		} else {
			output.WriteString(line)
		}
	}
	if found != 1 {
		return nil, operationError{"invalid_config", "expected one managed Cartographer setting"}
	}
	return []byte(output.String()), nil
}

func configNumber(source []byte, section, key string) (float64, error) {
	value, err := configValue(source, section, key)
	if err != nil {
		return 0, err
	}
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || !isFinite(number) {
		return 0, operationError{"invalid_config", "invalid Cartographer number"}
	}
	return number, nil
}

func configPair(source []byte, section, key string) ([]float64, error) {
	value, err := configValue(source, section, key)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(value, ",")
	if len(parts) != 2 {
		return nil, operationError{"invalid_config", "invalid Cartographer mesh bounds"}
	}
	numbers := make([]float64, 2)
	for i, part := range parts {
		numbers[i], err = strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil || !isFinite(numbers[i]) {
			return nil, operationError{"invalid_config", "invalid Cartographer mesh bounds"}
		}
	}
	return numbers, nil
}

func isFinite(value float64) bool { return !math.IsNaN(value) && !math.IsInf(value, 0) }

func cartographerValues(source []byte) (map[string]any, error) {
	result := make(map[string]any)
	for _, key := range []string{"x_offset", "y_offset"} {
		value, err := configNumber(source, "cartographer", key)
		if err != nil {
			return nil, err
		}
		result[key] = value
	}
	for _, key := range []string{"mesh_min", "mesh_max"} {
		value, err := configPair(source, "bed_mesh", key)
		if err != nil {
			return nil, err
		}
		result[key] = value
	}
	for _, key := range []string{"mesh_direction", "mesh_max_corner_radius"} {
		section := "cartographer scan"
		if key == "mesh_direction" {
			value, err := configValue(source, section, key)
			if err != nil {
				return nil, err
			}
			result[key] = value
		} else {
			value, err := configNumber(source, section, key)
			if err != nil {
				return nil, err
			}
			result[key] = value
		}
	}
	return result, nil
}

func (p *platform) activeHardwareConfig(ctx context.Context) error {
	var info struct {
		Config string `json:"config_file"`
	}
	if err := p.moon(ctx, http.MethodGet, "/printer/info", &info); err != nil {
		return err
	}
	active, err := filepath.EvalSymlinks(info.Config)
	if err != nil || active != filepath.Join(p.mount, klipperDirectory, "printer.cfg") {
		return operationError{"unmanaged_config", "Klipper is using an unmanaged configuration"}
	}
	status, err := p.printer(ctx)
	if err != nil || !idle(status) {
		return operationError{"printer_busy", "wait until the printer is ready and idle"}
	}
	return nil
}

func (p *platform) hardwarePatch(ctx context.Context, input struct {
	ID, Key, Transaction string
	Value                json.RawMessage
	Confirm              bool
}) (any, error) {
	if !input.Confirm || !hardwareNames[input.ID] {
		return nil, operationError{"invalid_params", "choose a managed hardware option and confirm the change"}
	}
	if input.Key != "enabled" && (input.ID != "cartographer" ||
		(input.Key != "x_offset" && input.Key != "y_offset" && input.Key != "mesh_min" && input.Key != "mesh_max")) {
		return nil, operationError{"invalid_params", "unknown managed hardware setting"}
	}
	if err := p.activeHardwareConfig(ctx); err != nil {
		return nil, err
	}
	draft := p.hardwareDraft
	if draft != nil && time.Now().After(draft.expires) {
		p.hardwareDraft = nil
		draft = nil
	}
	if draft != nil && input.Transaction != draft.token {
		return nil, operationError{"busy", "another hardware change is pending"}
	}
	if draft == nil && input.Transaction != "" {
		return nil, operationError{"invalid_params", "hardware transaction expired"}
	}
	root, err := p.configRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if _, _, err := overlaySource(root, input.ID); err != nil {
		return nil, err
	}
	if draft == nil {
		original := make(map[string][]byte)
		for _, file := range []string{overrides, cartographerConfig} {
			original[file], err = bootfile.Read(root, file, 1<<20, false)
			if err != nil {
				return nil, err
			}
		}
		draft = &hardwareDraft{token: rand.Text(), expires: time.Now().Add(5 * time.Minute), original: original,
			edited: map[string][]byte{overrides: bytes.Clone(original[overrides]), cartographerConfig: bytes.Clone(original[cartographerConfig])}}
	}
	file, updated := overrides, []byte(nil)
	if input.Key == "enabled" {
		var enabled bool
		if err := json.Unmarshal(input.Value, &enabled); err != nil {
			return nil, operationError{"invalid_params", "enabled must be a boolean"}
		}
		if _, err := overlayState(draft.edited[overrides], input.ID); err != nil {
			return nil, err
		}
		updated = renderOverlay(draft.edited[overrides], input.ID, enabled)
	} else {
		file = cartographerConfig
		section := "cartographer"
		if strings.HasPrefix(input.Key, "mesh_") {
			section = "bed_mesh"
		}
		value := ""
		if section == "cartographer" {
			var number float64
			if err := json.Unmarshal(input.Value, &number); err != nil || !isFinite(number) {
				return nil, operationError{"invalid_params", "offset must be a finite number"}
			}
			value = strconv.FormatFloat(number, 'f', -1, 64)
		} else {
			var pair []float64
			if err := json.Unmarshal(input.Value, &pair); err != nil || len(pair) != 2 || !isFinite(pair[0]) || !isFinite(pair[1]) {
				return nil, operationError{"invalid_params", "mesh bounds must contain two finite numbers"}
			}
			value = fmt.Sprintf("%g, %g", pair[0], pair[1])
		}
		var err error
		updated, err = renderConfigValue(draft.edited[file], section, input.Key, value)
		if err != nil {
			return nil, err
		}
	}
	draft.edited[file] = updated
	draft.expires = time.Now().Add(5 * time.Minute)
	p.hardwareDraft = draft
	return map[string]any{"transaction": draft.token}, nil
}

func (p *platform) hardwareDiscard(_ context.Context, input struct{ Transaction string }) (any, error) {
	if p.hardwareDraft != nil && input.Transaction == p.hardwareDraft.token {
		p.hardwareDraft = nil
		return map[string]bool{"discarded": true}, nil
	}
	return nil, operationError{"invalid_params", "hardware transaction is unavailable"}
}

func (p *platform) restartStagedHardware(ctx context.Context, transaction string) (any, error) {
	draft := p.hardwareDraft
	if draft == nil || transaction != draft.token || time.Now().After(draft.expires) {
		return nil, operationError{"invalid_params", "hardware transaction is unavailable"}
	}
	if err := p.activeHardwareConfig(ctx); err != nil {
		return nil, err
	}
	root, err := p.configRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, file := range []string{overrides, cartographerConfig} {
		current, err := bootfile.Read(root, file, 1<<20, false)
		if err != nil || !bytes.Equal(current, draft.original[file]) {
			return nil, operationError{"config_changed", "managed configuration changed while settings were pending"}
		}
	}
	applied := []string{}
	restore := func() error {
		var failure error
		for i := len(applied) - 1; i >= 0; i-- {
			file := applied[i]
			if err := replaceManagedConfig(root, file, draft.edited[file], draft.original[file]); err != nil {
				failure = errors.Join(failure, err)
			}
		}
		return failure
	}
	for _, file := range []string{overrides, cartographerConfig} {
		if bytes.Equal(draft.original[file], draft.edited[file]) {
			continue
		}
		if err := replaceManagedConfig(root, file, draft.original[file], draft.edited[file]); err != nil {
			if restore() != nil {
				return nil, operationError{"rollback_failed", "could not restore the previous printer configuration"}
			}
			return nil, err
		}
		applied = append(applied, file)
	}
	p.hardwareDraft = nil
	if _, err := checkedCommand(ctx, "rc-service", "k2-klipper", "restart"); err != nil {
		if restore() != nil {
			return nil, operationError{"rollback_failed", "could not restore the previous printer configuration"}
		}
		_, _ = checkedCommand(context.Background(), "rc-service", "k2-klipper", "restart")
		return nil, operationError{"rolled_back", "the hardware change failed and was reverted"}
	}
	return p.serviceGet(ctx, struct{ ID string }{"k2-klipper"})
}
