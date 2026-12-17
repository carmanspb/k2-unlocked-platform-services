package main

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestTimedRunnerResponse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runner")
	// Ready 'T', float32 logit 2.0, then 100/200/300 microseconds.
	script := "#!/bin/sh\nprintf 'T\\000\\000\\000\\100\\144\\000\\000\\000\\310\\000\\000\\000\\054\\001\\000\\000'\nsleep 2\n"
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: path, ModelPath: filepath.Join(dir, "model"), ModelLoadTimeoutMS: 1000}
	r, err := startRunner(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer r.stop()
	got, err := r.infer([]byte{1}, false)
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(got.score-0.880797) > 0.000001 || got.decodeUS != 100 ||
		got.preprocessUS != 200 || got.networkUS != 300 {
		t.Fatalf("timed response: %+v", got)
	}
}
