package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

type service struct {
	config    config
	client    *http.Client
	mu        sync.Mutex
	enabled   bool
	active    bool
	cancel    context.CancelFunc
	done      chan struct{}
	lastError string
	metrics   metrics
	startedAt time.Time
}

type metrics struct {
	Frames            int          `json:"frames"`
	Alerts            int          `json:"alerts"`
	LastScore         float64      `json:"last_score"`
	LoadMS            int64        `json:"load_ms"`
	CameraMS          int64        `json:"camera_ms"`
	InferenceMS       int64        `json:"inference_ms"`
	CameraTotalMS     int64        `json:"camera_total_ms"`
	InferenceTotalMS  int64        `json:"inference_total_ms"`
	StartedAt         string       `json:"started_at,omitempty"`
	EndedAt           string       `json:"ended_at,omitempty"`
	DetectedAt        string       `json:"detected_at,omitempty"`
	DetectedMS        int64        `json:"detected_ms,omitempty"`
	NotifyMS          int64        `json:"notify_ms,omitempty"`
	DurationMS        int64        `json:"duration_ms,omitempty"`
	UnloadMS          int64        `json:"unload_ms,omitempty"`
	CaptureDir        string       `json:"capture_dir,omitempty"`
	NotifyRequestedAt string       `json:"notify_requested_at,omitempty"`
	NotifyCompletedAt string       `json:"notify_completed_at,omitempty"`
	NotifyAccepted    bool         `json:"notify_accepted"`
	NotifyError       string       `json:"notify_error,omitempty"`
	RunnerCPUPercent  float64      `json:"runner_cpu_percent,omitempty"`
	ServiceCPUPercent float64      `json:"service_cpu_percent,omitempty"`
	RunnerPeakRSSKB   int64        `json:"runner_peak_rss_kb,omitempty"`
	ServicePeakRSSKB  int64        `json:"service_peak_rss_kb,omitempty"`
	LastFrames        []frameTrace `json:"last_frames,omitempty"`
	AlertFrames       []frameTrace `json:"alert_frames,omitempty"`
}

func newService(c config) *service {
	if c.InferenceTimeoutMS == 0 {
		c.InferenceTimeoutMS = 2000
	}
	if c.CaptureMaxFrames == 0 {
		c.CaptureMaxFrames = 512
	}
	if c.CPUTicksPerSecond == 0 {
		c.CPUTicksPerSecond = 100
	}
	return &service{config: c, client: &http.Client{}, enabled: c.Enabled}
}

func (s *service) start(ctx context.Context) (bool, error) {
	s.mu.Lock()
	if !s.enabled {
		s.mu.Unlock()
		return false, nil
	}
	if s.active {
		s.mu.Unlock()
		return false, errors.New("bed rise already active")
	}
	runCtx, cancel := context.WithCancel(context.Background())
	s.active, s.cancel, s.done, s.lastError, s.metrics = true, cancel, make(chan struct{}), "", metrics{}
	s.startedAt = time.Now()
	s.metrics.StartedAt = s.startedAt.UTC().Format(time.RFC3339Nano)
	startedAt := s.startedAt
	done := s.done
	s.mu.Unlock()

	loadStart := time.Now()
	runner, err := startRunner(runCtx, s.config)
	if err != nil {
		cancel()
		s.finish(done, err)
		return false, err
	}
	s.mu.Lock()
	s.metrics.LoadMS = time.Since(loadStart).Milliseconds()
	s.mu.Unlock()
	log.Printf("bed rise start: model_load_ms=%d", time.Since(loadStart).Milliseconds())
	var capture *captureSession
	if s.config.CaptureDir != "" {
		capture, err = newCaptureSession(s.config.CaptureDir)
		if err != nil {
			cancel()
			runner.stop()
			s.finish(done, fmt.Errorf("capture setup: %w", err))
			return false, err
		}
		s.mu.Lock()
		s.metrics.CaptureDir = capture.dir
		s.mu.Unlock()
	}
	select {
	case <-ctx.Done():
		cancel()
		runner.stop()
		if capture != nil {
			_ = capture.close(s.status().Metrics)
		}
		s.finish(done, ctx.Err())
		return false, ctx.Err()
	default:
	}
	go s.monitor(runCtx, cancel, done, runner, startedAt, capture)
	return true, nil
}

func (s *service) finish(done chan struct{}, err error) {
	s.mu.Lock()
	var cancel context.CancelFunc
	if err != nil {
		s.lastError = err.Error()
	}
	if s.done == done {
		cancel = s.cancel
		s.active = false
		s.cancel = nil
		s.done = nil
	}
	close(done)
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *service) end(ctx context.Context) error {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	startedAt := s.startedAt
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	log.Printf("bed rise end event: elapsed_ms=%d", time.Since(startedAt).Milliseconds())
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *service) frame(ctx context.Context) ([]byte, error) {
	requestCtx, cancel := context.WithTimeout(ctx, s.config.cameraTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, s.config.CameraURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("camera returned %d", res.StatusCode)
	}
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if mediaType != "image/jpeg" {
		return nil, errors.New("camera returned non-JPEG content type")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxJPEG+1))
	if err != nil || len(data) == 0 || len(data) > maxJPEG {
		return nil, errors.New("camera returned invalid JPEG size")
	}
	return data, nil
}

func (s *service) notify(ctx context.Context) error {
	requestCtx, cancel := context.WithTimeout(ctx, s.config.resultTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, s.config.ResultURL, strings.NewReader("{}"))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("result delivery: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("result endpoint returned %d", res.StatusCode)
	}
	var response struct {
		Result struct {
			Accepted bool `json:"accepted"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&response); err != nil {
		return fmt.Errorf("decode endpoint response: %w", err)
	}
	if !response.Result.Accepted {
		return errors.New("endpoint did not accept event")
	}
	return nil
}

type status struct {
	Enabled   bool    `json:"enabled"`
	Active    bool    `json:"active"`
	LastError string  `json:"last_error,omitempty"`
	Metrics   metrics `json:"metrics"`
}

func (s *service) status() status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return status{Enabled: s.enabled, Active: s.active, LastError: s.lastError, Metrics: s.metrics}
}

func (s *service) featureState(feature string) (any, error) {
	switch feature {
	case "bed_debris":
		s.mu.Lock()
		enabled := s.enabled
		s.mu.Unlock()
		return map[string]any{"feature": feature, "available": true, "enabled": enabled}, nil
	case "failed_print":
		return map[string]any{"feature": feature, "available": false, "enabled": false}, nil
	default:
		return nil, errors.New("unsupported feature")
	}
}

func (s *service) setEnabled(ctx context.Context, enabled bool) error {
	s.mu.Lock()
	s.enabled = enabled
	s.mu.Unlock()
	if !enabled {
		return s.end(ctx)
	}
	return nil
}

func (s *service) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.end(ctx)
}
