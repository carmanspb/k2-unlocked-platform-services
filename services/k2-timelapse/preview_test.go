package main

import (
	"bytes"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestTimelapsePreviewUsesLastCapturedFrame(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg unavailable")
	}
	frame := func(color string) []byte {
		t.Helper()
		data, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi",
			"-i", "color=c="+color+":s=1280x720", "-frames:v", "1",
			"-pix_fmt", "yuvj420p", "-color_range", "pc", "-colorspace", "bt709",
			"-c:v", "libx264", "-threads", "1", "-f", "h264", "-").Output()
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	white := frame("white")
	black := frame("black")
	for _, tc := range []struct {
		name   string
		frames [][]byte
		fps    int
		legacy bool
	}{
		{"one-frame", [][]byte{white}, 15, false},
		{"last-frame", [][]byte{black, white}, 60, false},
		{"recovered-legacy", [][]byte{black, white}, 15, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRecorder(t)
			r.config.fps = tc.fps
			path := filepath.Join(r.dir, "ready-job-1")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			j := job{Filename: "test.gcode", path: path}
			for i, data := range tc.frames {
				if err := j.appendFrame(sample{layer: i + 1}, data); err != nil {
					t.Fatal(err)
				}
			}
			if tc.legacy {
				j.LastFrameBytes = 0
			}
			if err := r.finalize(&j); err != nil {
				t.Fatal(err)
			}
			clip := filepath.Join(r.out, "test-1.mp4")
			frames, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0",
				"-count_frames", "-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", clip).Output()
			if want := strconv.Itoa(tc.fps + len(tc.frames)); err != nil || strings.TrimSpace(string(frames)) != want {
				t.Fatalf("expected %s video frames with a full-range capture, got %q (%v)", want, frames, err)
			}
			disposition, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:1",
				"-show_entries", "stream_disposition=attached_pic", "-of", "csv=p=0", clip).Output()
			if err != nil || strings.TrimSpace(string(disposition)) != "1" {
				t.Fatalf("expected an attached cover, got %q (%v)", disposition, err)
			}
			embedded, err := exec.Command("ffmpeg", "-v", "error", "-i", clip, "-map", "0:v:1",
				"-c", "copy", "-f", "image2pipe", "-").Output()
			if err != nil {
				t.Fatal(err)
			}
			file, err := os.ReadFile(filepath.Join(r.out, "test-1.jpg"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(file, embedded) {
				t.Fatal("embedded cover does not match the JPEG sidecar")
			}
			cover, err := jpeg.Decode(bytes.NewReader(embedded))
			if err != nil {
				t.Fatal(err)
			}
			bounds := cover.Bounds()
			if bounds.Dx() != 480 || bounds.Dy() != 270 {
				t.Fatalf("unexpected preview size: %v", bounds)
			}
			red, green, blue, _ := cover.At(240, 135).RGBA()
			if red < 60000 || green < 60000 || blue < 60000 {
				t.Fatalf("preview didn't show the final white frame: %d %d %d", red, green, blue)
			}
		})
	}
}
