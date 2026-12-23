package main

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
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

func TestManualWakeResetsMixedRenderBatch(t *testing.T) {
	r := newRecorder(t)
	for _, name := range []string{"ready-job-1", "ready-job-2"} {
		path := filepath.Join(r.dir, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		j := job{path: path, Filename: name}
		if err := j.appendFrame(sample{layer: 1}, []byte("frame")); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx = ctx
	manual := make(chan os.Signal, 1)
	firstPass := make(chan struct{}, 1)
	var attempts atomic.Int32
	var freed atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.rendererWith(manual, func(j *job) error {
			if filepath.Base(j.path) == "ready-job-1" {
				if attempts.Add(1) == 1 {
					return context.DeadlineExceeded
				}
				return nil
			}
			if !freed.Load() {
				select {
				case firstPass <- struct{}{}:
				default:
				}
				return errNoRecordingSpace
			}
			return nil
		})
	}()
	defer func() { cancel(); <-done }()
	r.queueRender()
	select {
	case <-firstPass:
	case <-time.After(3 * time.Second):
		t.Fatal("initial batch did not finish")
	}
	freed.Store(true)
	manual <- syscall.SIGUSR1
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(r.dir)
		if err == nil && len(entries) == 0 {
			if attempts.Load() != 2 {
				t.Fatalf("render attempts=%d", attempts.Load())
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("manual wake did not retry the timed-out recording")
}
