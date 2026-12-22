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

// A single consumer serializes renders. Only service shutdown or a timeout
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
	opener, err := openingFrames(raw, r.config.fps)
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
	args := []string{"-nostdin", "-v", "error", "-y",
		"-threads", "2", "-framerate", rate, "-f", "h264", "-i", raw}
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
		framesExpected += r.config.fps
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
			"-c:v:0", "libx264", "-threads:v:0", "2",
			"-preset", "ultrafast", "-crf", "23", "-pix_fmt:v:0", "yuv420p"}
	} else {
		log.Printf("timelapse opener unavailable for the video format of %q", j.Filename)
	}
	if coverReady {
		args = append(args, "-i", stagedCover)
	}
	args = append(args, "-map", videoStream)
	if coverReady {
		args = append(args, "-map", coverStream, "-c:v:1", "copy", "-disposition:v:1", "attached_pic")
	}
	args = append(args, videoOptions...)
	args = append(args, "-tag:v:0", "avc1", "-movflags", "+faststart", "-progress", "pipe:1", tmp)
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("render failed: %w: %s", err, strings.TrimSpace(string(exit.Stderr)))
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
		return fmt.Errorf("incomplete render: %s of %d frames", frames, framesExpected)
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
