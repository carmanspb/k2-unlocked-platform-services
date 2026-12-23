package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type bufferCloser struct{ bytes.Buffer }

func (*bufferCloser) Close() error { return nil }

func TestNV12FetchAndDiagnosticJPEG(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xd9}
	raw := bytes.Repeat([]byte{128}, nv12FrameSize)
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/raw" {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(raw)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpeg)
	}))
	defer camera.Close()
	s := newService(config{CameraTimeoutMS: 1000})
	frame, nv12, _, _, err := s.nextFrame(context.Background(), false, camera.URL+"/jpeg", camera.URL+"/raw")
	if err != nil || !nv12 || !bytes.Equal(frame, raw) {
		t.Fatalf("raw frame: nv12=%t bytes=%d error=%v", nv12, len(frame), err)
	}
	frame, nv12, _, _, err = s.nextFrame(context.Background(), true, camera.URL+"/jpeg", camera.URL+"/raw")
	if err != nil || nv12 || !bytes.Equal(frame, jpeg) {
		t.Fatalf("capture JPEG: nv12=%t bytes=%d error=%v", nv12, len(frame), err)
	}
	frame, nv12, _, _, err = s.nextFrame(context.Background(), false, camera.URL+"/jpeg", camera.URL+"/missing")
	if err == nil || nv12 || len(frame) != 0 {
		t.Fatalf("missing NV12 route unexpectedly fell back: nv12=%t bytes=%d error=%v", nv12, len(frame), err)
	}
}

func TestNV12RejectsWrongLength(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(make([]byte, nv12FrameSize-1))
	}))
	defer camera.Close()
	s := newService(config{CameraTimeoutMS: 1000})
	if _, err := s.frameURL(context.Background(), camera.URL, true); err == nil {
		t.Fatal("accepted truncated NV12 frame")
	}
}

func TestRunnerNV12Framing(t *testing.T) {
	written := &bufferCloser{}
	r := &modelRunner{stdin: written, stdout: io.NopCloser(bytes.NewReader(make([]byte, 4)))}
	frame := make([]byte, nv12FrameSize)
	if _, err := r.infer(frame, true); err != nil {
		t.Fatal(err)
	}
	got := written.Bytes()
	if len(got) != 4+nv12FrameSize || binary.LittleEndian.Uint32(got[:4]) != uint32(nv12FrameSize)|nv12FrameFlag {
		t.Fatalf("wrong NV12 framing: bytes=%d header=%x", len(got), got[:4])
	}
}

func TestFailedPrintThresholdCapture(t *testing.T) {
	for _, test := range []struct {
		name         string
		confirmed    bool
		limit, saved int
		storageError bool
	}{
		{"unconfirmed", false, 2, 1, false},
		{"confirmed", true, 2, 2, false},
		{"frame-limit", true, 1, 1, false},
		{"unavailable-storage", true, 2, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := thresholdPrintFixture(t, test.confirmed, test.limit, test.storageError)
			if started, err := s.printStart(); !started || err != nil {
				t.Fatalf("start: %t, %v", started, err)
			}
			defer func() { _ = s.printEnd(context.Background()) }()
			if !s.layerStart() {
				t.Fatal("layer start rejected")
			}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				status := s.status().FailedPrint
				if status.Frames >= 2 && (!test.confirmed || status.NotifyAccepted) {
					break
				}
				time.Sleep(time.Millisecond)
			}
			if err := s.printEnd(context.Background()); err != nil {
				t.Fatal(err)
			}
			status := s.status().FailedPrint
			alerts := 0
			if test.confirmed {
				alerts = 1
			}
			if status.Active || status.Frames != 2 || status.Alerts != alerts || status.ThresholdCapturedFrames != test.saved {
				t.Fatalf("unexpected status: %+v", status)
			}
			if (status.ThresholdCaptureError != "") != (test.storageError || test.limit == 1) {
				t.Fatalf("unexpected capture error: %+v", status)
			}
			if test.saved > 0 {
				checkThresholdPrintFiles(t, status, test.saved)
			}
		})
	}
}

func thresholdPrintFixture(t *testing.T, confirmed bool, limit int, storageError bool) *service {
	t.Helper()
	dir := t.TempDir()
	runner, model := filepath.Join(dir, "runner"), filepath.Join(dir, "model")
	second := "\\000\\000\\000\\300"
	if confirmed {
		second = "\\000\\000\\000\\100"
	}
	script := "#!/bin/sh\nprintf R\nhead -c 345604 >/dev/null\nprintf '\\000\\000\\000\\100'\nhead -c 345604 >/dev/null\nprintf '" + second + "'\n"
	if err := os.WriteFile(runner, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".param", ".bin"} {
		if err := os.WriteFile(model+suffix, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var requests atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"result":{"accepted":true}}`))
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(bytes.Repeat([]byte{byte(requests.Add(1))}, nv12FrameSize))
	}))
	t.Cleanup(camera.Close)
	captureDir := filepath.Join(dir, "captures")
	if err := os.Mkdir(captureDir, 0700); err != nil {
		t.Fatal(err)
	}
	s := newService(config{
		RunnerPath: runner, PrintModelPath: model, PrintCameraNV12URL: camera.URL,
		PrintResultURL: camera.URL, PrintEnabled: true, PrintThreshold: 0.67, CaptureIntervalMS: 5000,
		PrintThresholdCaptureDir: captureDir, CaptureMaxFrames: limit,
		CameraTimeoutMS: 1000, PrintInferenceTimeoutMS: 1000, ModelLoadTimeoutMS: 1000, ResultTimeoutMS: 1000,
	})
	s.thresholdOpen = func(path string) (*thresholdCapture, error) {
		if storageError {
			return nil, fmt.Errorf("UDISK unavailable")
		}
		root, err := os.OpenRoot(path)
		if err != nil {
			return nil, err
		}
		return newThresholdCapture(root, path, func(*os.Root) (uint64, error) { return 1 << 30, nil })
	}
	return s
}

func checkThresholdPrintFiles(t *testing.T, status failedPrintStatus, count int) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(status.ThresholdCaptureDir, "*.nv12"))
	if err != nil || len(files) != count {
		t.Fatalf("saved frames: %v, %v", files, err)
	}
	for i, file := range files {
		data, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(data, bytes.Repeat([]byte{byte(i + 1)}, nv12FrameSize)) {
			t.Fatalf("incorrect saved input: bytes=%d, %v", len(data), err)
		}
	}
	if _, err := os.Stat(filepath.Join(status.ThresholdCaptureDir, "summary.json")); err != nil {
		t.Fatal(err)
	}
}

func TestNV12AlertCaptureSavesTriggerBytesAfterNotification(t *testing.T) {
	dir := t.TempDir()
	captureRoot := filepath.Join(dir, "alerts")
	runner := filepath.Join(dir, "runner")
	script := `#!/bin/sh
printf R
head -c 345604 >/dev/null
printf '\000\000\000\300'
head -c 345604 >/dev/null
printf '\000\000\000\100'
head -c 345604 >/dev/null
printf '\000\000\000\100'
`
	if err := os.WriteFile(runner, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/nv12" {
			t.Errorf("requested %s instead of NV12", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(bytes.Repeat([]byte{byte(requests.Add(1))}, nv12FrameSize))
	}))
	defer camera.Close()
	result := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(captureRoot); !os.IsNotExist(err) {
			t.Errorf("capture directory touched before notification: %v", err)
		}
		_, _ = io.WriteString(w, `{"result":{"accepted":true}}`)
	}))
	defer result.Close()
	s := newService(config{
		RunnerPath: runner, ModelPath: filepath.Join(dir, "weights"),
		CameraURL: camera.URL + "/jpeg", CameraNV12URL: camera.URL + "/nv12",
		AlertCaptureDir: captureRoot, ResultURL: result.URL, Enabled: true, Threshold: 0.75,
		CameraTimeoutMS: 1000, InferenceTimeoutMS: 1000, ModelLoadTimeoutMS: 1000, ResultTimeoutMS: 1000,
	})
	if started, err := s.start(context.Background()); err != nil || !started {
		t.Fatalf("start: %t, %v", started, err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for s.status().Active && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	status := s.status()
	captured := status.Metrics
	if status.Active || captured.Frames != 3 || !captured.NotifyAccepted || captured.AlertCaptureDir == "" {
		t.Fatalf("missing NV12 capture: %+v", status)
	}
	for i, name := range []string{"frame-0002.nv12", "frame-0003.nv12"} {
		data, err := os.ReadFile(filepath.Join(captured.AlertCaptureDir, name))
		if err != nil || !bytes.Equal(data, bytes.Repeat([]byte{byte(i + 2)}, nv12FrameSize)) {
			t.Fatalf("%s: wrong captured data: size=%d error=%v", name, len(data), err)
		}
	}
	data, err := os.ReadFile(filepath.Join(captured.AlertCaptureDir, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Threshold float64 `json:"threshold"`
		Metrics   metrics `json:"metrics"`
	}
	if err := json.Unmarshal(data, &summary); err != nil {
		t.Fatal(err)
	}
	frames := summary.Metrics.AlertFrames
	if summary.Threshold != 0.75 || !summary.Metrics.NotifyAccepted || len(frames) != 2 ||
		frames[0].Number != 2 || frames[1].Number != 3 || frames[0].Score < 0.75 || frames[1].Score < 0.75 {
		t.Fatalf("wrong capture metadata: %+v", summary)
	}
}
