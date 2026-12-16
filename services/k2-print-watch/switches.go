package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// saveFeatureSwitch updates only the requested setting in the live config.
// The caller holds service.mu so concurrent toggle requests cannot overwrite one another.
func saveFeatureSwitch(path, key string, enabled bool) error {
	if path == "" { // Host tests that construct a service without a live config.
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("read print-watch config: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("print-watch config is not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read print-watch config: %w", err)
	}
	if len(data) > 64<<10 {
		return errors.New("print-watch config exceeds 64 KiB")
	}
	var updated []byte
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		updated, err = updateJSONSwitch(data, key, enabled)
	} else {
		updated, err = updateCFGSwitch(data, key, enabled)
	}
	if err != nil {
		return err
	}
	return replaceConfig(path, updated, info.Mode().Perm())
}

func updateJSONSwitch(data []byte, key string, enabled bool) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, fmt.Errorf("decode print-watch config: %w", err)
	}
	fields[key] = json.RawMessage(fmt.Sprint(enabled))
	updated, err := json.MarshalIndent(fields, "", "  ")
	return append(updated, '\n'), err
}

func updateCFGSwitch(data []byte, key string, enabled bool) ([]byte, error) {
	lines := strings.Split(string(data), "\n")
	found := false
	for i, line := range lines {
		name, _, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(name) == key {
			lines[i] = fmt.Sprintf("%s=%t", key, enabled)
			found = true
			break
		}
	}
	if !found {
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		lines = append(lines, fmt.Sprintf("%s=%t", key, enabled), "")
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func replaceConfig(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".print-watch-*.tmp")
	if err != nil {
		return fmt.Errorf("create print-watch config temp file: %w", err)
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("replace print-watch config: %w", err)
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}
