package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A single consumer serializes renders. Only service shutdown or a timeout
// cancels FFmpeg. New prints own independent scratch directories.
func (r *recorder) renderer(manualRetry <-chan os.Signal) {
	r.rendererWith(manualRetry, r.finalize)
}

func (r *recorder) rendererWith(manualRetry <-chan os.Signal, finalizeJob func(*job) error) {
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.render:
		case <-manualRetry:
		}
		finalize := renderBatch(finalizeJob)
		for attempt := 0; attempt < 3; {
			if !r.processQueueWith(finalize) || attempt == 2 {
				break
			}
			select {
			case <-r.ctx.Done():
				return
			case <-time.After(time.Minute):
				attempt++
			case <-manualRetry:
				// An explicit retry starts a fresh batch, even during backoff.
				finalize = renderBatch(finalizeJob)
				attempt = 0
			}
		}
	}
}

func (r *recorder) processQueue() bool {
	return r.processQueueWith(r.finalize)
}

func (r *recorder) processQueueWith(finalize func(*job) error) bool {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		log.Print(err)
		return true
	}
	retry := false
	for _, entry := range entries {
		name, ready := strings.CutPrefix(entry.Name(), "ready-")
		if !entry.IsDir() || !ready || !ownedJob(name) {
			continue
		}
		path := filepath.Join(r.dir, entry.Name())
		j, err := readJob(path)
		if err == nil {
			err = finalize(j)
		}
		if err != nil {
			log.Printf("finalize timelapse %s: %v", entry.Name(), err)
			if r.ctx.Err() != nil {
				return false
			}
			if errors.Is(err, context.DeadlineExceeded) {
				log.Print("timelapse render timed out; frames retained for manual retry")
				continue
			}
			if errors.Is(err, errNoRecordingSpace) || errors.Is(err, syscall.ENOSPC) {
				log.Print("timelapse frames retained. Free space and run: rc-service k2-timelapse retry")
				retry = true
				continue
			}
			info, e := os.Stat(filepath.Join(path, "metadata.json"))
			if e != nil {
				info, e = entry.Info()
			}
			if e != nil || time.Since(info.ModTime()) < 7*24*time.Hour {
				retry = true
				continue
			}
		}
		if err = os.RemoveAll(path); err != nil {
			log.Print(err)
		}
	}
	return retry
}

func (r *recorder) finalize(j *job) error {
	fps := r.config.fps
	if j.Plan != nil {
		fps = j.Plan.FPS
	}
	raw := filepath.Join(j.path, "video.h264")
	opener, err := openingFrames(raw, fps)
	if err != nil {
		return fmt.Errorf("read timelapse video header: %w", err)
	}
	if err := space(j.path, renderSpaceFactor*(j.Bytes+int64(len(opener)))); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, renderTimeout(j.Count+fps))
	defer cancel()
	tmp := filepath.Join(j.path, "render.mp4")
	defer os.Remove(tmp)
	stagedCover := filepath.Join(j.path, "preview.jpg")
	defer os.Remove(stagedCover)
	var coverReady bool
	if j.LastFrameBytes > 0 {
		if err := previewFromCapture(ctx, raw, stagedCover, j.Bytes, j.LastFrameBytes); err != nil {
			log.Printf("create timelapse preview for %q: %v", j.Filename, err)
		} else {
			coverReady = true
		}
	}
	rate := strconv.Itoa(fps)
	args := []string{"-nostdin", "-v", "error", "-y",
		"-threads", "1", "-framerate", rate, "-f", "h264", "-i", raw}
	videoStream, coverStream := "0:v:0", "1:v:0"
	timing := "N/(" + rate + "*TB)"
	framesExpected := j.Count
	videoOptions := []string{"-c:v:0", "copy",
		"-bsf:v:0", "setts=pts=" + timing + ":dts=" + timing + ":duration=1/(" + rate + "*TB)"}
	if len(opener) > 0 {
		openerFile := filepath.Join(j.path, "opening.h264")
		if err := os.WriteFile(openerFile, opener, 0600); err != nil {
			return fmt.Errorf("stage timelapse opener: %w", err)
		}
		defer os.Remove(openerFile)
		framesExpected += fps
		// Decode the two formats independently so the transition cannot reset
		// frame timestamps. Normalize the range before concatenating and
		// encode one avc1 stream for playback.
		normalize := "scale=out_range=tv,format=yuv420p,setsar=1,settb=1/" + rate + ",setpts=N"
		filter := "[1:v]" + normalize + "[opener];[0:v]" + normalize + "[capture];" +
			"[opener][capture]concat=n=2:v=1:a=0,settb=1/" + rate + ",setpts=N[video]"
		args = append(args, "-threads", "1", "-framerate", rate, "-f", "h264", "-i", openerFile,
			"-filter_complex_threads", "1", "-filter_complex", filter)
		videoStream, coverStream = "[video]", "2:v:0"
		videoOptions = []string{
			"-r:v:0", rate, "-fps_mode:v:0", "cfr",
			"-c:v:0", "libx264", "-threads:v:0", "1",
			"-preset", "ultrafast", "-crf", "23", "-pix_fmt:v:0", "yuv420p"}
	} else {
		log.Printf("timelapse opener unavailable for the video format of %q", j.Filename)
	}
	if coverReady {
		args = append(args, "-threads", "1", "-i", stagedCover)
	}
	args = append(args, "-map", videoStream)
	if coverReady {
		args = append(args, "-map", coverStream, "-c:v:1", "copy", "-disposition:v:1", "attached_pic")
	}
	args = append(args, videoOptions...)
	renderLimit, err := usableSpace(j.path)
	if err != nil {
		return err
	}
	if renderLimit < renderSpaceFactor*(j.Bytes+int64(len(opener))) {
		return errNoRecordingSpace
	}
	args = append(args, "-tag:v:0", "avc1", "-movflags", "+faststart",
		"-fs", strconv.FormatInt(renderLimit, 10), "-progress", "pipe:1", tmp)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			detail := strings.TrimSpace(string(exit.Stderr))
			if strings.Contains(strings.ToLower(detail), syscall.ENOSPC.Error()) {
				return fmt.Errorf("render failed: %w: %s", errNoRecordingSpace, detail)
			}
			return fmt.Errorf("render failed: %w: %s", err, detail)
		}
		return fmt.Errorf("render failed: %w", err)
	}
	fields := strings.Split(strings.TrimSpace(string(out)), "\n")
	frames := ""
	for _, line := range fields {
		if strings.HasPrefix(line, "frame=") {
			frames = strings.TrimSpace(strings.TrimPrefix(line, "frame="))
		}
	}
	if frames != strconv.Itoa(framesExpected) || fields[len(fields)-1] != "progress=end" {
		if info, err := os.Stat(tmp); err == nil && info.Size() >= renderLimit {
			return errNoRecordingSpace
		}
		return fmt.Errorf("incomplete render: %s of %d frames", frames, framesExpected)
	}
	if j.LastFrameBytes == 0 {
		if err := previewFromVideo(ctx, tmp, stagedCover, fps); err != nil {
			log.Printf("create recovered timelapse preview for %q: %v", j.Filename, err)
		} else {
			coverReady = true
			if err := attachRecoveredPreview(ctx, tmp, stagedCover); err != nil {
				log.Printf("embed recovered timelapse preview for %q: %v", j.Filename, err)
			}
		}
	}
	if err = os.Chmod(tmp, 0644); err != nil {
		return err
	}
	base := filepath.Base(j.Filename)
	if len(base) > 120 {
		base = "print"
	}
	name := strings.TrimSuffix(base, filepath.Ext(base)) + "-" + strings.TrimPrefix(filepath.Base(j.path), "ready-job-") + ".mp4"
	cover := filepath.Join(r.out, strings.TrimSuffix(name, ".mp4")+".jpg")
	coverSaved := false
	if coverReady {
		if err := os.Link(stagedCover, cover); err != nil {
			log.Printf("save timelapse preview for %q: %v", name, err)
		} else {
			coverSaved = true
		}
	}
	if err := os.Link(tmp, filepath.Join(r.out, name)); err != nil {
		if coverSaved {
			if removeErr := os.Remove(cover); removeErr != nil {
				log.Printf("remove unpublished timelapse preview %q: %v", cover, removeErr)
			}
		}
		return err
	}
	log.Printf("saved timelapse %q (%d frames)", name, j.Count)
	return nil
}

// Low-priority rendering needs a frame-proportional budget, especially when a
// new print competes for CPU. Bound each attempt and keep timed-out captures.
func renderTimeout(frames int) time.Duration {
	return max(5*time.Minute, min(2*time.Hour, time.Duration(min(max(frames, 0), 3600))*2*time.Second))
}

// A low-space job can keep the batch retrying. Do not re-encode another job
// that already exhausted its CPU budget until a new queue or manual trigger.
func renderBatch(finalize func(*job) error) func(*job) error {
	timedOut := make(map[string]bool)
	return func(j *job) error {
		if timedOut[j.path] {
			return context.DeadlineExceeded
		}
		err := finalize(j)
		if errors.Is(err, context.DeadlineExceeded) {
			timedOut[j.path] = true
		}
		return err
	}
}
