package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func previewFromCapture(ctx context.Context, video, output string, total, lastFrameBytes int64) error {
	if lastFrameBytes > total {
		return fmt.Errorf("invalid final frame size %d for %d bytes", lastFrameBytes, total)
	}
	file, err := os.Open(video)
	if err != nil {
		return err
	}
	defer file.Close()

	// The camera gives each captured IDR its own H.264 parameter sets.
	frame := io.NewSectionReader(file, total-lastFrameBytes, lastFrameBytes)
	return writePreview(ctx, frame, []string{"-f", "h264", "-i", "pipe:0"}, output)
}

func previewFromVideo(ctx context.Context, video, output string, fps int) error {
	// Recordings recovered from an older service version lack the last IDR's
	// byte count. Seek between the final two frame times in the remuxed MP4.
	offset := strconv.FormatFloat(-1.5/float64(fps), 'f', 6, 64)
	return writePreview(ctx, nil, []string{"-sseof", offset, "-i", video}, output)
}

func writePreview(ctx context.Context, input io.Reader, source []string, output string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	args := append([]string{"-nostdin", "-v", "error", "-y", "-threads", "1", "-filter_threads", "1"}, source...)
	args = append(args, "-map", "0:v:0", "-frames:v", "1",
		"-vf", "scale=min(480\\,iw):-2", "-c:v", "mjpeg", "-threads", "1",
		"-q:v", "3", "-update", "1", output)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Stdin = input
	if result, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("extract final frame: %w: %s", err, strings.TrimSpace(string(result)))
	}
	info, err := os.Stat(output)
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return fmt.Errorf("final frame preview is empty")
	}
	return os.Chmod(output, 0644)
}

func attachRecoveredPreview(ctx context.Context, video, cover string) error {
	staged := video + ".covered.mp4"
	defer os.Remove(staged)
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-y",
		"-threads", "1", "-i", video, "-threads", "1", "-i", cover, "-map", "0:v:0", "-map", "1:v:0",
		"-c", "copy", "-disposition:v:1", "attached_pic", "-movflags", "+faststart", staged)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("attach cover: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return os.Rename(staged, video)
}
