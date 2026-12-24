package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
		"camera_nv12_url":  "http://127.0.0.1:1984/other-frame",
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
	if c.StartMethod != "test_rise_start" || c.CameraNV12URL != input["camera_nv12_url"] || c.ResultURL != input["result_url"] {
		t.Fatalf("custom endpoints lost: %+v", c)
	}
	if c.CameraNV12URL == "" || c.PrintCameraNV12URL == "" {
		t.Fatalf("legacy config did not receive NV12 defaults: %+v", c)
	}
	if c.InferenceTimeoutMS != 2000 || c.PrintInferenceTimeoutMS != 5000 {
		t.Fatalf("legacy config deadlines: bed debris = %d, failed print = %d", c.InferenceTimeoutMS, c.PrintInferenceTimeoutMS)
	}
	input["camera_nv12_url"] = ""
	input["failed_print_camera_nv12_url"] = ""
	data, _ = json.Marshal(input)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = readConfig(path)
	if err == nil {
		t.Fatal("accepted empty required NV12 URL")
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
	if err != nil || c.FeatureMethod != "print_watch_feature_get" || c.Threshold != 0.75 || c.PrintThreshold != 0.67 || c.Enabled || c.NoExtrusionEnabled ||
		c.PrintStartMethod != "print_watch.print_start" ||
		c.PrintEndMethod != "print_watch.print_end" || c.MinLayerMS != 10000 || c.CaptureIntervalMS != 5000 || c.PrintEnabled ||
		c.CameraNV12URL == "" || c.PrintCameraNV12URL == "" ||
		c.InferenceTimeoutMS != 2000 || c.PrintInferenceTimeoutMS != 5000 {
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

func TestFailedPrintInferenceTimeoutCannotExceedFiveSeconds(t *testing.T) {
	data, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "print-watch.cfg")
	data = []byte(strings.Replace(string(data), "failed_print_inference_timeout_ms=5000",
		"failed_print_inference_timeout_ms=5001", 1))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfig(path); err == nil || !strings.Contains(err.Error(), "failed_print_inference_timeout_ms") {
		t.Fatalf("readConfig error = %v, want failed-print timeout validation error", err)
	}
}

func TestThresholdCaptureConfig(t *testing.T) {
	data, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	setting := "failed_print_threshold_capture_dir=" + defaultThresholdCaptureDir
	for _, test := range []struct {
		name, setting, want string
		invalid             bool
	}{
		{"default", setting, defaultThresholdCaptureDir, false},
		{"upgrade", "", defaultThresholdCaptureDir, false},
		{"disabled", "failed_print_threshold_capture_dir=", "", false},
		{"custom", "failed_print_threshold_capture_dir=" + thresholdCaptureBase + "/trial", thresholdCaptureBase + "/trial", false},
		{"ram", "failed_print_threshold_capture_dir=/tmp/captures", "", true},
		{"traversal", "failed_print_threshold_capture_dir=" + thresholdCaptureBase + "/../../tmp", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "print-watch.cfg")
			if err := os.WriteFile(path, []byte(strings.Replace(string(data), setting, test.setting, 1)), 0600); err != nil {
				t.Fatal(err)
			}
			c, err := readConfig(path)
			if test.invalid {
				if err == nil {
					t.Fatal("accepted unsafe capture path")
				}
			} else if err != nil || c.PrintThresholdCaptureDir != test.want {
				t.Fatalf("capture path = %q, %v", c.PrintThresholdCaptureDir, err)
			}
		})
	}
}

func TestSavedPrintWatchMethods(t *testing.T) {
	path := filepath.Join(t.TempDir(), "print-watch.cfg")
	for _, test := range []struct{ saved, want string }{
		{"print_watch.print_started", "print_watch.print_start"},
		{"custom.start", "custom.start"},
	} {
		data := `[print_watch]
moonraker_socket=/run/moonraker.sock
model_path=/models/bed
runner_path=/bin/runner
camera_nv12_url=http://localhost/camera
result_url=http://localhost/result
failed_print_start_method=` + test.saved + `
failed_print_layer_method=print_watch.layer_started
failed_print_end_method=print_watch.print_ended
`
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := readConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		if c.PrintStartMethod != test.want || c.PrintEndMethod != "print_watch.print_end" {
			t.Fatalf("unexpected methods: %s %s", c.PrintStartMethod, c.PrintEndMethod)
		}
	}
}

func TestFailedPrintThresholdPrecedence(t *testing.T) {
	data, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	for value, want := range map[string]float64{"": .67, "failed_print_threshold=0.75": .75, "failed_print_threshold=0.81": .81} {
		path := filepath.Join(t.TempDir(), "live.cfg")
		if err := os.WriteFile(path, []byte(strings.Replace(string(data), "failed_print_threshold=0.67", value, 1)), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := readConfig(path)
		if err != nil || c.PrintThreshold != want || c.Threshold != .75 {
			t.Fatalf("%q: %+v, %v", value, c, err)
		}
	}
}

func TestRetiredJPEGSettingsAreRejected(t *testing.T) {
	data, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"camera_url", "failed_print_camera_url", "capture_dir", "failed_print_capture_dir"} {
		t.Run(key, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "print-watch.cfg")
			if err := os.WriteFile(path, append(append([]byte{}, data...), []byte("\n"+key+"=\n")...), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := readConfig(path); err == nil {
				t.Fatal("accepted a retired JPEG setting")
			}
			c, err := readConfig("config.cfg")
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(c)
			var fields map[string]any
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			fields[key] = ""
			encoded, _ = json.Marshal(fields)
			if err := os.WriteFile(path, encoded, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := readConfig(path); err == nil {
				t.Fatal("accepted a retired JPEG JSON setting")
			}
		})
	}
}

func TestBedAlertCaptureRequiresAbsolutePath(t *testing.T) {
	defaults, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"", "/mnt/UDISK/.k2-unlocked/scratch/print-watch/bed-alerts", "relative-captures"} {
		for _, format := range []string{"cfg", "json"} {
			t.Run(format+":"+value, func(t *testing.T) {
				data := append(append([]byte{}, defaults...), []byte("\nbed_debris_alert_capture_dir="+value+"\n")...)
				if format == "json" {
					c, err := readConfig("config.cfg")
					if err != nil {
						t.Fatal(err)
					}
					c.AlertCaptureDir = value
					data, err = json.Marshal(c)
					if err != nil {
						t.Fatal(err)
					}
				}
				path := filepath.Join(t.TempDir(), "print-watch.cfg")
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				c, err := readConfig(path)
				if value == "relative-captures" {
					if err == nil {
						t.Fatal("accepted a relative NV12 alert-capture path")
					}
				} else if err != nil || c.AlertCaptureDir != value {
					t.Fatalf("alert capture path = %q, %v", c.AlertCaptureDir, err)
				}
			})
		}
	}
}
