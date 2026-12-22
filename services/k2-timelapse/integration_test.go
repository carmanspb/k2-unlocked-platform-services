package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
)

// Set K2_TEST_CAMERA to a host build to test the real Annex B socket with
// synthetic multislice video. No printer, network camera or real data is used.
func TestNativeCamera(t *testing.T) {
	binary := os.Getenv("K2_TEST_CAMERA")
	if binary == "" {
		t.Skip("K2_TEST_CAMERA is not set")
	}
	r := newRecorder(t)
	fixture := filepath.Join(r.dir, "fixture.h264")
	cmd := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=15", "-t", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-x264-params",
		"aud=1:repeat-headers=1:slices=4:keyint=10", "-f", "h264", fixture)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	config := filepath.Join(r.dir, "camera.cfg")
	settings := fmt.Sprintf(`[camera]
listen = 127.0.0.1:%d
rtsp_listen = 127.0.0.1:%d
width = 1280
height = 720
fps = 15
`, freePort(t), freePort(t))
	if err := os.WriteFile(config, []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cam := exec.CommandContext(ctx, binary, "-c", config, "--fixture", fixture)
	cam.Env = append(os.Environ(), "K2_CAMERA_KEYFRAME_SOCKET="+r.socket)
	cam.Stderr = os.Stderr
	if err := cam.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cam.Process.Signal(os.Interrupt); cam.Wait() }()
	waitForFile(t, r.socket)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(configPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(configPath, []byte("[timelapse]\noutput_fps=12\n"), 0644); err != nil {
		t.Fatal(err)
	}
	r.config = loadSettings(root)
	simulatePrint(t, r)
	if r.processQueue() {
		t.Fatal("MP4 finalization failed")
	}
	clips, _ := filepath.Glob(filepath.Join(r.out, "*.mp4"))
	if len(clips) != 1 {
		t.Fatal(clips)
	}
	got, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-count_frames", "-show_entries", "stream=nb_read_frames,r_frame_rate", "-of", "csv=p=0", clips[0]).Output()
	if err != nil || string(got) != "12/1,16\n" {
		t.Fatalf("unexpected video: %s %v", got, err)
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
func waitForFile(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", path)
}
func simulatePrint(t *testing.T, r *recorder) {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	server.SetDeadline(time.Now().Add(15 * time.Second))
	done := make(chan error, 1)
	go func() { done <- r.listen(moonraker.New(client)) }()
	if _, err := bufio.NewReader(server).ReadBytes(3); err != nil {
		t.Fatal(err)
	}
	send := func(data string) {
		if _, err := server.Write(append([]byte(data), 3)); err != nil {
			t.Fatal(err)
		}
	}
	send(`{"id":1,"result":{"status":{"print_stats":{"state":"printing","filename":"part.gcode","print_duration":0.1,"info":{"total_layer":300,"current_layer":0}}}}}`)
	for layer := 1; layer <= 6; layer++ {
		send(fmt.Sprintf(`{"method":"notify_status_update","params":[{"print_stats":{"info":{"total_layer":300,"current_layer":%d}}},1]}`, layer))
		if layer == 1 || layer%2 == 0 {
			waitForCount(t, r.dir, 1+layer/2)
		}
		if len(r.render) != 0 {
			t.Fatal("video work scheduled during print")
		}
	}
	send(`{"method":"notify_status_update","params":[{"print_stats":{"state":"complete"}},2]}`)
	server.Close()
	if err := <-done; err == nil {
		t.Fatal("disconnect not detected")
	}
	if len(r.render) != 1 {
		t.Fatal("no finalization")
	}
}

func waitForCount(t *testing.T, dir string, count int) {
	t.Helper()
	for i := 0; i < 600; i++ {
		matches, _ := filepath.Glob(filepath.Join(dir, "job-*", "metadata.json"))
		if len(matches) == 1 {
			b, _ := os.ReadFile(matches[0])
			var j job
			if json.Unmarshal(b, &j) == nil && j.Count == count {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected %d captured frames", count)
}
