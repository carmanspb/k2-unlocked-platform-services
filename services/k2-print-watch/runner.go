package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"time"
)

const maxJPEG = 1024 * 1024

type modelRunner struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	timed  bool
}

type inferenceResult struct {
	score        float64
	decodeUS     uint32
	preprocessUS uint32
	networkUS    uint32
}

func startRunner(ctx context.Context, c config) (*modelRunner, error) {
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
	r := &modelRunner{cmd: cmd, stdin: stdin, stdout: stdout}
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

func (r *modelRunner) infer(jpeg []byte) (inferenceResult, error) {
	if len(jpeg) == 0 || len(jpeg) > maxJPEG {
		return inferenceResult{}, errors.New("invalid JPEG size")
	}
	var length [4]byte
	binary.LittleEndian.PutUint32(length[:], uint32(len(jpeg)))
	if err := writeAll(r.stdin, length[:]); err != nil {
		return inferenceResult{}, err
	}
	if err := writeAll(r.stdin, jpeg); err != nil {
		return inferenceResult{}, err
	}
	var response [16]byte
	size := 4
	if r.timed {
		size = len(response)
	}
	if _, err := io.ReadFull(r.stdout, response[:size]); err != nil {
		return inferenceResult{}, err
	}
	logit := float64(math.Float32frombits(binary.LittleEndian.Uint32(response[:4])))
	if math.IsNaN(logit) || math.IsInf(logit, 0) {
		return inferenceResult{}, errors.New("runner returned non-finite logit")
	}
	result := inferenceResult{score: 1 / (1 + math.Exp(-logit))}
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
