package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestBands(t *testing.T) {
	for n, want := range map[int]int{1: 1, 100: 1, 104: 1, 105: 2, 150: 2, 151: 1, 300: 2, 900: 5, 901: 2, 3000: 6} {
		if got := defaults.interval(n); got != want {
			t.Errorf("%d: got %d want %d", n, got, want)
		}
	}
}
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
	s.Info = &layers{2, 300}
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
	if r.active == nil || r.active.Last != 2 {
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
	if err = j.appendFrame(1, []byte("sample")); err != nil {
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
