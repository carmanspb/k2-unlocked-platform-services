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
	"time"
)

// A single consumer serializes remuxes. Only service shutdown or a timeout
// cancels FFmpeg. New prints own independent scratch directories.
func (r *recorder) renderer() {
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.render:
		}
		for attempt := 0; attempt < 3; attempt++ {
			if !r.processQueue() {
				break
			}
			select {
			case <-r.ctx.Done():
				return
			case <-time.After(time.Minute):
			}
		}
	}
}

func (r *recorder) processQueue() bool {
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
			err = r.finalize(j)
		}
		if err != nil {
			log.Printf("finalize timelapse %s: %v", entry.Name(), err)
			if r.ctx.Err() != nil {
				return false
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
	raw := filepath.Join(j.path, "video.h264")
	source := raw
	opener, err := openingFrames(source, r.config.fps)
	if err != nil {
		return fmt.Errorf("read timelapse video header: %w", err)
	}
	if err := space(j.path, j.Bytes+2*int64(len(opener))); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Minute)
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
	rate := strconv.Itoa(r.config.fps)
	timing := "N/(" + rate + "*TB)"
	framesExpected := j.Count
	var videoTag []string
	if len(opener) > 0 {
		openerFile := filepath.Join(j.path, "opening.h264")
		if err := os.WriteFile(openerFile, opener, 0600); err != nil {
			return fmt.Errorf("stage timelapse opener: %w", err)
		}
		defer os.Remove(openerFile)
		source = "concat:" + openerFile + "|" + source
		framesExpected += r.config.fps
		// avc3 allows each IDR to carry its own parameter sets so the camera
		// stream can take over from the separately encoded opening card.
		videoTag = []string{"-tag:v:0", "avc3"}
	} else {
		log.Printf("timelapse opener unavailable for the video format of %q", j.Filename)
	}
	args := []string{"-nostdin", "-v", "error", "-y",
		"-framerate", rate, "-f", "h264", "-i", source}
	if coverReady {
		args = append(args, "-i", stagedCover, "-map", "0:v:0", "-map", "1:v:0",
			"-disposition:v:1", "attached_pic")
	}
	args = append(args, "-c:v", "copy",
		"-bsf:v:0", "setts=pts="+timing+":dts="+timing+":duration=1/("+rate+"*TB)")
	args = append(args, videoTag...)
	args = append(args, "-progress", "pipe:1", tmp)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("remux failed: %w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return fmt.Errorf("remux failed: %w", err)
	}
	fields := strings.Split(strings.TrimSpace(string(out)), "\n")
	frames := ""
	for _, line := range fields {
		if strings.HasPrefix(line, "frame=") {
			frames = strings.TrimSpace(strings.TrimPrefix(line, "frame="))
		}
	}
	if frames != strconv.Itoa(framesExpected) || fields[len(fields)-1] != "progress=end" {
		return fmt.Errorf("incomplete remux: %s of %d frames", frames, framesExpected)
	}
	if j.LastFrameBytes == 0 {
		if err := previewFromVideo(ctx, tmp, stagedCover, r.config.fps); err != nil {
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
