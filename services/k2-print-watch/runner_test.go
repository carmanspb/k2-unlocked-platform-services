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
	script := "#!/bin/sh\nexec 3<&0\ncat <&3 >/dev/null &\nprintf 'T\\000\\000\\000\\100\\144\\000\\000\\000\\310\\000\\000\\000\\054\\001\\000\\000'\nsleep 2\n"
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	c := config{RunnerPath: path, ModelPath: filepath.Join(dir, "model"), ModelLoadTimeoutMS: 1000}
	r, err := startRunner(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer r.stop()
	got, err := r.infer(make([]byte, nv12FrameSize))
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(got.score-0.880797) > 0.000001 || got.decodeUS != 100 ||
		got.preprocessUS != 200 || got.networkUS != 300 {
		t.Fatalf("timed response: %+v", got)
	}
}

func TestFailedPrintOutputContract(t *testing.T) {
	base := filepath.Join(t.TempDir(), "failed-print")
	if probability, err := failedPrintProbability(base); err != nil || probability {
		t.Fatalf("legacy logit model: %v, %v", probability, err)
	}
	for _, data := range []string{"{", `{"model_id":"wrong","runtime_io":{"output_type":"failure_probability"}}`, `{"model_id":"failed-print","runtime_io":{"output_type":"unknown"}}`} {
		if err := os.WriteFile(base+"-manifest.json", []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := failedPrintProbability(base); err == nil {
			t.Fatalf("accepted invalid manifest %s", data)
		}
	}
}

func TestRejectInvalidFailureProbability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runner")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec 3<&0\ncat <&3 >/dev/null &\nprintf 'R\\000\\000\\000\\100'\nexec sleep 2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	r, err := startRunner(context.Background(), config{RunnerPath: path, ModelPath: "test", ModelLoadTimeoutMS: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer r.stop()
	r.probability = true
	if _, err := r.infer(make([]byte, nv12FrameSize)); err == nil || err.Error() != "runner returned probability outside [0,1]" {
		t.Fatalf("score 2.0: %v", err)
	}
}

func TestPackagedFailureProbabilityIsNotConvertedTwice(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "failed-print")
	manifest := `{"schema":1,"model_id":"failed-print","runtime_io":{"input_blob":"in0","output_blob":"out0","output_type":"failure_probability"}}`
	if err := os.WriteFile(base+"-manifest.json", []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "runner")
	// A raw float32 probability of 0.875 must clear the default threshold.
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec 3<&0\ncat <&3 >/dev/null &\nprintf 'R\\000\\000\\140\\077'\nexec sleep 2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	r, err := startRunner(context.Background(), config{RunnerPath: path, ModelPath: base, PrintModelPath: base, ModelLoadTimeoutMS: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer r.stop()
	if got, err := r.infer(make([]byte, nv12FrameSize)); err != nil || got.score != 0.875 {
		t.Fatalf("failed-print probability: %v, %v", got.score, err)
	}
}
