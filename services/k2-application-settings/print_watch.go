package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
)

// Retired settings are removed during provisioning, rather than accepted by
// Print Watch. The normal scoped update backs up and atomically replaces them.
func retiredPrintWatchSetting(key string) bool {
	switch key {
	case "camera_url", "failed_print_camera_url", "capture_dir", "failed_print_capture_dir":
		return true
	}
	return false
}

func cleanPrintWatchSetting(target *os.Root, entry plannedSetting) ([]byte, bool, error) {
	if entry.name != "k2-unlocked-services/print-watch.cfg" || entry.existing == nil {
		return nil, false, nil
	}
	data, err := bootfile.Read(target, entry.name, 64<<10, false)
	if err != nil {
		return nil, false, err
	}
	cleaned, err := removePrintWatchJPEGSettings(data)
	return cleaned, !bytes.Equal(data, cleaned), err
}

func removePrintWatchJPEGSettings(data []byte) ([]byte, error) {
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(data, &settings); err != nil {
			return nil, err
		}
		changed := false
		for key := range settings {
			if retiredPrintWatchSetting(key) {
				delete(settings, key)
				changed = true
			}
		}
		if !changed {
			return data, nil
		}
		return json.MarshalIndent(settings, "", "  ")
	}
	var cleaned []string
	for _, line := range strings.SplitAfter(string(data), "\n") {
		key, _, hasValue := strings.Cut(line, "=")
		if hasValue && retiredPrintWatchSetting(strings.TrimSpace(key)) {
			continue
		}
		cleaned = append(cleaned, line)
	}
	return []byte(strings.Join(cleaned, "")), nil
}
