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
	"os"
	"strings"
	"sync"
	"time"
)

type service struct {
	config        config
	configPath    string
	client        *http.Client
	featureMu     sync.Mutex
	mu            sync.Mutex
	enabled       bool
	active        bool
	cancel        context.CancelFunc
	done          chan struct{}
	lastError     string
	metrics       metrics
	startedAt     time.Time
	printEligible bool
	printEnabled  bool
	printing      *printSession
	printLast     failedPrintStatus
	noExtrusion   noExtrusionStatus
	motionSeen    time.Time
	motion        noExtrusionDetector
	motionCapable bool
	thresholdOpen func(string) (*thresholdCapture, error)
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
	AlertCaptureDir   string       `json:"alert_capture_dir,omitempty"`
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
	return &service{thresholdOpen: openThresholdCapture, config: c, client: &http.Client{}, enabled: c.Enabled, printEnabled: c.PrintEnabled, motion: noExtrusionDetector{config: c}}
}

func (s *service) start(ctx context.Context) (bool, error) {
	s.mu.Lock()
	if !s.enabled || s.active {
		defer s.mu.Unlock()
		if s.active {
			return false, errors.New("bed rise already active")
		}
		return false, nil
	}

	// Reserve bed inspection before cancelling the print runner; concurrent
	// end requests must not resume it in the gap before the bed model loads.
	runCtx, cancel := context.WithCancel(context.Background())
	s.active, s.cancel, s.done, s.lastError, s.metrics = true, cancel, make(chan struct{}), "", metrics{}
	s.startedAt = time.Now()
	s.metrics.StartedAt = s.startedAt.UTC().Format(time.RFC3339Nano)
	startedAt, done := s.startedAt, s.done
	s.mu.Unlock()
	bedStarted := false
	defer func() {
		if !bedStarted {
			s.resumePrint()
		}
	}()
	if err := s.pausePrint(ctx); err != nil {
		cancel()
		s.finish(done, err)
		return false, err
	}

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
	bedStarted = true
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
	defer s.resumePrint()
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
	frame, _, _, _, err := s.nextFrame(ctx, false, s.config.CameraURL, s.config.CameraNV12URL)
	return frame, err
}

var errCameraUnavailable = errors.New("camera returned 503")

func (s *service) frameURL(ctx context.Context, cameraURL string, nv12 bool) ([]byte, error) {
	requestCtx, cancel := context.WithTimeout(ctx, s.config.cameraTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, cameraURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusServiceUnavailable {
		return nil, errCameraUnavailable
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("camera returned %d", res.StatusCode)
	}
	mediaType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	expectedType := "image/jpeg"
	maxSize := maxJPEG
	if nv12 {
		expectedType = "application/octet-stream"
		maxSize = nv12FrameSize
	}
	if mediaType != expectedType {
		return nil, fmt.Errorf("camera returned unexpected content type %q", mediaType)
	}
	if nv12 {
		// Read one extra byte to reject oversized frames without growing buffers.
		data := make([]byte, nv12FrameSize+1)
		n, err := io.ReadFull(res.Body, data)
		if err != io.ErrUnexpectedEOF || n != nv12FrameSize {
			return nil, errors.New("camera returned invalid frame size")
		}
		return data[:nv12FrameSize], nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(maxSize+1)))
	if err != nil || len(data) == 0 || len(data) > maxSize || (nv12 && len(data) != nv12FrameSize) {
		return nil, errors.New("camera returned invalid frame size")
	}
	return data, nil
}

func (s *service) notify(ctx context.Context) error {
	return s.notifyURL(ctx, s.config.ResultURL)
}

func (s *service) notifyURL(ctx context.Context, resultURL string) error {
	return s.postResult(ctx, s.client, resultURL, strings.NewReader("{}"))
}

func (s *service) postResult(ctx context.Context, client *http.Client, resultURL string, payload io.Reader) error {
	requestCtx, cancel := context.WithTimeout(ctx, s.config.resultTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, resultURL, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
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
	Enabled     bool              `json:"enabled"`
	Active      bool              `json:"active"`
	LastError   string            `json:"last_error,omitempty"`
	Metrics     metrics           `json:"metrics"`
	FailedPrint failedPrintStatus `json:"failed_print"`
	NoExtrusion noExtrusionStatus `json:"no_extrusion"`
}

func (s *service) status() status {
	s.mu.Lock()
	defer s.mu.Unlock()
	failed := s.printLast
	failed.Enabled = s.printEnabled
	failed.Available = s.failedPrintAvailable()
	failed.Active = s.printing != nil
	if s.printing != nil {
		failed = s.printing.status
		failed.Enabled = s.printEnabled
		failed.Available = s.failedPrintAvailable()
		failed.Active = true
		failed.Monitoring = s.printing.done != nil
	}
	failed.LastFrames = append([]frameTrace(nil), failed.LastFrames...)
	failed.PlannedMS = append([]int64(nil), failed.PlannedMS...)
	motion := s.noExtrusion
	if !s.motion.config.NoExtrusionEnabled {
		motion.State = "disabled"
	} else if motion.State == "" || (motion.State == "observing" &&
		time.Since(s.motionSeen).Seconds() > s.config.NoExtrusionMaxAge) {
		motion.State = "unknown"
	}
	return status{NoExtrusion: motion, Enabled: s.enabled, Active: s.active, LastError: s.lastError, Metrics: s.metrics, FailedPrint: failed}
}

func (s *service) featureState(feature string) (any, error) {
	switch feature {
	case "bed_debris":
		s.mu.Lock()
		enabled := s.enabled
		s.mu.Unlock()
		return map[string]any{"feature": feature, "available": true, "enabled": enabled}, nil
	case "failed_print":
		s.mu.Lock()
		available, enabled := s.failedPrintAvailable(), s.printEnabled
		s.mu.Unlock()
		return map[string]any{"feature": feature, "available": available, "enabled": available && enabled}, nil
	case "no_extrusion":
		s.mu.Lock()
		defer s.mu.Unlock()
		return map[string]any{"feature": feature, "available": s.motionCapable,
			"enabled": s.motion.config.NoExtrusionEnabled}, nil
	default:
		return nil, errors.New("unsupported feature")
	}
}

func (s *service) setFeature(ctx context.Context, feature string, enabled bool) (any, error) {
	s.featureMu.Lock()
	defer s.featureMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var err error
	switch feature {
	case "bed_debris":
		err = s.setEnabled(ctx, enabled)
	case "failed_print":
		err = s.setPrintEnabled(ctx, enabled)
	case "no_extrusion":
		err = s.setNoExtrusionEnabled(enabled)
	default:
		return nil, errors.New("unsupported feature")
	}
	if err != nil {
		return nil, err
	}
	return s.featureState(feature)
}

func (s *service) setEnabled(ctx context.Context, enabled bool) error {
	s.mu.Lock()
	if s.enabled == enabled {
		s.mu.Unlock()
		return nil
	}
	if err := saveFeatureSwitch(s.configPath, "enabled", enabled); err != nil {
		s.mu.Unlock()
		return err
	}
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
	_ = s.printEnd(ctx)
	_ = s.end(ctx)
}

func (s *service) failedPrintAvailable() bool {
	if s.config.PrintModelPath == "" || s.config.PrintResultURL == "" {
		return false
	}
	for _, ext := range []string{".param", ".bin"} {
		info, err := os.Stat(s.config.PrintModelPath + ext)
		if err != nil || !info.Mode().IsRegular() {
			return false
		}
	}
	return true
}
