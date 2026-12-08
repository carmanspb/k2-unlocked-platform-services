package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenRCCompletion(t *testing.T) {
	for _, test := range []struct {
		name, pid     string
		started, fail bool
		wantMarks     int
	}{
		{name: "started", pid: "123", started: true, wantMarks: 1},
		{name: "wrong process", pid: "456", started: true, fail: true},
		{name: "not started", pid: "123", fail: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := t.TempDir()
			started := filepath.Join(state, "started")
			if err := os.Mkdir(started, 0755); err != nil {
				t.Fatal(err)
			}
			if test.started {
				if err := os.WriteFile(filepath.Join(started, splashService), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			pidfile := filepath.Join(state, "splash.pid")
			if err := os.WriteFile(pidfile, []byte(test.pid+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			marks := 0
			err := markCompleted(ctx, state, pidfile, 123, func(context.Context) error { marks++; return nil })
			if (err != nil) != test.fail || marks != test.wantMarks {
				t.Fatalf("error=%v marks=%d", err, marks)
			}
		})
	}
}

func TestOpenRCCompletionWaitsForStartAndReportsMarkerError(t *testing.T) {
	state := t.TempDir()
	dir := filepath.Join(state, "started")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	pidfile := filepath.Join(state, "splash.pid")
	if err := os.WriteFile(pidfile, []byte("123"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	markerError := errors.New("cannot update service state")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	go func() {
		done <- markCompleted(ctx, state, pidfile, 123, func(context.Context) error { return markerError })
	}()
	if err := os.WriteFile(filepath.Join(dir, splashService), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, markerError) {
		t.Fatalf("got %v", err)
	}
}
