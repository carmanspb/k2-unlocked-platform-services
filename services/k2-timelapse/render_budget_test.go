package main

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRenderBudgetCoversLongCapturesAndStaysBounded(t *testing.T) {
	if got := renderTimeout(105); got < 5*time.Minute {
		t.Fatalf("short capture lost minimum budget: %v", got)
	}
	if got := renderTimeout(5000); got <= 5*time.Minute {
		t.Fatalf("long capture still uses short fixed timeout: %v", got)
	}
	if got := renderTimeout(math.MaxInt); got != 2*time.Hour {
		t.Fatalf("untrusted frame count escaped render ceiling: %v", got)
	}
	if got := renderTimeout(-1); got != 5*time.Minute {
		t.Fatalf("invalid frame count changed minimum budget: %v", got)
	}
}

func TestTimedOutQueueJobWaitsForExplicitRetry(t *testing.T) {
	r := newRecorder(t)
	path := filepath.Join(r.dir, "ready-job-1")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	j := job{path: path, Filename: "fixture.gcode"}
	if err := j.appendFrame(sample{layer: 1}, []byte("frame")); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	if retry := r.processQueueWith(func(*job) error { attempts++; return context.DeadlineExceeded }); retry {
		t.Fatal("timeout scheduled an immediate automatic retry")
	}
	if attempts != 1 {
		t.Fatalf("attempts=%d", attempts)
	}
	if _, err := os.Stat(filepath.Join(path, "video.h264")); err != nil {
		t.Fatalf("lost raw capture after timeout: %v", err)
	}
	if retry := r.processQueueWith(func(*job) error { attempts++; return nil }); retry {
		t.Fatal("successful retry remained queued")
	}
	if attempts != 2 {
		t.Fatal("explicit retry did not run")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("successful retry did not clean scratch: %v", err)
	}
}

func TestRenderBatchDoesNotRepeatTimedOutJobs(t *testing.T) {
	attempts := 0
	finalize := func(j *job) error {
		if j.path == "full" {
			return errNoRecordingSpace
		}
		attempts++
		return context.DeadlineExceeded
	}
	batch := renderBatch(finalize)
	for range 3 {
		if err := batch(&job{path: "full"}); err != errNoRecordingSpace {
			t.Fatal(err)
		}
		if err := batch(&job{path: "slow"}); err != context.DeadlineExceeded {
			t.Fatal(err)
		}
	}
	if attempts != 1 {
		t.Fatalf("low-space retries repeated a timed-out render %d times", attempts)
	}
	if err := renderBatch(finalize)(&job{path: "slow"}); err != context.DeadlineExceeded {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatal("new trigger did not allow retry")
	}
}
