package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
)

const maxPrintInferenceTimeoutMS = 5000

type config struct {
	MoonrakerSocket    string  `json:"moonraker_socket"`
	AgentName          string  `json:"agent_name"`
	StartMethod        string  `json:"start_method"`
	EndMethod          string  `json:"end_method"`
	StatusMethod       string  `json:"status_method"`
	FeatureMethod      string  `json:"feature_method"`
	EnabledMethod      string  `json:"enabled_method"`
	ProbeMethod        string  `json:"probe_method"`
	CameraURL          string  `json:"camera_url"`
	CameraNV12URL      string  `json:"camera_nv12_url"`
	ResultURL          string  `json:"result_url"`
	ModelPath          string  `json:"model_path"`
	RunnerPath         string  `json:"runner_path"`
	Threshold          float64 `json:"threshold"`
	CameraTimeoutMS    int     `json:"camera_timeout_ms"`
	InferenceTimeoutMS int     `json:"inference_timeout_ms"`
	ResultTimeoutMS    int     `json:"result_timeout_ms"`
	ModelLoadTimeoutMS int     `json:"model_load_timeout_ms"`
	CaptureDir         string  `json:"capture_dir"`
	AlertCaptureDir    string  `json:"bed_debris_alert_capture_dir"`
	CaptureMaxFrames   int     `json:"capture_max_frames"`
	CPUTicksPerSecond  int     `json:"cpu_ticks_per_second"`
	Enabled            bool    `json:"enabled"`
	ObserveOnly        bool    `json:"observe_only"`
	PrintStartMethod   string  `json:"failed_print_start_method"`
	PrintEndMethod     string  `json:"failed_print_end_method"`
	PrintCameraURL     string  `json:"failed_print_camera_url"`
	PrintCameraNV12URL string  `json:"failed_print_camera_nv12_url"`
	PrintResultURL     string  `json:"failed_print_result_url"`
	PrintModelPath     string  `json:"failed_print_model_path"`
	PrintThreshold     float64 `json:"failed_print_threshold"`
	PrintEnabled       bool    `json:"failed_print_enabled"`
	PrintObserveOnly   bool    `json:"failed_print_observe_only"`
	MinLayerMS         int     `json:"failed_print_min_layer_ms"`
	CaptureIntervalMS  int     `json:"failed_print_capture_interval_ms"`
	PrintCaptureDir    string  `json:"failed_print_capture_dir"`

	PrintThresholdCaptureDir string `json:"failed_print_threshold_capture_dir"`

	PrintInferenceTimeoutMS int     `json:"failed_print_inference_timeout_ms"`
	NoExtrusionEnabled      bool    `json:"no_extrusion_enabled"`
	NoExtrusionResultURL    string  `json:"no_extrusion_result_url"`
	LegacyEncoderDirection  int     `json:"no_extrusion_encoder_direction"`
	NoExtrusionWindow       float64 `json:"no_extrusion_window_seconds"`
	NoExtrusionWindows      int     `json:"no_extrusion_confirmation_windows"`
	NoExtrusionMinForward   float64 `json:"no_extrusion_min_forward_mm"`
	NoExtrusionMinDuty      float64 `json:"no_extrusion_min_deposition_fraction"`
	NoExtrusionSlack        float64 `json:"no_extrusion_slack_mm"`
	NoExtrusionRatio        float64 `json:"no_extrusion_min_travel_ratio"`
	NoExtrusionMaxAge       float64 `json:"no_extrusion_max_sample_age_seconds"`
	NoExtrusionReverseMM    float64 `json:"no_extrusion_max_reverse_mm"`
	NoExtrusionMaxRate      float64 `json:"no_extrusion_max_travel_mm_per_second"`

	// Retained for decoding saved CFG and JSON configurations.
	LegacyLayerStartMethod string `json:"failed_print_layer_method"`
}

func readConfig(path string) (config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return config{}, err
	}
	if len(data) > 64<<10 {
		return config{}, errors.New("config exceeds 64 KiB")
	}
	c := config{
		AgentName: "k2-print-watch", StartMethod: "print_watch.bed_rise_start",
		CameraNV12URL:      "http://127.0.0.1/webcam/api/ai/frame.nv12?src=chamber",
		PrintCameraNV12URL: "http://127.0.0.1/webcam/api/ai/frame.nv12?src=chamber",
		EndMethod:          "print_watch.bed_rise_end", StatusMethod: "print_watch_status",
		FeatureMethod: "print_watch_feature_get",
		EnabledMethod: "print_watch_set_enabled", ProbeMethod: "print_watch_camera_probe", Threshold: 0.75,
		CameraTimeoutMS: 2000, InferenceTimeoutMS: 2000,
		ResultTimeoutMS: 2000, ModelLoadTimeoutMS: 2000,
		CaptureMaxFrames: 512, CPUTicksPerSecond: 100,
		PrintStartMethod: "print_watch.print_start",
		PrintEndMethod:   "print_watch.print_end", PrintThreshold: 0.67,
		PrintInferenceTimeoutMS:  maxPrintInferenceTimeoutMS,
		PrintThresholdCaptureDir: defaultThresholdCaptureDir,
		MinLayerMS:               10000, CaptureIntervalMS: 5000,
		NoExtrusionResultURL: "http://127.0.0.1:7125/printer/print_watch/no_extrusion",
		NoExtrusionWindow:    8, NoExtrusionWindows: 3, NoExtrusionMinForward: 12,
		NoExtrusionMinDuty: .35, NoExtrusionSlack: 20, NoExtrusionRatio: .5,
		NoExtrusionMaxAge: 3, NoExtrusionReverseMM: 3, NoExtrusionMaxRate: 100,
	}
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		// Accept an existing JSON file while provisioning moves to CFG.
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return config{}, fmt.Errorf("decode config: %w", err)
		}
		if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
			return config{}, errors.New("config contains trailing data")
		}
	} else if err := decodeCFG(data, &c); err != nil {
		return config{}, err
	}
	if err := c.validateNoExtrusion(); err != nil {
		return config{}, err
	}
	// Existing UDISK configurations retain the old bundled names on upgrade.
	if c.PrintStartMethod == "print_watch.print_started" {
		c.PrintStartMethod = "print_watch.print_start"
	}
	if c.PrintEndMethod == "print_watch.print_ended" {
		c.PrintEndMethod = "print_watch.print_end"
	}
	if c.PrintCameraURL == "" {
		c.PrintCameraURL = c.CameraURL
	}
	for _, path := range []string{c.MoonrakerSocket, c.ModelPath, c.RunnerPath} {
		if !filepath.IsAbs(path) {
			return config{}, errors.New("moonraker socket, model, and runner paths must be absolute")
		}
	}
	if c.CaptureDir != "" && !filepath.IsAbs(c.CaptureDir) {
		return config{}, errors.New("capture directory must be absolute")
	}
	if c.AlertCaptureDir != "" && (!filepath.IsAbs(c.AlertCaptureDir) || c.CaptureDir != "") {
		return config{}, errors.New("bed-debris alert capture requires an absolute directory and capture_dir must be empty")
	}
	if c.PrintModelPath != "" && !filepath.IsAbs(c.PrintModelPath) {
		return config{}, errors.New("failed-print model path must be absolute")
	}
	for _, path := range []string{c.PrintCaptureDir, c.PrintThresholdCaptureDir} {
		if path != "" && !filepath.IsAbs(path) {
			return config{}, errors.New("failed-print capture directory must be absolute")
		}
	}
	if c.PrintThresholdCaptureDir != "" && !validThresholdCaptureDir(c.PrintThresholdCaptureDir) {
		return config{}, errors.New("failed_print_threshold_capture_dir must be inside " + thresholdCaptureBase)
	}
	if c.CameraURL == "" || c.CameraNV12URL == "" || c.PrintCameraNV12URL == "" || c.ResultURL == "" {
		return config{}, errors.New("camera NV12, JPEG, and result URLs are required")
	}
	for _, raw := range []string{c.CameraURL, c.ResultURL, c.PrintCameraURL,
		c.CameraNV12URL, c.PrintCameraNV12URL} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
			return config{}, errors.New("camera and result URLs must be absolute HTTP URLs without credentials")
		}
	}
	if c.PrintResultURL != "" {
		u, err := url.Parse(c.PrintResultURL)
		if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
			return config{}, errors.New("failed-print result URL must be an absolute HTTP URL without credentials")
		}
	}
	methods := []string{c.StartMethod, c.EndMethod, c.StatusMethod, c.FeatureMethod, c.EnabledMethod,
		c.ProbeMethod, c.PrintStartMethod, c.PrintEndMethod}
	seen := make(map[string]bool)
	for _, name := range methods {
		if name == "" || seen[name] {
			return config{}, errors.New("agent methods must be distinct and nonempty")
		}
		seen[name] = true
	}
	if c.AgentName == "" || c.Threshold <= 0 || c.Threshold >= 1 ||
		c.CameraTimeoutMS < 100 || c.InferenceTimeoutMS < 100 ||
		c.ResultTimeoutMS < 100 || c.ModelLoadTimeoutMS < 100 ||
		c.CaptureMaxFrames < 1 || c.CPUTicksPerSecond < 1 ||
		c.PrintThreshold <= 0 || c.PrintThreshold >= 1 ||
		c.MinLayerMS < 1000 || c.CaptureIntervalMS < 1000 || c.CaptureIntervalMS > c.MinLayerMS {
		return config{}, errors.New("invalid agent name, threshold, or timeout")
	}
	if c.PrintInferenceTimeoutMS < 100 || c.PrintInferenceTimeoutMS > maxPrintInferenceTimeoutMS {
		return config{}, fmt.Errorf("failed_print_inference_timeout_ms must be between 100 and %d", maxPrintInferenceTimeoutMS)
	}
	return c, nil
}

func decodeCFG(data []byte, c *config) error {
	value := reflect.ValueOf(c).Elem()
	fields := make(map[string]reflect.Value, value.NumField())
	for i := 0; i < value.NumField(); i++ {
		fields[value.Type().Field(i).Tag.Get("json")] = value.Field(i)
	}
	section := false
	seen := make(map[string]bool)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if line != "[print_watch]" || section {
				return errors.New("expected one [print_watch] section")
			}
			section = true
			continue
		}
		key, raw, found := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		field, known := fields[key]
		if !section || !found || !known || seen[key] {
			return fmt.Errorf("invalid or duplicate print-watch setting %q", key)
		}
		seen[key] = true
		if err := setCFGField(field, strings.TrimSpace(raw)); err != nil {
			return fmt.Errorf("invalid %s: %w", key, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !section {
		return errors.New("missing [print_watch] section")
	}
	return nil
}

func setCFGField(field reflect.Value, raw string) error {
	switch field.Kind() {
	case reflect.String:
		field.SetString(raw)
	case reflect.Bool:
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return err
		}
		field.SetBool(value)
	case reflect.Int:
		value, err := strconv.Atoi(raw)
		if err != nil {
			return err
		}
		field.SetInt(int64(value))
	case reflect.Float64:
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return err
		}
		field.SetFloat(value)
	default:
		return errors.New("unsupported field type")
	}
	return nil
}

func (c config) cameraTimeout() time.Duration {
	return time.Duration(c.CameraTimeoutMS) * time.Millisecond
}
func (c config) inferenceTimeout() time.Duration {
	return time.Duration(c.InferenceTimeoutMS) * time.Millisecond
}
func (c config) resultTimeout() time.Duration {
	return time.Duration(c.ResultTimeoutMS) * time.Millisecond
}
func (c config) modelLoadTimeout() time.Duration {
	return time.Duration(c.ModelLoadTimeoutMS) * time.Millisecond
}

func (c config) validateNoExtrusion() error {
	if c.NoExtrusionResultURL != "" {
		u, err := url.Parse(c.NoExtrusionResultURL)
		if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil ||
			u.Path != "/printer/print_watch/no_extrusion" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("no_extrusion_result_url must point to the dedicated HTTP Print Watch event endpoint")
		}
	}
	for _, value := range []float64{c.NoExtrusionWindow, c.NoExtrusionMinForward,
		c.NoExtrusionMinDuty, c.NoExtrusionSlack, c.NoExtrusionRatio,
		c.NoExtrusionMaxAge, c.NoExtrusionReverseMM, c.NoExtrusionMaxRate} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return errors.New("non-finite no_extrusion configuration")
		}
	}
	if c.LegacyEncoderDirection < -1 || c.LegacyEncoderDirection > 1 ||
		c.NoExtrusionWindows < 2 || c.NoExtrusionWindow <= 0 ||
		c.NoExtrusionMinForward <= 0 || c.NoExtrusionMinDuty <= 0 ||
		c.NoExtrusionMinDuty > 1 || c.NoExtrusionSlack < 0 ||
		c.NoExtrusionRatio <= 0 || c.NoExtrusionRatio > 1 ||
		c.NoExtrusionMaxAge <= 0 || c.NoExtrusionReverseMM < 0 ||
		c.NoExtrusionMaxRate <= 0 {
		return errors.New("invalid no_extrusion configuration")
	}
	return nil
}
