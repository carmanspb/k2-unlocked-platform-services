package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sync/atomic"
	"time"
)

type monitorState struct {
	previousAt      time.Time
	previousRunner  processSample
	previousService processSample
	capture         *captureSession
	captureFull     bool
}

func (s *service) monitor(ctx context.Context, cancel context.CancelFunc, done chan struct{}, runner *modelRunner, startedAt time.Time, capture *captureSession) {
	state := monitorState{previousAt: time.Now(), capture: capture}
	state.previousRunner, _ = sampleProcess(runner.cmd.Process.Pid)
	state.previousService, _ = sampleProcess(os.Getpid())
	var loopErr error
	defer func() { s.finishMonitor(done, runner, startedAt, capture, loopErr) }()
	warnings := 0
	for number := 1; ctx.Err() == nil; number++ {
		jpeg, requestedAt, receivedAt, err := s.nextJPEG(ctx)
		if err != nil {
			if ctx.Err() == nil {
				loopErr = err
			}
			return
		}
		frame, err := s.processFrame(cancel, runner, &state, number, jpeg, requestedAt, receivedAt)
		if err != nil {
			if ctx.Err() == nil || errors.Is(err, errInferenceTimeout) {
				loopErr = err
			}
			return
		}
		s.sampleFrame(&state, runner, &frame)
		s.recordFrame(&state, frame)
		if frame.Score < s.config.Threshold {
			warnings = 0
			continue
		}
		warnings++
		if warnings == 2 {
			loopErr = s.reportDetection(ctx, startedAt, frame)
			if !s.config.ObserveOnly {
				return
			}
			warnings = 0
		}
	}
}

func (s *service) nextJPEG(ctx context.Context) ([]byte, time.Time, time.Time, error) {
	for attempt := 0; attempt < 3; attempt++ {
		requestedAt := time.Now()
		jpeg, err := s.frame(ctx)
		if err == nil {
			return jpeg, requestedAt, time.Now(), nil
		}
		if ctx.Err() != nil || attempt == 2 {
			return nil, time.Time{}, time.Time{}, err
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return nil, time.Time{}, time.Time{}, ctx.Err()
		}
	}
	return nil, time.Time{}, time.Time{}, errors.New("camera retry exhausted")
}

var errInferenceTimeout = errors.New("inference timed out")

func (s *service) processFrame(cancel context.CancelFunc, runner *modelRunner, state *monitorState, number int, jpeg []byte, requestedAt, receivedAt time.Time) (frameTrace, error) {
	frame := frameTrace{Number: number, JPEGBytes: len(jpeg),
		RequestedAt: requestedAt.UTC().Format(time.RFC3339Nano),
		ReceivedAt:  receivedAt.UTC().Format(time.RFC3339Nano),
		CameraMS:    receivedAt.Sub(requestedAt).Milliseconds()}
	if state.capture != nil && !state.captureFull {
		if number > s.config.CaptureMaxFrames {
			state.captureFull = true
			log.Printf("capture frame limit reached at %d; continuing inference", number-1)
		} else {
			captureStart := time.Now()
			name, err := state.capture.saveJPEG(number, jpeg)
			frame.CaptureMS = time.Since(captureStart).Milliseconds()
			if err != nil {
				state.captureFull = true
				log.Printf("capture disabled after JPEG write error: %v", err)
			} else {
				frame.JPEG = name
			}
		}
	}
	inferStart := time.Now()
	var timedOut atomic.Bool
	timer := time.AfterFunc(s.config.inferenceTimeout(), func() { timedOut.Store(true); cancel() })
	result, err := runner.infer(jpeg)
	timer.Stop()
	if timedOut.Load() {
		return frame, errInferenceTimeout
	}
	if err != nil {
		return frame, fmt.Errorf("infer: %w", err)
	}
	frame.ProcessedAt = time.Now().UTC().Format(time.RFC3339Nano)
	frame.InferenceMS = time.Since(inferStart).Milliseconds()
	frame.Score, frame.DecodeUS = result.score, result.decodeUS
	frame.PreprocessUS, frame.NetworkUS = result.preprocessUS, result.networkUS
	return frame, nil
}

func (s *service) sampleFrame(state *monitorState, runner *modelRunner, frame *frameTrace) {
	if state.capture == nil || state.captureFull {
		return
	}
	processedAt, _ := time.Parse(time.RFC3339Nano, frame.ProcessedAt)
	runnerSample, runnerErr := sampleProcess(runner.cmd.Process.Pid)
	serviceSample, serviceErr := sampleProcess(os.Getpid())
	if runnerErr == nil {
		frame.RunnerCPUPercent = cpuPercent(state.previousRunner, runnerSample,
			processedAt.Sub(state.previousAt), s.config.CPUTicksPerSecond)
		frame.RunnerRSSKB, frame.RunnerPeakRSSKB = runnerSample.rssKB, runnerSample.peakKB
		state.previousRunner = runnerSample
	}
	if serviceErr == nil {
		frame.ServiceCPUPercent = cpuPercent(state.previousService, serviceSample,
			processedAt.Sub(state.previousAt), s.config.CPUTicksPerSecond)
		frame.ServiceRSSKB, frame.ServicePeakRSSKB = serviceSample.rssKB, serviceSample.peakKB
		state.previousService = serviceSample
	}
	state.previousAt = processedAt
}

func (s *service) recordFrame(state *monitorState, frame frameTrace) {
	if state.capture != nil && !state.captureFull {
		if err := state.capture.record(frame); err != nil {
			state.captureFull = true
			log.Printf("capture disabled after metadata write error: %v", err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.metrics.Frames++
	s.metrics.LastScore = frame.Score
	s.metrics.CameraMS, s.metrics.InferenceMS = frame.CameraMS, frame.InferenceMS
	s.metrics.CameraTotalMS += frame.CameraMS
	s.metrics.InferenceTotalMS += frame.InferenceMS
	s.metrics.LastFrames = append(append([]frameTrace(nil), s.metrics.LastFrames...), frame)
	if len(s.metrics.LastFrames) > 2 {
		s.metrics.LastFrames = s.metrics.LastFrames[1:]
	}
	s.metrics.RunnerCPUPercent, s.metrics.ServiceCPUPercent = frame.RunnerCPUPercent, frame.ServiceCPUPercent
	if frame.RunnerPeakRSSKB > s.metrics.RunnerPeakRSSKB {
		s.metrics.RunnerPeakRSSKB = frame.RunnerPeakRSSKB
	}
	if frame.ServicePeakRSSKB > s.metrics.ServicePeakRSSKB {
		s.metrics.ServicePeakRSSKB = frame.ServicePeakRSSKB
	}
}

func (s *service) reportDetection(ctx context.Context, startedAt time.Time, frame frameTrace) error {
	s.mu.Lock()
	s.metrics.Alerts++
	s.metrics.DetectedAt = time.Now().UTC().Format(time.RFC3339Nano)
	s.metrics.DetectedMS = time.Since(startedAt).Milliseconds()
	s.metrics.AlertFrames = append([]frameTrace(nil), s.metrics.LastFrames...)
	detected := s.metrics
	s.mu.Unlock()
	log.Printf("bed debris detected: frame=%d score=%.4f elapsed_ms=%d camera_ms=%d inference_ms=%d",
		frame.Number, frame.Score, detected.DetectedMS, frame.CameraMS, frame.InferenceMS)
	if s.config.ObserveOnly {
		return nil
	}
	notifyStart := time.Now()
	s.mu.Lock()
	s.metrics.NotifyRequestedAt = notifyStart.UTC().Format(time.RFC3339Nano)
	s.mu.Unlock()
	err := s.notify(ctx)
	s.mu.Lock()
	s.metrics.NotifyMS = time.Since(notifyStart).Milliseconds()
	s.metrics.NotifyCompletedAt = time.Now().UTC().Format(time.RFC3339Nano)
	s.metrics.NotifyAccepted = err == nil
	if err != nil {
		s.metrics.NotifyError = err.Error()
	}
	notifyMS := s.metrics.NotifyMS
	s.mu.Unlock()
	log.Printf("bed debris notification: elapsed_ms=%d result_ms=%d error=%v",
		time.Since(startedAt).Milliseconds(), notifyMS, err)
	return err
}

func (s *service) finishMonitor(done chan struct{}, runner *modelRunner, startedAt time.Time, capture *captureSession, loopErr error) {
	runnerSample, _ := sampleProcess(runner.cmd.Process.Pid)
	serviceSample, _ := sampleProcess(os.Getpid())
	unloadStart := time.Now()
	runner.stop()
	s.mu.Lock()
	s.metrics.UnloadMS = time.Since(unloadStart).Milliseconds()
	s.metrics.DurationMS = time.Since(startedAt).Milliseconds()
	s.metrics.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if runnerSample.peakKB > s.metrics.RunnerPeakRSSKB {
		s.metrics.RunnerPeakRSSKB = runnerSample.peakKB
	}
	if serviceSample.peakKB > s.metrics.ServicePeakRSSKB {
		s.metrics.ServicePeakRSSKB = serviceSample.peakKB
	}
	completed := s.metrics
	s.mu.Unlock()
	if capture != nil {
		if err := capture.close(completed); err != nil && loopErr == nil {
			loopErr = fmt.Errorf("capture close: %w", err)
		}
	}
	log.Printf("bed rise stopped: frames=%d alerts=%d duration_ms=%d unload_ms=%d error=%v",
		completed.Frames, completed.Alerts, completed.DurationMS, completed.UnloadMS, loopErr)
	s.finish(done, loopErr)
}
