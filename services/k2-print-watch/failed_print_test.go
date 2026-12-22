package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEqualLayerCaptureOffsets(t *testing.T) {
	for _, test := range []struct {
		seconds int
		want    []time.Duration
	}{
		{9, []time.Duration{0}},
		{10, []time.Duration{0, 5 * time.Second}},
		{13, []time.Duration{0, 4333 * time.Millisecond, 8666 * time.Millisecond}},
		{15, []time.Duration{0, 5 * time.Second, 10 * time.Second}},
	} {
		got := captureOffsets(time.Duration(test.seconds)*time.Second, 10*time.Second, 5*time.Second)
		for i := range got {
			got[i] = got[i].Truncate(time.Millisecond)
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Fatalf("%ds offsets = %v, want %v", test.seconds, got, test.want)
		}
	}
	if got := layerEstimate([]time.Duration{14 * time.Second, 9 * time.Second, 12 * time.Second}); got != 9*time.Second {
		t.Fatalf("conservative estimate = %v", got)
	}
}

func TestFailedPrintUnavailableWithoutModelPair(t *testing.T) {
	s := newService(config{PrintEnabled: true, PrintModelPath: filepath.Join(t.TempDir(), "missing"),
		PrintResultURL: "http://127.0.0.1/failed-print"})
	state, err := s.featureState("failed_print")
	if err != nil || state.(map[string]any)["available"] != false || state.(map[string]any)["enabled"] != false {
		t.Fatalf("missing model reported enabled: %v, %v", state, err)
	}
	if started, err := s.printStart(); err != nil || started {
		t.Fatalf("monitor started without model: %v, %v", started, err)
	}
}

func TestFailedPrintRecoversActiveJobFromKlipperStatus(t *testing.T) {
	var frames atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		frames.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
	}))
	defer camera.Close()
	alert := make(chan struct{}, 1)
	result := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		alert <- struct{}{}
		_, _ = w.Write([]byte(`{"result":{"accepted":true}}`))
	}))
	defer result.Close()
	dir := t.TempDir()
	model := filepath.Join(dir, "failed-print")
	for _, suffix := range []string{".param", ".bin"} {
		if err := os.WriteFile(model+suffix, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := `{"model_id":"failed-print","runtime_io":{"output_type":"failure_probability"}}`
	if err := os.WriteFile(model+"-manifest.json", []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	// Two probabilities of 0.875 must pass an explicit 0.75 override.
	runner := filepath.Join(dir, "runner")
	if err := os.WriteFile(runner, []byte("#!/bin/sh\nprintf 'R\\000\\000\\140\\077\\000\\000\\140\\077'\nsleep 2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: runner, PrintModelPath: model, PrintCameraURL: camera.URL,
		PrintResultURL: result.URL, PrintThreshold: 0.75, PrintEnabled: true,
		PrintCaptureDir: filepath.Join(dir, "captures"), CaptureMaxFrames: 10,
		CameraTimeoutMS: 1000, PrintInferenceTimeoutMS: 1000, ResultTimeoutMS: 1000,
		ModelLoadTimeoutMS: 1000, MinLayerMS: 10000, CaptureIntervalMS: 30}
	s := newService(c)
	a := &agent{service: s}
	preparing := rpcMessage{ID: []byte(`"chamber-light-subscribe"`),
		Result: []byte(`{"status":{"print_watch":{"print_active":false},"print_stats":{"state":"printing"}}}`)}
	if err := a.dispatch(c, preparing); err != nil || s.status().FailedPrint.Active {
		t.Fatalf("started during preparation: %v", err)
	}
	paused := rpcMessage{ID: []byte(`"chamber-light-subscribe"`),
		Result: []byte(`{"status":{"print_watch":{"print_active":true},"print_stats":{"state":"paused"}}}`)}
	if err := a.dispatch(c, paused); err != nil || s.status().FailedPrint.Active {
		t.Fatalf("started while paused: %v", err)
	}
	resumed := rpcMessage{Method: "notify_status_update",
		Params: []byte(`[{"print_stats":{"state":"printing"}},5]`)}
	if err := a.dispatch(c, resumed); err != nil || !s.status().FailedPrint.Monitoring {
		t.Fatalf("did not reattach to printing job: %v", err)
	}
	if err := a.dispatch(c, resumed); err != nil {
		t.Fatalf("duplicate update: %v", err)
	}
	select {
	case <-alert:
	case <-time.After(2 * time.Second):
		t.Fatal("failed-print alert not delivered")
	}
	if got := frames.Load(); got != 2 {
		t.Fatalf("confirmation used %d camera frames, want 2", got)
	}
	deadline := time.Now().Add(time.Second)
	for !s.status().FailedPrint.NotifyAccepted && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	complete := rpcMessage{Method: "notify_status_update",
		Params: []byte(`[{"print_stats":{"state":"complete"}},10]`)}
	if err := a.dispatch(c, complete); err != nil {
		t.Fatal(err)
	}
	got := s.status().FailedPrint
	if got.Active || got.LastScore != 0.875 || got.Frames != 2 || got.Alerts != 1 || !got.NotifyAccepted {
		t.Fatalf("failed-print status after end: %+v", got)
	}
	for _, name := range []string{"frame-0001.jpeg", "frame-0002.jpeg", "frames.jsonl", "summary.json"} {
		if _, err := os.Stat(filepath.Join(got.CaptureDir, name)); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}
}

func TestObserveOnlyContinuesAfterDetection(t *testing.T) {
	frames := make(chan struct{}, 4)
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(make([]byte, nv12FrameSize))
		frames <- struct{}{}
	}))
	defer camera.Close()
	var notifications atomic.Int32
	result := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notifications.Add(1)
		_, _ = w.Write([]byte(`{"result":{"accepted":true}}`))
	}))
	defer result.Close()
	dir := t.TempDir()
	model := filepath.Join(dir, "failed-print")
	for _, suffix := range []string{".param", ".bin"} {
		if err := os.WriteFile(model+suffix, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runner := filepath.Join(dir, "runner")
	if err := os.WriteFile(runner, []byte("#!/bin/sh\nprintf R\nfor i in 1 2 3 4; do dd bs=345604 count=1 iflag=fullblock of=/dev/null 2>/dev/null; printf '\\000\\000\\000\\100'; done\nsleep 2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: runner, PrintModelPath: model, PrintCameraNV12URL: camera.URL,
		PrintResultURL: result.URL, PrintThreshold: 0.7, PrintEnabled: true,
		PrintObserveOnly: true, CameraTimeoutMS: 1000, PrintInferenceTimeoutMS: 1000,
		ModelLoadTimeoutMS: 1000, MinLayerMS: 10000, CaptureIntervalMS: 5000}
	s := newService(c)
	if started, err := s.printStart(); err != nil || !started {
		t.Fatalf("start: %v, %v", started, err)
	}
	defer func() { _ = s.printEnd(context.Background()) }()
	for layer := 0; layer < 2; layer++ {
		if !s.layerStart() {
			t.Fatal("layer start rejected")
		}
		for frame := 0; frame < 2; frame++ {
			select {
			case <-frames:
			case <-time.After(time.Second):
				t.Fatalf("layer %d stopped after %d frames", layer+1, frame)
			}
		}
		deadline := time.Now().Add(time.Second)
		for s.status().FailedPrint.Alerts < layer+1 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	got := s.status().FailedPrint
	if got.Frames != 4 || got.Alerts != 2 || !got.Monitoring || notifications.Load() != 0 {
		t.Fatalf("observe-only status = %+v, notifications=%d", got, notifications.Load())
	}
}

func TestBedRiseTemporarilyReplacesPrintModel(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer camera.Close()
	dir := t.TempDir()
	model := filepath.Join(dir, "failed-print")
	for _, suffix := range []string{".param", ".bin"} {
		if err := os.WriteFile(model+suffix, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runner := filepath.Join(dir, "runner")
	if err := os.WriteFile(runner, []byte("#!/bin/sh\nprintf 'R'\nsleep 5\n"), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: runner, ModelPath: filepath.Join(dir, "bed"), PrintModelPath: model,
		CameraURL: camera.URL, PrintCameraURL: camera.URL, PrintResultURL: camera.URL,
		Enabled: true, PrintEnabled: true, CameraTimeoutMS: 1000,
		PrintInferenceTimeoutMS: 1000, ModelLoadTimeoutMS: 1000,
		MinLayerMS: 10000, CaptureIntervalMS: 5000}
	s := newService(c)
	if started, err := s.printStart(); err != nil || !started || !s.status().FailedPrint.Monitoring {
		t.Fatalf("print model did not load: %v, %v", started, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if started, err := s.start(ctx); err != nil || !started {
		t.Fatalf("bed model did not start: %v, %v", started, err)
	}
	if got := s.status(); !got.Active || got.FailedPrint.Monitoring {
		t.Fatalf("models overlapped: %+v", got)
	}
	if err := s.end(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.status(); got.Active || !got.FailedPrint.Monitoring {
		t.Fatalf("print model did not resume: %+v", got)
	}
	if err := s.printEnd(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestFailedPrintRetriesCamera503InSameSlot(t *testing.T) {
	var requests atomic.Int32
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(make([]byte, nv12FrameSize))
	}))
	defer camera.Close()
	alert := make(chan struct{}, 1)
	result := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"result":{"accepted":true}}`))
		alert <- struct{}{}
	}))
	defer result.Close()
	dir := t.TempDir()
	model := filepath.Join(dir, "failed-print")
	for _, suffix := range []string{".param", ".bin"} {
		if err := os.WriteFile(model+suffix, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runner := filepath.Join(dir, "runner")
	if err := os.WriteFile(runner, []byte("#!/bin/sh\nprintf R\nfor i in 1 2; do dd bs=345604 count=1 iflag=fullblock of=/dev/null 2>/dev/null; printf '\\000\\000\\000\\100'; done\nsleep 2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: runner, PrintModelPath: model, PrintCameraNV12URL: camera.URL,
		PrintResultURL: result.URL, PrintThreshold: 0.7, PrintEnabled: true,
		CameraTimeoutMS: 1000, PrintInferenceTimeoutMS: 1000, ResultTimeoutMS: 1000,
		ModelLoadTimeoutMS: 1000, MinLayerMS: 10000, CaptureIntervalMS: 5000}
	s := newService(c)
	if started, err := s.printStart(); err != nil || !started {
		t.Fatalf("start: %v, %v", started, err)
	}
	defer func() { _ = s.printEnd(context.Background()) }()
	s.layerStart()
	select {
	case <-alert:
	case <-time.After(2 * time.Second):
		t.Fatal("monitor did not recover before the next scheduled capture")
	}
	if requests.Load() != 3 {
		t.Fatalf("camera requests = %d, want failed request and two confirmation frames", requests.Load())
	}
}

func TestQueuedLayerReplacementDoesNotBlock(t *testing.T) {
	s := newService(config{})
	session := &printSession{events: make(chan layerEvent, 1), done: make(chan struct{})}
	s.printing = session
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-session.events:
				s.mu.Lock()
				s.mu.Unlock()
			case <-stop:
				return
			}
		}
	}()
	defer close(stop)
	finished := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			s.layerStart()
		}
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("queued layer replacement blocked")
	}
}

func fallbackAgent(t *testing.T) (*agent, <-chan struct{}) {
	t.Helper()
	frames := make(chan struct{}, 10)
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(make([]byte, nv12FrameSize))
		frames <- struct{}{}
	}))
	t.Cleanup(camera.Close)
	c, err := readConfig("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	c.PrintEnabled = true
	c.PrintCameraNV12URL = camera.URL
	c.PrintModelPath = filepath.Join(dir, "model")
	c.RunnerPath = filepath.Join(dir, "runner")
	c.CaptureIntervalMS = 100
	c.MinLayerMS = 300
	for _, ext := range []string{".param", ".bin"} {
		if err := os.WriteFile(c.PrintModelPath+ext, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(c.RunnerPath, []byte("#!/bin/sh\nprintf R\nfor i in 1 2 3 4 5 6 7 8; do dd bs=345604 count=1 iflag=fullblock of=/dev/null 2>/dev/null; printf '\\000\\000\\000\\000' || exit; done\nexec sleep 5\n"), 0755); err != nil {
		t.Fatal(err)
	}
	return &agent{service: newService(c)}, frames
}

func TestPrintWatchFallbackAndLayerHandoff(t *testing.T) {
	a, frames := fallbackAgent(t)
	c := a.service.config

	send := func(method string) {
		t.Helper()
		if err := a.dispatch(c, rpcMessage{Method: method}); err != nil {
			t.Fatal(err)
		}
	}
	waitFrame := func() {
		t.Helper()
		select {
		case <-frames:
		case <-time.After(time.Second):
			t.Fatal("missing camera request")
		}
	}
	if err := a.dispatch(c, rpcMessage{
		ID:     []byte(`"chamber-light-subscribe"`),
		Result: []byte(`{"status":{"print_watch":{"print_active":true},"print_stats":{"state":"printing","info":{"current_layer":3,"total_layer":22}}}}`),
	}); err != nil {
		t.Fatal(err)
	}
	defer a.service.printEnd(context.Background())
	waitFrame()
	waitFrame()
	if got := a.service.status().FailedPrint; got.Layers != 0 || !got.Monitoring {
		t.Fatalf("fallback: %+v", got)
	}
	layer := func(current int) {
		t.Helper()
		if err := a.dispatch(c, rpcMessage{
			Method: "notify_status_update",
			Params: []byte(fmt.Sprintf(`[{"print_stats":{"info":{"current_layer":%d,"total_layer":22}}},10]`, current)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	layer(4)
	waitFrame()
	layer(4)
	layer(3)
	if got := a.service.status().FailedPrint; got.Layers != 1 {
		t.Fatalf("layer: %+v", got)
	}
	select {
	case <-frames:
		t.Fatal("fallback continued during layer schedule")
	case <-time.After(150 * time.Millisecond):
	}
	waitFrame()
	waitFrame()
	if got := a.service.status().FailedPrint; got.Layers != 1 || got.Frames < 4 {
		t.Fatalf("stalled layer: %+v", got)
	}
	layer(5)
	waitFrame()
	if got := a.service.status().FailedPrint; got.Layers != 2 || got.LastLayerMS <= 0 {
		t.Fatalf("adaptive layer timing: %+v", got)
	}
	send("print_watch.print_end")
	if a.service.status().FailedPrint.Active {
		t.Fatal("print did not end")
	}
}

func TestFallbackTiming(t *testing.T) {
	start := time.Now()
	for _, tc := range []struct {
		name           string
		layer          layerEvent
		due, now, want time.Duration
	}{
		{"no layers", layerEvent{}, 5, 5, 10},
		{"short layer", layerEvent{started: start, estimate: 8 * time.Second}, 0, 0, 13},
		{"long layer", layerEvent{started: start, estimate: 15 * time.Second}, 10, 10, 20},
		{"slow inference", layerEvent{}, 5, 12, 17},
	} {
		got := nextFallback(start.Add(tc.now*time.Second), start.Add(tc.due*time.Second), tc.layer, 10*time.Second, 5*time.Second)
		if got.Sub(start) != tc.want*time.Second {
			t.Errorf("%s: got %v, want %ds", tc.name, got.Sub(start), tc.want)
		}
	}
}

func TestFailedPrintRecoversFromInferenceTimeout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first       string
		replacement string
		wantError   string
	}{
		{"consecutive timeouts", "printf R\nexec sleep 30", "printf R\nexec sleep 30",
			"inference timed out: frame=2 timeout_ms=100"},
		{"confirmation timeout", `printf 'R\000\000\140\077'` + "\nexec sleep 30", "printf R\nexec sleep 30",
			"inference timed out: frame=3 timeout_ms=100"},
		{"replacement load fails", "printf R\nexec sleep 30", "exit 7",
			"restart runner after inference timeout: model load failed"},
		{"recovers again after a successful frame", "printf R\nexec sleep 30",
			`printf 'R\000\000\000\077'` + "\nexec sleep 30", ""},
		{"print ends during replacement load", "printf R\nexec sleep 30", "exec sleep 30", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
			}))
			defer camera.Close()

			dir := t.TempDir()
			model := filepath.Join(dir, "failed-print")
			for _, suffix := range []string{".param", ".bin"} {
				if err := os.WriteFile(model+suffix, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			manifest := `{"model_id":"failed-print","runtime_io":{"output_type":"failure_probability"}}`
			if err := os.WriteFile(model+"-manifest.json", []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
			runner := filepath.Join(dir, "runner")
			script := "#!/bin/sh\nif [ -f \"$0.started\" ]; then\n: > \"$0.restarting\"\n" +
				tc.replacement + "\nelse\n: > \"$0.started\"\n" + tc.first + "\nfi\n"
			if err := os.WriteFile(runner, []byte(script), 0755); err != nil {
				t.Fatal(err)
			}

			s := newService(config{RunnerPath: runner, PrintModelPath: model,
				PrintCameraURL: camera.URL, PrintCaptureDir: filepath.Join(dir, "captures"), CaptureMaxFrames: 10,
				PrintResultURL: camera.URL, PrintThreshold: 0.75,
				PrintEnabled: true, CameraTimeoutMS: 1000, ModelLoadTimeoutMS: 30000,
				PrintInferenceTimeoutMS: 100, CaptureIntervalMS: 5000, MinLayerMS: 10000})
			if started, err := s.printStart(); err != nil || !started {
				t.Fatalf("print start = %v, %v", started, err)
			}
			t.Cleanup(func() { _ = s.printEnd(context.Background()) })
			s.mu.Lock()
			done := s.printing.done
			s.mu.Unlock()
			if !s.layerStart() {
				t.Fatal("layer start rejected")
			}

			switch tc.name {
			case "recovers again after a successful frame":
				for _, frame := range []int{2, 4} {
					waitForPrintState(t, func() bool {
						status := s.status().FailedPrint
						return status.Monitoring && status.LastError == "" &&
							len(status.LastFrames) > 0 && status.LastFrames[len(status.LastFrames)-1].Number == frame
					})
					if frame == 2 && !s.layerStart() {
						t.Fatal("layer start rejected after recovery")
					}
				}
			case "print ends during replacement load":
				waitForPrintState(t, func() bool {
					_, err := os.Stat(runner + ".restarting")
					return err == nil
				})
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := s.printEnd(ctx); err != nil {
					t.Fatalf("ending the print did not cancel model load: %v", err)
				}
			default:
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("monitoring did not stop after recovery failed")
				}
				status := s.status().FailedPrint
				if status.Monitoring || !strings.Contains(status.LastError, tc.wantError) {
					t.Fatalf("failed-print status after inference timeout: %+v, want %q", status, tc.wantError)
				}
			}
		})
	}
}

func waitForPrintState(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Print Watch recovery")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestFailedPrintConfirmationBoundary(t *testing.T) {
	// Adjacent wire float32 values straddle the configured decimal threshold.
	hit := float32(.67)
	below := math.Nextafter32(hit, 0)
	for _, tc := range []struct {
		name           string
		first, second  float32
		frames, alerts int
	}{
		{"below", below, hit, 1, 0},
		{"confirmation below", hit, below, 2, 0},
		{"confirmed", hit, hit, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := readConfig("config.cfg")
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
			}))
			defer camera.Close()
			dir := t.TempDir()
			c.PrintModelPath = filepath.Join(dir, "failed-print")
			c.RunnerPath = filepath.Join(dir, "runner")
			c.PrintCameraURL, c.PrintCameraNV12URL = camera.URL, ""
			c.PrintCaptureDir = filepath.Join(dir, "captures")
			c.PrintEnabled, c.PrintObserveOnly = true, true
			c.PrintResultURL = camera.URL
			for suffix, content := range map[string]string{".param": "fixture", ".bin": "fixture", "-manifest.json": `{"model_id":"failed-print","runtime_io":{"output_type":"failure_probability"}}`} {
				if err := os.WriteFile(c.PrintModelPath+suffix, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			script := "#!/bin/sh\nprintf 'R"
			for _, score := range []float32{tc.first, tc.second} {
				for _, b := range binary.LittleEndian.AppendUint32(nil, math.Float32bits(score)) {
					script += fmt.Sprintf("\\%03o", b)
				}
			}
			if err := os.WriteFile(c.RunnerPath, []byte(script+"'\nexec sleep 10\n"), 0755); err != nil {
				t.Fatal(err)
			}
			s := newService(c)
			if started, err := s.printStart(); err != nil || !started {
				t.Fatalf("start: %v %v", started, err)
			}
			defer func() { _ = s.printEnd(context.Background()) }()
			if !s.layerStart() {
				t.Fatal("layer rejected")
			}
			waitForPrintState(t, func() bool {
				status := s.status().FailedPrint
				return status.Frames >= tc.frames && status.Alerts >= tc.alerts
			})
			if err := s.printEnd(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := s.status().FailedPrint
			if got.Frames != tc.frames || int(calls.Load()) != tc.frames || got.Alerts != tc.alerts || got.LastError != "" {
				t.Fatalf("calls=%d status=%+v", calls.Load(), got)
			}
		})
	}
}
