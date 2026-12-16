package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestMonitoringReportsAfterConsecutiveWarnings(t *testing.T) {
	var frames atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		frames.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
	}))
	defer camera.Close()
	result := make(chan struct{}, 1)
	moonraker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode result: %v", err)
		}
		if len(body) != 0 {
			t.Errorf("wrong event: %+v", body)
		}
		result <- struct{}{}
		_, _ = w.Write([]byte(`{"result":{"accepted":true}}`))
	}))
	defer moonraker.Close()

	dir := t.TempDir()
	runner := filepath.Join(dir, "fake-runner")
	// The first low logit resets the warning count. The next two are high.
	script := "#!/bin/sh\nprintf 'R\\000\\000\\000\\300\\000\\000\\000\\100\\000\\000\\000\\100'\nsleep 2\n"
	if err := os.WriteFile(runner, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: runner, ModelPath: filepath.Join(dir, "model"), CameraURL: camera.URL,
		ResultURL: moonraker.URL + "/debris",
		Threshold: 0.70, CameraTimeoutMS: 1000,
		ResultTimeoutMS: 1000, ModelLoadTimeoutMS: 1000, Enabled: true,
		CaptureDir: filepath.Join(dir, "capture"), CaptureMaxFrames: 10,
		CPUTicksPerSecond: 100}
	s := newService(c)
	started, err := s.start(context.Background())
	if err != nil || !started {
		t.Fatalf("start: %v, %v", started, err)
	}
	select {
	case <-result:
	case <-time.After(2 * time.Second):
		t.Fatal("no notification")
	}
	if frames.Load() != 3 {
		t.Fatalf("got %d frames; want 3", frames.Load())
	}
	deadline := time.Now().Add(2 * time.Second)
	for s.status().Active && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := s.end(context.Background()); err != nil || s.status().Active {
		t.Fatalf("end: %v, state %+v", err, s.status())
	}
	got := s.status().Metrics
	if got.StartedAt == "" || got.DetectedAt == "" || got.EndedAt == "" ||
		got.NotifyRequestedAt == "" || got.NotifyCompletedAt == "" ||
		!got.NotifyAccepted || got.NotifyError != "" ||
		got.DurationMS <= 0 || len(got.AlertFrames) != 2 ||
		got.AlertFrames[0].Number != 2 || got.AlertFrames[1].Number != 3 {
		t.Fatalf("missing alert timeline: %+v", got)
	}
	for i := 1; i <= 3; i++ {
		name := filepath.Join(got.CaptureDir, fmt.Sprintf("frame-%04d.jpeg", i))
		if _, err := os.Stat(name); err != nil {
			t.Fatalf("missing captured frame %d: %v", i, err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(got.CaptureDir, "frames.jsonl")); err != nil || bytes.Count(data, []byte{'\n'}) != 3 {
		t.Fatalf("incomplete frame metadata: %v, %d bytes", err, len(data))
	}
}

func TestRejectedNotificationIsNotReportedAsAccepted(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
	}))
	defer camera.Close()
	result := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"accepted":false}}`))
	}))
	defer result.Close()
	dir := t.TempDir()
	runner := filepath.Join(dir, "fake-runner")
	if err := os.WriteFile(runner, []byte("#!/bin/sh\nprintf 'R\\000\\000\\000\\100\\000\\000\\000\\100'\nsleep 2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: runner, ModelPath: filepath.Join(dir, "model"), CameraURL: camera.URL,
		ResultURL: result.URL, Threshold: 0.70, CameraTimeoutMS: 1000,
		ResultTimeoutMS: 1000, ModelLoadTimeoutMS: 1000, Enabled: true,
		CaptureDir: filepath.Join(dir, "capture")}
	s := newService(c)
	if started, err := s.start(context.Background()); err != nil || !started {
		t.Fatalf("start: %v, %v", started, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for s.status().Active && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	got := s.status().Metrics
	if got.Alerts != 1 || got.NotifyAccepted || got.NotifyError != "endpoint did not accept event" {
		t.Fatalf("rejected notification reported incorrectly: %+v", got)
	}
	data, err := os.ReadFile(filepath.Join(got.CaptureDir, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved metrics
	if err := json.Unmarshal(data, &saved); err != nil || saved.NotifyAccepted || saved.NotifyError != got.NotifyError {
		t.Fatalf("incorrect saved summary: %+v, %v", saved, err)
	}
}

func TestDisabledStartDoesNotLoadModel(t *testing.T) {
	s := newService(config{})
	started, err := s.start(context.Background())
	if err != nil || started || s.status().Active {
		t.Fatalf("disabled service started: %+v", s.status())
	}
}

func TestFeatureAvailabilityBelongsToPrintWatch(t *testing.T) {
	s := newService(config{})
	for _, test := range []struct {
		feature   string
		available bool
	}{
		{"bed_debris", true},
		{"failed_print", false},
	} {
		value, err := s.featureState(test.feature)
		if err != nil || value.(map[string]any)["available"] != test.available {
			t.Fatalf("feature %s: %+v, %v", test.feature, value, err)
		}
	}
}

func TestObserveOnlySuppressesNotification(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
	}))
	defer camera.Close()
	var notifications atomic.Int32
	result := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notifications.Add(1)
	}))
	defer result.Close()
	dir := t.TempDir()
	runner := filepath.Join(dir, "fake-runner")
	// Four logits of 2.0 should create two observed pairs.
	script := "#!/bin/sh\nprintf 'R\\000\\000\\000\\100\\000\\000\\000\\100\\000\\000\\000\\100\\000\\000\\000\\100'\nsleep 2\n"
	if err := os.WriteFile(runner, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: runner, ModelPath: filepath.Join(dir, "model"), CameraURL: camera.URL,
		ResultURL: result.URL, Threshold: 0.70, CameraTimeoutMS: 1000,
		ModelLoadTimeoutMS: 1000, Enabled: true, ObserveOnly: true,
		CaptureDir: filepath.Join(dir, "capture"), CaptureMaxFrames: 2}
	s := newService(c)
	if started, err := s.start(context.Background()); err != nil || !started {
		t.Fatalf("start: %v, %v", started, err)
	}
	deadline := time.Now().Add(time.Second)
	for s.status().Metrics.Frames < 4 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := s.end(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := s.status().Metrics; got.Frames != 4 || got.Alerts != 2 || notifications.Load() != 0 {
		t.Fatalf("observation: %+v, notifications %d", got, notifications.Load())
	}
	if files, err := filepath.Glob(filepath.Join(s.status().Metrics.CaptureDir, "frame-*.jpeg")); err != nil || len(files) != 2 {
		t.Fatalf("capture limit stopped inference or saved extra frames: %v, %v", files, err)
	}
}
