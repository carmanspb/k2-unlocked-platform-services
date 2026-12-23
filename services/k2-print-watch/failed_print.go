package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"time"
)

const layerHistoryLimit = 4

type layerEvent struct {
	started  time.Time
	number   int
	estimate time.Duration
}

type failedPrintStatus struct {
	Available      bool         `json:"available"`
	Enabled        bool         `json:"enabled"`
	Active         bool         `json:"active"`
	Monitoring     bool         `json:"monitoring"`
	Layers         int          `json:"layers"`
	Frames         int          `json:"frames"`
	Alerts         int          `json:"alerts"`
	LastScore      float64      `json:"last_score"`
	LoadMS         int64        `json:"load_ms"`
	LastLayerMS    int64        `json:"last_layer_ms"`
	EstimateMS     int64        `json:"estimated_layer_ms"`
	PlannedMS      []int64      `json:"planned_capture_ms,omitempty"`
	LastFrames     []frameTrace `json:"last_frames,omitempty"`
	NotifyMS       int64        `json:"notify_ms,omitempty"`
	NotifyAccepted bool         `json:"notify_accepted"`
	LastError      string       `json:"last_error,omitempty"`
	CaptureDir     string       `json:"capture_dir,omitempty"`

	ThresholdCaptureDir     string `json:"threshold_capture_dir,omitempty"`
	ThresholdCaptureError   string `json:"threshold_capture_error,omitempty"`
	ThresholdCapturedFrames int    `json:"threshold_captured_frames"`
}

type printSession struct {
	status  failedPrintStatus
	layerAt time.Time
	history []time.Duration
	events  chan layerEvent
	cancel  context.CancelFunc
	done    chan struct{}
	capture *captureSession
	closing bool

	thresholdCapture        *thresholdCapture
	thresholdCaptureStopped bool
	frameNumber             int
}

// The last few completed layers bound the schedule. A short recent layer must
// not cause a capture just before the next layer-start capture.
func layerEstimate(history []time.Duration) time.Duration {
	if len(history) == 0 {
		return 0
	}
	estimate := history[0]
	for _, duration := range history[1:] {
		if duration < estimate {
			estimate = duration
		}
	}
	return estimate
}

// Offsets are equally spaced within the estimated layer; the predicted end
// is excluded because the next layer event provides that capture.
func captureOffsets(estimate, minimum, preferred time.Duration) []time.Duration {
	if estimate < minimum || preferred <= 0 {
		return []time.Duration{0}
	}
	best, distance := 0, math.MaxFloat64
	for intervals := 2; intervals <= 1000; intervals++ {
		spacing := float64(estimate) / float64(intervals)
		if spacing < float64(preferred)*0.8 {
			break
		}
		if spacing > float64(preferred)*1.2 {
			continue
		}
		if delta := math.Abs(spacing - float64(preferred)); delta < distance {
			best, distance = intervals, delta
		}
	}
	if best == 0 {
		return []time.Duration{0}
	}
	offsets := make([]time.Duration, best)
	for i := range offsets {
		offsets[i] = time.Duration(int64(estimate) * int64(i) / int64(best))
	}
	return offsets
}

func (s *service) printStart() (bool, error) {
	s.setPrintEligible(true)
	return s.ensurePrintMonitoring()
}

func (s *service) setPrintEligible(eligible bool) {
	s.mu.Lock()
	s.printEligible = eligible
	s.mu.Unlock()
}

func (s *service) ensurePrintMonitoring() (bool, error) {
	s.mu.Lock()
	if !s.printEligible || !s.printEnabled || !s.failedPrintAvailable() {
		s.mu.Unlock()
		return false, nil
	}
	if session := s.printing; session != nil {
		restart := session.done == nil && !session.closing && !s.active
		s.mu.Unlock()
		if !restart {
			return false, nil
		}
		return true, s.startPrintRunner(session)
	}
	session := &printSession{events: make(chan layerEvent, 1)}
	if s.config.PrintCaptureDir != "" {
		capture, err := newCaptureSessionNamed(s.config.PrintCaptureDir, "print-")
		if err != nil {
			s.mu.Unlock()
			return false, err
		}
		session.capture = capture
		session.status.CaptureDir = capture.dir
	}
	s.printing = session
	bedActive := s.active
	s.mu.Unlock()
	if bedActive {
		return true, nil
	}
	if err := s.startPrintRunner(session); err != nil {
		s.mu.Lock()
		owned := s.printing == session
		if owned {
			s.printing = nil
			s.printLast = session.status
		}
		s.mu.Unlock()
		if owned && session.capture != nil {
			_ = session.capture.close(session.status)
		}
		return false, err
	}
	return true, nil
}

func (s *service) startPrintRunner(session *printSession) error {
	s.mu.Lock()
	if s.printing != session || session.closing || session.done != nil || s.active || !s.printEnabled {
		s.mu.Unlock()
		return nil
	}
	// Reserve ownership before loading so cancellation also covers startup.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	session.cancel, session.done = cancel, done
	s.mu.Unlock()
	runnerCtx, cancelRunner := context.WithCancel(ctx)
	started := time.Now()
	runner, err := s.loadPrintRunner(runnerCtx)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cancelRunner()
		cancel()
		if runner != nil {
			runner.stop()
		}
		s.mu.Lock()
		session.status.LastError = err.Error()
		s.mu.Unlock()
		s.releasePrintRunner(session, done)
		return err
	}
	s.mu.Lock()
	session.status.LoadMS = time.Since(started).Milliseconds()
	s.mu.Unlock()
	log.Printf("failed print model loaded: load_ms=%d", time.Since(started).Milliseconds())
	go s.monitorPrint(ctx, session, runner, cancelRunner, done)
	return nil
}

func (s *service) releasePrintRunner(session *printSession, done chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if session.done == done {
		session.done, session.cancel = nil, nil
	}
	close(done)
}

func (s *service) loadPrintRunner(ctx context.Context) (*modelRunner, error) {
	c := s.config
	c.ModelPath = c.PrintModelPath
	return startRunner(ctx, c)
}

func (s *service) layerStart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.printing
	if session == nil || session.closing {
		return false
	}
	now := time.Now()
	if !session.layerAt.IsZero() {
		completed := now.Sub(session.layerAt)
		session.history = append(session.history, completed)
		session.status.LastLayerMS = completed.Milliseconds()
		log.Printf("failed print completed layer: number=%d duration_ms=%d",
			session.status.Layers, completed.Milliseconds())
		if len(session.history) > layerHistoryLimit {
			session.history = session.history[1:]
		}
	}
	session.layerAt = now
	session.status.Layers++
	event := layerEvent{started: now, number: session.status.Layers, estimate: layerEstimate(session.history)}
	if session.done != nil {
		select {
		case session.events <- event:
		default:
			select {
			case <-session.events:
			default:
			}
			select {
			case session.events <- event:
			default:
			}
		}
	}
	return true
}

func (s *service) printEnd(ctx context.Context) error {
	s.setPrintEligible(false)
	return s.stopPrintSession(ctx)
}

func (s *service) stopPrintSession(ctx context.Context) error {
	s.mu.Lock()
	session := s.printing
	if session == nil {
		s.mu.Unlock()
		return nil
	}
	session.closing = true
	cancel, done := session.cancel, session.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-ctx.Done():
			go func() {
				<-done
				s.closePrintSession(session)
			}()
			return ctx.Err()
		}
	}
	return s.closePrintSession(session)
}

func (s *service) closePrintSession(session *printSession) error {
	s.mu.Lock()
	if s.printing != session {
		s.mu.Unlock()
		return nil
	}
	s.printing = nil
	s.printLast = session.status
	s.mu.Unlock()
	var err error
	if session.capture != nil {
		err = session.capture.close(session.status)
	}
	if session.thresholdCapture != nil {
		summary := struct {
			Threshold float64           `json:"threshold"`
			Status    failedPrintStatus `json:"status"`
		}{s.config.PrintThreshold, session.status}
		err = errors.Join(err, session.thresholdCapture.close(summary))
	}
	return err
}

func (s *service) pausePrint(ctx context.Context) error {
	s.mu.Lock()
	var cancel context.CancelFunc
	var done chan struct{}
	if s.printing != nil {
		cancel, done = s.printing.cancel, s.printing.done
	}
	s.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *service) resumePrint() {
	s.mu.Lock()
	session := s.printing
	s.mu.Unlock()
	if session != nil {
		if err := s.startPrintRunner(session); err != nil {
			log.Printf("failed print model resume failed: %v", err)
		}
	}
}

func (s *service) setPrintEnabled(ctx context.Context, enabled bool) error {
	s.mu.Lock()
	if enabled && !s.failedPrintAvailable() {
		s.mu.Unlock()
		return nil
	}
	if s.printEnabled == enabled {
		s.mu.Unlock()
		if enabled {
			return s.enableCurrentPrint(ctx)
		}
		return nil
	}
	if err := saveFeatureSwitch(s.configPath, "failed_print_enabled", enabled); err != nil {
		s.mu.Unlock()
		return err
	}
	s.printEnabled = enabled
	s.mu.Unlock()
	if !enabled {
		return s.stopPrintSession(ctx)
	}
	return s.enableCurrentPrint(ctx)
}

func (s *service) enableCurrentPrint(ctx context.Context) error {
	s.mu.Lock()
	eligible := s.printEligible
	s.mu.Unlock()
	if eligible && s.config.MoonrakerSocket != "" {
		if err := restorePrintLight(ctx, s.config.MoonrakerSocket); err != nil {
			return err
		}
	}
	_, err := s.ensurePrintMonitoring()
	return err
}

// Keep the interval anchored to the scheduled capture, skipping missed ticks.
// Leave the predicted layer boundary to the next layer-start notification.
func nextFallback(now, due time.Time, layer layerEvent, minimum, interval time.Duration) time.Time {
	next := due.Add(interval)
	if !layer.started.IsZero() {
		resume := layer.started.Add(max(minimum, layer.estimate+interval))
		if resume.After(next) {
			next = resume
		}
	}
	if !next.After(now) {
		return now.Add(interval)
	}
	return next
}

func (s *service) monitorPrint(ctx context.Context, session *printSession, runner *modelRunner, cancelRunner context.CancelFunc, done chan struct{}) {
	defer func() {
		cancelRunner()
		if runner != nil {
			runner.stop()
		}
		s.releasePrintRunner(session, done)
		log.Printf("failed print model unloaded")
	}()
	interval := time.Duration(s.config.CaptureIntervalMS) * time.Millisecond
	minimum := time.Duration(s.config.MinLayerMS) * time.Millisecond
	due := time.Now().Add(interval)
	timer := time.NewTimer(interval)
	defer timer.Stop()
	var current layerEvent
	var remaining []time.Duration
	var retryAt time.Time
	retryDelay := min(30*time.Second, max(time.Second, interval))
	state := &monitorState{capture: session.capture, previousAt: time.Now()}
	if session.capture != nil {
		state.previousRunner, _ = sampleProcess(runner.cmd.Process.Pid)
		state.previousService, _ = sampleProcess(os.Getpid())
	}
	restarted := false
	recoverFrame := func(phase string, err error) bool {
		timedOut := errors.Is(err, errInferenceTimeout)
		if ctx.Err() != nil {
			return false
		}
		s.mu.Lock()
		session.status.LastError = err.Error()
		s.mu.Unlock()
		log.Printf("failed print %s failed: number=%d error=%v", phase, session.frameNumber, err)
		if !timedOut {
			return false
		}
		if restarted {
			log.Printf("failed print monitoring stopped: replacement runner timed out before processing a frame")
			return false
		}

		restarted = true
		cancelRunner()
		runner.stop()
		runner = nil
		if ctx.Err() != nil {
			return false
		}
		log.Printf("failed print restarting runner after inference timeout: frame=%d", session.frameNumber)
		runnerCtx, cancel := context.WithCancel(ctx)
		cancelRunner = cancel
		started := time.Now()
		runner, err = s.loadPrintRunner(runnerCtx)
		if ctx.Err() != nil {
			return false
		}
		if err != nil {
			err = fmt.Errorf("restart runner after inference timeout: %w", err)
			s.mu.Lock()
			session.status.LastError = err.Error()
			s.mu.Unlock()
			log.Printf("failed print monitoring stopped: %v", err)
			return false
		}

		loadMS := time.Since(started).Milliseconds()
		s.mu.Lock()
		session.status.LoadMS = loadMS
		s.mu.Unlock()
		if state.capture != nil {
			state.previousRunner, _ = sampleProcess(runner.cmd.Process.Pid)
			state.previousService, _ = sampleProcess(os.Getpid())
			state.previousAt = time.Now()
		}
		log.Printf("failed print runner restarted: load_ms=%d", loadMS)
		due = time.Now()
		timer.Reset(0)
		return true
	}
	applyLayer := func(event layerEvent) {
		current = event
		offsets := captureOffsets(event.estimate, minimum, interval)
		remaining = offsets[1:]
		due = event.started
		planned := make([]int64, len(offsets))
		for i, offset := range offsets {
			planned[i] = offset.Milliseconds()
		}
		s.mu.Lock()
		session.status.EstimateMS = event.estimate.Milliseconds()
		session.status.PlannedMS = planned
		s.mu.Unlock()
		log.Printf("failed print layer: number=%d estimated_ms=%d planned_ms=%v",
			event.number, event.estimate.Milliseconds(), planned)
		timer.Reset(0)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-session.events:
			applyLayer(event)
		case <-timer.C:
			select {
			case event := <-session.events:
				applyLayer(event)
				continue
			default:
			}
			if due.Equal(current.started) || time.Since(due) < interval {
				frame, err := s.printFrame(ctx, session, runner, cancelRunner, state)
				if err != nil {
					if recoverFrame("frame", err) {
						continue
					}
					if !errors.Is(err, errCameraFrame) {
						return
					}
				} else {
					restarted = false
					select {
					case event := <-session.events:
						applyLayer(event)
						continue
					default:
					}
				}
				if err == nil && frame.Score >= s.config.PrintThreshold {
					confirm, err := s.printFrame(ctx, session, runner, cancelRunner, state)
					if err != nil {
						if recoverFrame("confirmation", err) {
							continue
						}
						if !errors.Is(err, errCameraFrame) {
							return
						}
					}
					if err == nil && confirm.Score >= s.config.PrintThreshold && !time.Now().Before(retryAt) {
						accepted := s.printAlert(ctx, session)
						if !s.config.PrintObserveOnly && accepted {
							return
						}
						if !s.config.PrintObserveOnly && !accepted {
							retryAt = time.Now().Add(retryDelay)
							retryDelay = min(30*time.Second, 2*retryDelay)
						}
					}
				}
			}
			if len(remaining) > 0 {
				due = current.started.Add(remaining[0])
				remaining = remaining[1:]
			} else {
				due = nextFallback(time.Now(), due, current, minimum, interval)
			}
			timer.Reset(time.Until(due))
		}
	}
}

var errCameraFrame = errors.New("camera frame unavailable")

func (s *service) printFrame(ctx context.Context, session *printSession, runner *modelRunner, cancelRunner context.CancelFunc, state *monitorState) (frameTrace, error) {
	session.frameNumber++
	number := session.frameNumber
	// A snapshot decoder can return 503 for an incomplete frame. Try one
	// fresh frame within the original capture budget before skipping this slot.
	captureCtx, cancelCapture := context.WithTimeout(ctx, s.config.cameraTimeout())
	frameData, nv12, requestedAt, receivedAt, err := s.nextFrame(captureCtx, session.capture != nil,
		s.config.PrintCameraURL, s.config.PrintCameraNV12URL)
	if errors.Is(err, errCameraUnavailable) && captureCtx.Err() == nil {
		frameData, nv12, requestedAt, receivedAt, err = s.nextFrame(captureCtx, session.capture != nil,
			s.config.PrintCameraURL, s.config.PrintCameraNV12URL)
	}
	cancelCapture()
	if err != nil {
		return frameTrace{}, fmt.Errorf("%w: %v", errCameraFrame, err)
	}
	frame, err := s.processFrame(cancelRunner, runner, state, number, frameData, nv12,
		requestedAt, receivedAt, time.Duration(s.config.PrintInferenceTimeoutMS)*time.Millisecond)
	if err != nil {
		return frame, err
	}
	s.sampleFrame(state, runner, &frame)
	if s.config.PrintThresholdCaptureDir != "" && !session.thresholdCaptureStopped && frame.Score >= s.config.PrintThreshold {
		if err := s.recordPrintThresholdFrame(session, frame, frameData); err != nil {
			session.thresholdCaptureStopped = true
			s.mu.Lock()
			session.status.ThresholdCaptureError = err.Error()
			s.mu.Unlock()
			log.Printf("failed print threshold capture stopped; continuing inference: frame=%d error=%v", number, err)
		}
	}
	if state.capture != nil && !state.captureFull {
		if err := state.capture.record(frame); err != nil {
			state.captureFull = true
			log.Printf("failed print capture disabled: %v", err)
		}
	}
	s.mu.Lock()
	session.status.Frames++
	session.status.LastScore = frame.Score
	session.status.LastError = ""
	session.status.LastFrames = append(session.status.LastFrames, frame)
	if len(session.status.LastFrames) > 2 {
		session.status.LastFrames = session.status.LastFrames[1:]
	}
	s.mu.Unlock()
	log.Printf("failed print frame: number=%d score=%.4f camera_ms=%d inference_ms=%d",
		number, frame.Score, frame.CameraMS, frame.InferenceMS)
	return frame, nil
}

func (s *service) recordPrintThresholdFrame(session *printSession, frame frameTrace, data []byte) error {
	if session.thresholdCapture == nil {
		capture, err := s.thresholdOpen(s.config.PrintThresholdCaptureDir)
		if err != nil {
			return err
		}
		session.thresholdCapture = capture
		s.mu.Lock()
		session.status.ThresholdCaptureDir = capture.dir
		s.mu.Unlock()
	}
	if err := session.thresholdCapture.recordInput(frame, data, s.config.CaptureMaxFrames); err != nil {
		return err
	}
	s.mu.Lock()
	session.status.ThresholdCapturedFrames++
	s.mu.Unlock()
	return nil
}

func (s *service) printAlert(ctx context.Context, session *printSession) bool {
	s.mu.Lock()
	session.status.Alerts++
	s.mu.Unlock()
	if s.config.PrintObserveOnly {
		return true
	}
	started := time.Now()
	err := s.notifyURL(ctx, s.config.PrintResultURL)
	s.mu.Lock()
	session.status.NotifyMS = time.Since(started).Milliseconds()
	session.status.NotifyAccepted = err == nil
	if err != nil {
		session.status.LastError = err.Error()
	} else {
		session.status.LastError = ""
	}
	s.mu.Unlock()
	log.Printf("failed print notification: result_ms=%d error=%v", time.Since(started).Milliseconds(), err)
	return err == nil
}
