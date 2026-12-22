package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSubscriptionDeltas(t *testing.T) {
	var s stats
	for _, tc := range []struct {
		raw     string
		changed bool
	}{
		{`{"print_stats":{"filename":"x","state":"printing","info":{"current_layer":null,"total_layer":null}}}`, true},
		{`{"virtual_sdcard":{"progress":0.1}}`, true},
		{`{"virtual_sdcard":{"progress":0.101}}`, false},
		{`{"print_stats":{"info":{"total_layer":300,"current_layer":12}}}`, true},
		{`{"virtual_sdcard":{"progress":0.3}}`, false},
		{`{"print_stats":{"state":"paused"}}`, true},
	} {
		changed, err := s.merge(json.RawMessage(tc.raw), defaults)
		if err != nil || changed != tc.changed {
			t.Fatalf("%s: %v %v", tc.raw, changed, err)
		}
	}
	if s.Filename != "x" || s.State != "paused" || s.Info.Current != 12 {
		t.Fatal(s)
	}
}
func newRecorder(t *testing.T) *recorder {
	t.Helper()
	r := &recorder{config: defaults, ctx: context.Background(), dir: t.TempDir(), out: t.TempDir(), socket: filepath.Join(t.TempDir(), "cam"), enabled: func() bool { return true }, render: make(chan struct{}, 1)}
	r.config.minimumPrintDuration = 0
	t.Cleanup(r.stop)
	return r
}
func camera(t *testing.T, r *recorder, frame []byte) {
	t.Helper()
	l, err := net.Listen("unix", r.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			binary.Write(conn, binary.BigEndian, uint32(len(frame)))
			conn.Write(frame)
			conn.Close()
		}
	}()
}
func TestCaptureRetryAndRecovery(t *testing.T) {
	r := newRecorder(t)
	s := stats{Filename: "part.gcode", State: "printing", Started: true, Info: &layers{0, 300}}
	r.update(s)
	if r.active != nil {
		t.Fatal("captured before the first layer")
	}
	s.Started = false
	s.Info = &layers{1, 300}
	r.update(s)
	if r.active != nil {
		t.Fatal("layer metadata triggered capture during preparation")
	}
	camera(t, r, []byte("frame"))
	s.Started = true
	s.Info = &layers{3, 300}
	r.update(s)
	<-r.done
	if r.active.Count != 1 {
		t.Fatal("capture missing")
	}
	r.update(s)
	if r.cancel != nil {
		t.Fatal("duplicate")
	}
	s.State = "paused"
	r.update(s)
	path := r.active.path
	r.active = nil
	r.recover()
	if r.active == nil || r.active.Last != 3 {
		t.Fatal("recovery failed")
	}
	s.State = "cancelled"
	r.update(s)
	if j, err := readJob(filepath.Join(r.dir, "ready-"+filepath.Base(path))); err != nil || j.Count != 1 {
		t.Fatalf("cancel did not queue saved frame: %v", err)
	}
}
func TestOverlappingPrintAndFinalization(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable")
	}
	frame, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=s=64x64", "-frames:v", "1", "-c:v", "libx264", "-threads", "1", "-f", "h264", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	r := newRecorder(t)
	camera(t, r, frame)
	s := stats{Filename: "first.gcode", State: "printing", Progress: 1, Started: true}
	r.update(s)
	<-r.done
	s.Progress = 2
	r.update(s)
	<-r.done
	s.State = "error"
	r.update(s)
	if len(r.render) != 1 {
		t.Fatal("missing render request")
	}
	done := make(chan bool, 1)
	go func() { done <- r.processQueue() }()
	s.Filename = "second.gcode"
	s.State = "printing"
	s.Progress = 1
	r.update(s)
	<-r.done
	select {
	case retry := <-done:
		if retry {
			t.Fatal("remux failed")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timeout")
	}
	if r.active.Count != 1 {
		t.Fatal("next recording blocked")
	}
	files, _ := filepath.Glob(filepath.Join(r.out, "first-*.mp4"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	if err := exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", files[0], "-f", "null", "-").Run(); err != nil {
		t.Fatal(err)
	}
	dirs, _ := os.ReadDir(r.dir)
	if len(dirs) != 1 || dirs[0].Name() != filepath.Base(r.active.path) {
		t.Fatal("wrong scratch cleanup")
	}
}

func TestDisabledAndIncompleteCapture(t *testing.T) {
	r := newRecorder(t)
	r.enabled = func() bool { return false }
	s := stats{Filename: "part", State: "printing", Started: true, Info: &layers{1, 30}}
	r.update(s)
	if r.active != nil {
		t.Fatal("disabled recorder created a job")
	}
	r.enabled = func() bool { return true }
	r.update(s)
	<-r.done
	if r.active.Count != 0 {
		t.Fatal("missing camera accepted")
	}
	s.State = "complete"
	r.update(s)
	entries, err := os.ReadDir(r.dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("empty job not cleaned", err)
	}
}

func TestFailedRenderPreservesInput(t *testing.T) {
	r := newRecorder(t)
	dir, err := os.MkdirTemp(r.dir, "ready-job-")
	if err != nil {
		t.Fatal(err)
	}
	j := job{path: dir, Filename: "part.gcode"}
	if err = j.appendFrame(sample{layer: 1}, []byte("sample")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if !r.processQueue() {
		t.Fatal("missing retry")
	}
	if _, err = readJob(dir); err != nil {
		t.Fatal("lost source", err)
	}
}

func TestProgressCaptureStartsAfterPreparationAndContinuesAfterPause(t *testing.T) {
	r := newRecorder(t)
	r.config.maxCaptureMiB = 1
	r.metadata = func(string) (printMetadata, error) {
		return printMetadata{Layers: 100}, nil
	}
	camera(t, r, []byte("frame"))
	var s stats
	update := func(raw string) {
		t.Helper()
		changed, err := s.merge(json.RawMessage(raw), defaults)
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			r.update(s)
		}
	}
	update(`{"print_stats":{"filename":"part.gcode","state":"printing","print_duration":0},"virtual_sdcard":{"progress":0.05}}`)
	if r.active != nil {
		t.Fatal("captured during preparation")
	}
	update(`{"print_stats":{"print_duration":0.1}}`)
	if r.done == nil {
		t.Fatal("no progress fallback capture after preparation")
	}
	<-r.done
	if r.active.Count != 1 {
		t.Fatal("no first frame after preparation")
	}
	update(`{"print_stats":{"state":"paused"},"virtual_sdcard":{"progress":0.1}}`)
	update(`{"virtual_sdcard":{"progress":0.2}}`)
	if r.active.Count != 1 || r.cancel != nil || !r.paused {
		t.Fatal("capture did not pause")
	}
	update(`{"print_stats":{"state":"printing"}}`)
	<-r.done
	if r.active.Count != 2 || r.paused {
		t.Fatal("capture did not resume")
	}
	path := filepath.Base(r.active.path)
	update(`{"print_stats":{"state":"standby","filename":""}}`)
	if j, err := readJob(filepath.Join(r.dir, "ready-"+path)); err != nil || j.Count != 2 {
		t.Fatalf("interrupted job did not retain its frames: %v", err)
	}
}

func TestCaptureEnabledReportsUnexpectedMarker(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if enabled, err := captureEnabled(root); enabled || err != nil {
		t.Fatalf("missing marker: enabled=%t, error=%v", enabled, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, enableMarker), 0700); err != nil {
		t.Fatal(err)
	}
	if enabled, err := captureEnabled(root); enabled || err == nil {
		t.Fatalf("invalid marker: enabled=%t, error=%v", enabled, err)
	}
}

func TestLayerAndTimedBudgets(t *testing.T) {
	r := newRecorder(t)
	r.metadata = func(string) (printMetadata, error) {
		return printMetadata{Layers: 8, Seconds: 60}, nil
	}
	camera(t, r, []byte("frame"))
	s := stats{Filename: "plate.gcode", State: "printing", Started: true, Info: &layers{1, 6}, Elapsed: 1}
	update := func(elapsed float64, layer, layers, extras int) {
		t.Helper()
		s.Elapsed = elapsed
		s.Info.Current = layer
		r.update(s)
		if r.cancel != nil {
			<-r.done
		}
		if r.active.LayerFrames != layers || r.active.ExtraFrames != extras {
			t.Fatalf("at %.0fs, layer %d: got %d layer and %d extra frames, want %d and %d",
				elapsed, layer, r.active.LayerFrames, r.active.ExtraFrames, layers, extras)
		}
	}
	update(1, 1, 1, 0)
	if r.active.Plan.LayerFrames != 6 || r.active.Plan.ExtraFrames != 2 {
		t.Fatalf("wrong initial budgets: %+v", r.active.Plan)
	}
	update(30, 1, 1, 0)
	update(31, 1, 1, 1)
	update(34, 2, 2, 1)
	update(63, 2, 2, 1)
	update(64, 2, 2, 2)
	update(94, 2, 2, 2)
	update(95, 3, 3, 2)
	update(96, 4, 4, 2)

	r.stop()
	path := r.active.path
	r.active = nil
	r.recover()
	r.config.fps = 30
	update(97, 5, 5, 2)
	if r.active.path != path || r.active.Plan.FPS != 15 || r.active.Count != 7 {
		t.Fatalf("recording did not resume with its original plan: %+v", r.active)
	}
}

func TestTimedFallbackAndShortPrintCutoff(t *testing.T) {
	r := newRecorder(t)
	r.config.minimumPrintDuration = 300
	r.config.maxCaptureMiB = 1
	r.metadata = func(string) (printMetadata, error) {
		return printMetadata{Layers: 100, Seconds: 600}, nil
	}
	camera(t, r, []byte("frame"))
	s := stats{Filename: "part.gcode", State: "printing", Started: true, Elapsed: 1}
	r.update(s)
	if r.done == nil {
		t.Fatal("no timed fallback capture without a live layer")
	}
	<-r.done
	s.Elapsed, s.Progress = 30, 50
	r.update(s)
	if r.active.Count != 1 {
		t.Fatal("file progress triggered a frame in timed mode")
	}
	s.Elapsed = 31
	r.update(s)
	<-r.done
	if r.active.Count != 2 || r.active.Plan.ExtraFrames != 0 || r.active.Plan.NoLayerFrames != 20 {
		t.Fatalf("unexpected timed fallback: %+v", r.active)
	}
	s.State, s.Elapsed = "complete", 299
	r.update(s)
	if dirs, err := os.ReadDir(r.dir); err != nil || len(dirs) != 0 {
		t.Fatalf("short capture left scratch data: %v %v", dirs, err)
	}

	s.State, s.Elapsed = "printing", 1
	r.update(s)
	<-r.done
	s.State, s.Elapsed = "complete", 300
	r.update(s)
	if dirs, err := os.ReadDir(r.dir); err != nil || len(dirs) != 1 || !strings.HasPrefix(dirs[0].Name(), "ready-") {
		t.Fatalf("print at cutoff was not queued: %v %v", dirs, err)
	}
}

func TestRawCaptureByteLimit(t *testing.T) {
	j := job{path: t.TempDir(), Plan: &capturePlan{MaxBytes: 8}}
	if err := j.appendFrame(sample{layer: 1}, []byte("frame")); err != nil {
		t.Fatal(err)
	}
	if err := j.appendFrame(sample{elapsed: 30}, []byte("frame")); err == nil {
		t.Fatal("saved an extra frame past the storage limit")
	}
	if err := j.appendFrame(sample{layer: 2}, []byte("ABC")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(j.path, "video.h264"))
	if err != nil || string(data) != "frameABC" {
		t.Fatalf("raw capture above limit or incomplete: %q %v", data, err)
	}
}

func TestLongPrintPlanFitsStorage(t *testing.T) {
	meta := printMetadata{Layers: 1200, Seconds: 48 * 3600}
	plan := defaults.plan(stats{}, meta, 1024<<20)
	if plan.MaxBytes != 256<<20 || plan.LayerFrames != 1200 || plan.ExtraFrames != 4261 || plan.Interval != 41 {
		t.Fatalf("unexpected 48-hour plan: %+v", plan)
	}
	if int64(plan.LayerFrames+plan.ExtraFrames)*plan.EstimatedFrameBytes > plan.MaxBytes ||
		plan.EstimatedSeconds-plan.Interval*float64(plan.ExtraFrames) > plan.Interval {
		t.Fatalf("planned frames exceed space or end early: %+v", plan)
	}

	lowSpace := defaults.plan(stats{}, meta, 240<<20)
	if lowSpace.MaxBytes != 80<<20 || lowSpace.ExtraFrames != 506 || lowSpace.Interval != 342 {
		t.Fatalf("unexpected low-space plan: %+v", lowSpace)
	}
}

func TestManualRenderRetryRetainsLowSpaceCapture(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable")
	}
	frame, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=s=64x64", "-frames:v", "1", "-c:v", "libx264", "-threads", "1", "-f", "h264", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	r := newRecorder(t)
	dir, err := os.MkdirTemp(r.dir, "ready-job-")
	if err != nil {
		t.Fatal(err)
	}
	j := job{path: dir, Filename: "part.gcode"}
	if err = j.appendFrame(sample{layer: 1}, frame); err != nil {
		t.Fatal(err)
	}
	writeJob := func(j job) {
		t.Helper()
		if err := os.Truncate(filepath.Join(dir, "video.h264"), j.Bytes); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		metadata := filepath.Join(dir, "metadata.json")
		if err = os.WriteFile(metadata, data, 0600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-8 * 24 * time.Hour)
		if err = os.Chtimes(metadata, old, old); err != nil {
			t.Fatal(err)
		}
	}

	usable, err := usableSpace(dir)
	if err != nil {
		t.Fatal(err)
	}
	oversize := j
	// A sparse file with ample logical size hits the space check without filling the disk.
	oversize.Bytes = usable/renderSpaceFactor + int64(len(frame))
	writeJob(oversize)
	if !r.processQueue() {
		t.Fatal("low-space job was not left for retry")
	}
	if _, err = os.Stat(dir); err != nil {
		t.Fatal("low-space job was removed", err)
	}

	writeJob(j)
	ctx, cancel := context.WithCancel(r.ctx)
	r.ctx = ctx
	retry := make(chan os.Signal, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.renderer(retry)
	}()
	defer func() { cancel(); <-done }()
	retry <- syscall.SIGUSR1
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			clips, err := filepath.Glob(filepath.Join(r.out, "part-*.mp4"))
			if err != nil || len(clips) != 1 {
				t.Fatalf("manual retry did not publish the recording: %v %v", clips, err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("manual retry did not drain ready capture")
}
