package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testThresholdCapture(t *testing.T, path string, space func(*os.Root) (uint64, error)) *thresholdCapture {
	t.Helper()
	if space == nil {
		space = func(*os.Root) (uint64, error) { return 1 << 30, nil }
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	capture, err := newThresholdCapture(root, path, space)
	if err != nil {
		t.Fatal(err)
	}
	return capture
}

func TestThresholdCaptureWritesExactInputAndMetadata(t *testing.T) {
	for _, format := range []string{"nv12", "jpeg"} {
		t.Run(format, func(t *testing.T) {
			c := testThresholdCapture(t, t.TempDir(), nil)
			data := bytes.Repeat([]byte{123}, nv12FrameSize)
			frame := frameTrace{Number: 7, FrameFormat: format, FrameBytes: len(data), Score: .8, RequestedAt: "test-time"}
			if err := c.recordInput(frame, data, 2); err != nil {
				t.Fatal(err)
			}
			if err := c.close(map[string]int{"frames": 1}); err != nil {
				t.Fatal(err)
			}
			saved, err := os.ReadFile(filepath.Join(c.dir, "frame-0007."+format))
			if err != nil || !bytes.Equal(saved, data) {
				t.Fatalf("saved input differs: %v", err)
			}
			metadata, err := os.ReadFile(filepath.Join(c.dir, "frames.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var got frameTrace
			if err := json.Unmarshal(metadata, &got); err != nil || got.Score != .8 || got.Number != 7 || got.RequestedAt != frame.RequestedAt || got.ImageFile != "frame-0007."+format {
				t.Fatalf("metadata = %+v, %v", got, err)
			}
			info, err := os.Stat(filepath.Join(c.dir, got.ImageFile))
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("frame permissions: %v, %v", info, err)
			}
		})
	}
}

func TestThresholdCaptureLimitsAndWriteFailures(t *testing.T) {
	for _, reason := range []string{"frames", "budget", "space", "statfs", "write"} {
		t.Run(reason, func(t *testing.T) {
			c := testThresholdCapture(t, t.TempDir(), nil)
			defer c.close(nil)
			data := bytes.Repeat([]byte{1}, nv12FrameSize)
			frame := frameTrace{Number: 1, FrameFormat: "nv12"}
			if err := c.recordInput(frame, data, 1); err != nil {
				t.Fatal(err)
			}
			switch reason {
			case "budget":
				c.used = thresholdCaptureBudget - int64(len(data))
			case "space":
				c.space = func(*os.Root) (uint64, error) { return thresholdCaptureReserve, nil }
			case "statfs":
				c.space = func(*os.Root) (uint64, error) { return 0, errors.New("disk unavailable") }
			case "write":
				if err := c.root.Mkdir("frame-0002.nv12", 0700); err != nil {
					t.Fatal(err)
				}
			}
			limit := 2
			if reason == "frames" {
				limit = 1
			}
			frame.Number = 2
			if err := c.recordInput(frame, data, limit); err == nil {
				t.Fatal("capture continued past limit/failure")
			}
			if c.frames != 1 {
				t.Fatalf("saved frame count = %d", c.frames)
			}
			if reason != "write" {
				if _, err := c.root.Stat("frame-0002.nv12"); !os.IsNotExist(err) {
					t.Fatalf("unexpected second input: %v", err)
				}
			}
		})
	}
}

func TestThresholdCaptureRetentionAcrossSessions(t *testing.T) {
	path := t.TempDir()
	c := testThresholdCapture(t, path, nil)
	if err := c.recordInput(frameTrace{Number: 1, FrameFormat: "nv12"}, []byte("original"), 1); err != nil {
		t.Fatal(err)
	}
	if err := c.close(nil); err != nil {
		t.Fatal(err)
	}
	// A sparse retained file reaches the budget without allocating 128 MiB.
	old, err := os.Create(filepath.Join(path, "retained.nv12"))
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Truncate(thresholdCaptureBudget); err != nil {
		t.Fatal(err)
	}
	old.Close()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newThresholdCapture(root, path, c.space); err == nil || !strings.Contains(err.Error(), "retention budget") {
		t.Fatalf("retained data ignored: %v", err)
	}
	saved, err := os.ReadFile(filepath.Join(c.dir, "frame-0001.nv12"))
	if err != nil || string(saved) != "original" {
		t.Fatalf("previous capture modified: %q, %v", saved, err)
	}
}

func TestThresholdCaptureRejectsUnsafeStorage(t *testing.T) {
	for _, path := range []string{"", "/tmp/print-watch", "/mnt/UDISK/.k2-unlocked/scratch/print-watch/../../tmp", thresholdCaptureBase + "-other/frames"} {
		if _, err := openThresholdCapture(path); err == nil {
			t.Fatalf("accepted path %q", path)
		}
	}
	path := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(path, "redirect")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := thresholdUsage(root); err == nil {
		t.Fatal("accepted symlink in capture storage")
	}
}

func TestThresholdCaptureMetadataFailureRemovesInput(t *testing.T) {
	c := testThresholdCapture(t, t.TempDir(), nil)
	defer c.close(nil)
	if err := c.file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.recordInput(frameTrace{Number: 1, FrameFormat: "nv12"}, []byte("input"), 1); err == nil {
		t.Fatal("metadata error ignored")
	}
	if _, err := c.root.Stat("frame-0001.nv12"); !os.IsNotExist(err) {
		t.Fatalf("input without metadata retained: %v", err)
	}
}
