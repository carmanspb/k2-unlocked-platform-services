package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"time"
)

const maxJPEG = 1024 * 1024
const nv12FrameSize = 640 * 360 * 3 / 2
const nv12FrameFlag = uint32(1 << 31)

type modelRunner struct {
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	stdout      io.ReadCloser
	timed       bool
	probability bool
}

type inferenceResult struct {
	score        float64
	decodeUS     uint32
	preprocessUS uint32
	networkUS    uint32
}

// Older custom models without a manifest use the original logit contract.
func failedPrintProbability(base string) (bool, error) {
	data, err := os.ReadFile(base + "-manifest.json")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var manifest struct {
		ModelID string `json:"model_id"`
		IO      struct {
			Output string `json:"output_type"`
		} `json:"runtime_io"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return false, fmt.Errorf("failed-print manifest: %w", err)
	}
	if manifest.ModelID != "failed-print" || manifest.IO.Output != "failure_probability" {
		return false, errors.New("unsupported failed-print model contract")
	}
	return true, nil
}

func startRunner(ctx context.Context, c config) (*modelRunner, error) {
	var probability bool
	if c.ModelPath == c.PrintModelPath && c.PrintModelPath != "" {
		var err error
		probability, err = failedPrintProbability(c.ModelPath)
		if err != nil {
			return nil, err
		}
	}
	cmd := exec.CommandContext(ctx, c.RunnerPath, c.ModelPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	r := &modelRunner{probability: probability, cmd: cmd, stdin: stdin, stdout: stdout}
	type readyResult struct {
		timed bool
		err   error
	}
	ready := make(chan readyResult, 1)
	go func() {
		var b [1]byte
		_, err := io.ReadFull(stdout, b[:])
		if err == nil && b[0] != 'R' && b[0] != 'T' {
			err = errors.New("runner sent invalid ready byte")
		}
		ready <- readyResult{timed: b[0] == 'T', err: err}
	}()
	select {
	case result := <-ready:
		if result.err != nil {
			r.stop()
			return nil, fmt.Errorf("model load failed: %w", result.err)
		}
		r.timed = result.timed
		return r, nil
	case <-time.After(c.modelLoadTimeout()):
		r.stop()
		return nil, errors.New("model load timed out")
	case <-ctx.Done():
		r.stop()
		return nil, ctx.Err()
	}
}

func (r *modelRunner) infer(frame []byte, nv12 bool) (inferenceResult, error) {
	if (nv12 && len(frame) != nv12FrameSize) || (!nv12 && (len(frame) == 0 || len(frame) > maxJPEG)) {
		return inferenceResult{}, errors.New("invalid frame size")
	}
	var length [4]byte
	size := uint32(len(frame))
	if nv12 {
		size |= nv12FrameFlag
	}
	binary.LittleEndian.PutUint32(length[:], size)
	if err := writeAll(r.stdin, length[:]); err != nil {
		return inferenceResult{}, err
	}
	if err := writeAll(r.stdin, frame); err != nil {
		return inferenceResult{}, err
	}
	var response [16]byte
	responseSize := 4
	if r.timed {
		responseSize = len(response)
	}
	if _, err := io.ReadFull(r.stdout, response[:responseSize]); err != nil {
		return inferenceResult{}, err
	}
	score := float64(math.Float32frombits(binary.LittleEndian.Uint32(response[:4])))
	if math.IsNaN(score) || math.IsInf(score, 0) {
		return inferenceResult{}, errors.New("runner returned non-finite score")
	}
	if !r.probability {
		score = 1 / (1 + math.Exp(-score))
	} else if score < 0 || score > 1 {
		return inferenceResult{}, errors.New("runner returned probability outside [0,1]")
	}
	result := inferenceResult{score: score}
	if r.timed {
		result.decodeUS = binary.LittleEndian.Uint32(response[4:8])
		result.preprocessUS = binary.LittleEndian.Uint32(response[8:12])
		result.networkUS = binary.LittleEndian.Uint32(response[12:16])
	}
	return result, nil
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func (r *modelRunner) stop() {
	_ = r.stdin.Close()
	if r.cmd.Process != nil {
		_ = r.cmd.Process.Kill()
		_ = r.cmd.Wait()
	}
}
