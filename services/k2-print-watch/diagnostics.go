package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// FrameTrace contains only metadata; the NV12 input is stored separately on UDISK.
type frameTrace struct {
	Number            int     `json:"number"`
	FrameFormat       string  `json:"frame_format,omitempty"`
	FrameBytes        int     `json:"frame_bytes,omitempty"`
	ImageFile         string  `json:"image_file,omitempty"`
	RequestedAt       string  `json:"requested_at"`
	ReceivedAt        string  `json:"received_at"`
	ProcessedAt       string  `json:"processed_at,omitempty"`
	CameraMS          int64   `json:"camera_ms"`
	InferenceMS       int64   `json:"inference_ms"`
	DecodeUS          uint32  `json:"decode_us,omitempty"`
	PreprocessUS      uint32  `json:"preprocess_us,omitempty"`
	NetworkUS         uint32  `json:"network_us,omitempty"`
	Score             float64 `json:"score"`
	RunnerCPUPercent  float64 `json:"runner_cpu_percent,omitempty"`
	ServiceCPUPercent float64 `json:"service_cpu_percent,omitempty"`
	RunnerRSSKB       int64   `json:"runner_rss_kb,omitempty"`
	RunnerPeakRSSKB   int64   `json:"runner_peak_rss_kb,omitempty"`
	ServiceRSSKB      int64   `json:"service_rss_kb,omitempty"`
	ServicePeakRSSKB  int64   `json:"service_peak_rss_kb,omitempty"`
}

type processSample struct {
	ticks  uint64
	rssKB  int64
	peakKB int64
}

func sampleProcess(pid int) (processSample, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return processSample{}, err
	}
	closeParen := strings.LastIndexByte(string(data), ')')
	if closeParen < 0 {
		return processSample{}, fmt.Errorf("invalid proc stat for pid %d", pid)
	}
	fields := strings.Fields(string(data[closeParen+1:]))
	if len(fields) < 13 {
		return processSample{}, fmt.Errorf("short proc stat for pid %d", pid)
	}
	user, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return processSample{}, err
	}
	system, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return processSample{}, err
	}
	sample := processSample{ticks: user + system}
	status, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return sample, err
	}
	defer status.Close()
	scanner := bufio.NewScanner(status)
	for scanner.Scan() {
		line := scanner.Text()
		var target *int64
		switch {
		case strings.HasPrefix(line, "VmRSS:"):
			target = &sample.rssKB
		case strings.HasPrefix(line, "VmHWM:"):
			target = &sample.peakKB
		default:
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 {
			*target, _ = strconv.ParseInt(parts[1], 10, 64)
		}
	}
	return sample, scanner.Err()
}

func cpuPercent(previous, current processSample, elapsed time.Duration, ticksPerSecond int) float64 {
	if elapsed <= 0 || current.ticks < previous.ticks || ticksPerSecond <= 0 {
		return 0
	}
	return float64(current.ticks-previous.ticks) * float64(time.Second) * 100 /
		(float64(ticksPerSecond) * float64(elapsed))
}

func saveNV12Alert(base string, threshold float64, alert metrics, frames [2][]byte) (string, error) {
	if len(alert.AlertFrames) != len(frames) {
		return "", fmt.Errorf("expected %d bed debris alert frames, got %d", len(frames), len(alert.AlertFrames))
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, "bed-debris-alert-")
	if err != nil {
		return "", err
	}
	saved := false
	defer func() {
		if !saved {
			_ = os.RemoveAll(dir)
		}
	}()
	for i, data := range frames {
		name := fmt.Sprintf("frame-%04d.nv12", alert.AlertFrames[i].Number)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			return "", err
		}
	}
	summary := struct {
		Threshold float64 `json:"threshold"`
		Metrics   metrics `json:"metrics"`
	}{threshold, alert}
	data, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), data, 0600); err != nil {
		return "", err
	}
	saved = true
	return dir, nil
}
