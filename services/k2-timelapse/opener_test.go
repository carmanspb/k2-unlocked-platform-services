package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPackagedOpenerCutsToOriginalFrameAtOneSecond(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	for _, tc := range []struct {
		size string
		fps  int
	}{{"1280x720", 12}, {"1920x1080", 60}} {
		t.Run(tc.size, func(t *testing.T) {
			r := newRecorder(t)
			r.config.fps = tc.fps
			raw, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size="+tc.size,
				"-frames:v", "1", "-c:v", "libx264", "-threads", "1", "-f", "h264", "-").Output()
			if err != nil {
				t.Fatal(err)
			}
			jobDir := filepath.Join(r.dir, "ready-job-1")
			if err := os.Mkdir(jobDir, 0700); err != nil {
				t.Fatal(err)
			}
			j := job{Filename: "print.gcode", path: jobDir}
			if err := j.appendFrame(sample{layer: 1}, raw); err != nil {
				t.Fatal(err)
			}
			if err := r.finalize(&j); err != nil {
				t.Fatal(err)
			}
			clip := filepath.Join(r.out, "print-1.mp4")
			pts, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0",
				"-show_entries", "frame=best_effort_timestamp_time", "-of", "csv=p=0", clip).Output()
			if err != nil {
				t.Fatal(err)
			}
			timestamps := strings.Fields(string(pts))
			if len(timestamps) != tc.fps+1 || strings.TrimSuffix(timestamps[tc.fps], ",") != "1.000000" {
				t.Fatalf("expected %d opener frames before the print at 1 second, got %q", tc.fps, pts)
			}
			format, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0",
				"-show_entries", "stream=codec_tag_string,pix_fmt", "-of", "csv=p=0", clip).Output()
			if err != nil || strings.TrimSpace(string(format)) != "avc1,yuv420p" {
				t.Fatalf("expected avc1/yuv420p, got %q: %v", format, err)
			}
			luma := func(path string, selection int) []byte {
				t.Helper()
				filter := "select=eq(n\\," + strconv.Itoa(selection) + "),scale=64:36,format=gray"
				out, err := exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", path,
					"-vf", filter, "-frames:v", "1", "-f", "rawvideo", "-").Output()
				if err != nil || len(out) != 64*36 {
					t.Fatalf("extract frame %d: got %d bytes: %v", selection, len(out), err)
				}
				return out
			}
			want := luma(filepath.Join(jobDir, "video.h264"), 0)
			difference := func(frame []byte) float64 {
				sum := 0
				for i, pixel := range frame {
					delta := int(pixel) - int(want[i])
					sum += max(delta, -delta)
				}
				return float64(sum) / float64(len(frame))
			}
			if before, after := difference(luma(clip, 0)), difference(luma(clip, tc.fps)); before < 15 || after > 3 {
				t.Fatalf("expected the print frame after the opener: mean luma differences before=%f, after=%f", before, after)
			}
		})
	}
}
