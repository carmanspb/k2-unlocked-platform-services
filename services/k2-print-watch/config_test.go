package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestConfigurableEndpoints(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	input := map[string]any{
		"moonraker_socket": "/run/k2/other.sock",
		"agent_name":       "test-print-watch",
		"start_method":     "test_rise_start",
		"end_method":       "test_rise_end",
		"status_method":    "test_status",
		"enabled_method":   "test_enabled",
		"camera_url":       "http://127.0.0.1:1984/other-frame",
		"result_url":       "http://127.0.0.1:7125/other-result",
		"model_path":       "/models/bed",
		"runner_path":      "/usr/bin/runner",
	}
	data, _ := json.Marshal(input)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.StartMethod != "test_rise_start" || c.CameraURL != input["camera_url"] || c.ResultURL != input["result_url"] {
		t.Fatalf("custom endpoints lost: %+v", c)
	}
	input["end_method"] = "test_rise_start"
	data, _ = json.Marshal(input)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(path); err == nil {
		t.Fatal("accepted duplicate agent methods")
	}
}

func TestCFGDefaultAndValidation(t *testing.T) {
	c, err := readConfig("config.cfg")
	if err != nil || c.FeatureMethod != "print_watch_feature_get" || c.Threshold != 0.75 ||
		c.PrintStartMethod != "print_watch.print_started" || c.MinLayerMS != 10000 || c.CaptureIntervalMS != 5000 || c.PrintEnabled {
		t.Fatalf("packaged CFG = %+v, %v", c, err)
	}
	path := filepath.Join(t.TempDir(), "invalid.cfg")
	if err := os.WriteFile(path, []byte("[print_watch]\nenabled=maybe\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(path); err == nil {
		t.Fatal("accepted invalid CFG boolean")
	}
}
