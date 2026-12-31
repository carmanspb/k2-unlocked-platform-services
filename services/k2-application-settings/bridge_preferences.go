package main

import (
	"strings"
)

const maxBridgeConfig = 64 << 10

func bridgePreference(section, key, value string) bool {
	switch section + "." + key {
	case "cloud.region":
		return value == "global" || value == "cn"
	case "cloud.mqtt_transport":
		return value == "tcp" || value == "tls"
	case "cloud.file_rename", "cloud.file_previews", "cloud.timelapse_upload",
		"lan.discovery", "lan.camera", "lan.read_only", "lan.discovery_only":
		return value == "true" || value == "false"
	}
	return false
}

func bridgePreferences(data []byte) map[string]string {
	if len(data) > maxBridgeConfig {
		return nil
	}
	values := map[string]string{}
	seen := map[string]bool{}
	sections := map[string]bool{}
	section := ""
	for _, raw := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			if sections[section] {
				return nil
			}
			sections[section] = true
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || section == "" {
			return nil
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		name := section + "." + key
		if seen[name] {
			delete(values, name)
			continue
		}
		seen[name] = true
		if bridgePreference(section, key, value) {
			values[name] = value
		}
	}
	return values
}

// Keep the target package endpoints and state paths authoritative. Only validated
// owner choices can modify the target CFG; private registration state is untouched.
func transferBridgePreferences(old, bundled []byte) []byte {
	values := bridgePreferences(old)
	if len(values) == 0 {
		return bundled
	}
	// Discovery-only mode cannot expose the camera's Device view.
	if values["lan.discovery_only"] == "true" {
		values["lan.camera"] = "false"
	}
	lines := strings.Split(string(bundled), "\n")
	section := ""
	seen := map[string]bool{}
	out := []string{}
	flush := func() {
		if section == "lan" {
			for _, key := range []string{"discovery_only", "read_only"} {
				name := section + "." + key
				if !seen[name] && values[name] == "true" {
					out = append(out, key+" = true")
				}
			}
		}
	}
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flush()
			section = strings.TrimSpace(line[1 : len(line)-1])
		} else if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, ";") {
			key, _, ok := strings.Cut(line, "=")
			key = strings.TrimSpace(key)
			name := section + "." + key
			seen[name] = ok
			if value, found := values[name]; ok && found {
				raw = key + " = " + value
			}
		}
		out = append(out, raw)
	}
	flush()
	return []byte(strings.Join(out, "\n"))
}
