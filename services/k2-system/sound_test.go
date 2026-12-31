package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

type bellRecording struct {
	events    chan int
	closed    chan struct{}
	failStart bool
}

func (r *bellRecording) Write(b []byte) (int, error) {
	offset := int(unsafe.Sizeof(syscall.Timeval{}))
	if len(b) != offset+8 || binary.NativeEndian.Uint16(b[offset:]) != evSound ||
		binary.NativeEndian.Uint16(b[offset+2:]) != sndBell {
		return 0, errors.New("incorrect input event")
	}
	value := int(binary.NativeEndian.Uint32(b[offset+4:]))
	r.events <- value
	if value == 1 && r.failStart {
		return 0, io.ErrShortWrite
	}
	return len(b), nil
}

func (r *bellRecording) Close() error {
	close(r.closed)
	return nil
}

func soundFixture(t *testing.T) *platform {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(soundFile)), 0755); err != nil {
		t.Fatal(err)
	}
	p := &platform{}
	p.sound.root = func() (*os.Root, error) { return os.OpenRoot(dir) }
	return p
}

func waitSound(t *testing.T, p *platform) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for p.sound.playing.Load() {
		if time.Now().After(deadline) {
			t.Fatal("sound worker did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func expectBell(t *testing.T, r *bellRecording, value int) {
	t.Helper()
	select {
	case got := <-r.events:
		if got != value {
			t.Fatalf("bell action %d, expected %d", got, value)
		}
	case <-time.After(time.Second):
		t.Fatal("bell action missing")
	}
}

func TestRFIDSoundAPI(t *testing.T) {
	p := soundFixture(t)
	rec := &bellRecording{events: make(chan int, 4), closed: make(chan struct{})}
	p.sound.open = func() (io.WriteCloser, error) { return rec, nil }
	methods := map[string]method{}
	p.register(methods)
	call := func(name, params string) map[string]any {
		t.Helper()
		server, client := net.Pipe()
		go handle(server, methods)
		defer client.Close()
		_, err := io.WriteString(client, `{"version":1,"method":"`+name+`","params":`+params+"}\n")
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.NewDecoder(client).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := call("sound.get", "{}")["result"].(map[string]any)["enabled"]; got != true {
		t.Fatalf("default enabled = %v", got)
	}
	if got := call("sound.play", `{"cue":"arbitrary","duration":10}`)["error"]; got == nil {
		t.Fatal("accepted unsupported sound")
	}
	if got := call("sound.play", `{"cue":"rfid_success"}`)["result"].(map[string]any)["queued"]; got != true {
		t.Fatal("cue not accepted")
	}
	expectBell(t, rec, 1)
	if got := call("sound.play", `{"cue":"rfid_success"}`)["result"].(map[string]any)["queued"]; got != false {
		t.Fatal("duplicate cue accepted during playback")
	}
	expectBell(t, rec, 0)
	waitSound(t, p)
	select {
	case <-rec.closed:
	default:
		t.Fatal("device not closed")
	}
	if got := call("sound.set", `{"enabled":false}`)["result"].(map[string]any)["enabled"]; got != false {
		t.Fatal("not muted")
	}
	if got := call("sound.get", "{}")["result"].(map[string]any)["enabled"]; got != false {
		t.Fatal("mute not persisted")
	}
	p.sound.open = func() (io.WriteCloser, error) {
		t.Error("muted sound opened hardware")
		return nil, os.ErrNotExist
	}
	call("sound.play", `{"cue":"rfid_success"}`)
	waitSound(t, p)
	if got := call("sound.set", `{}`)["error"]; got == nil {
		t.Fatal("accepted missing preference")
	}
}

func TestRFIDBellStopsAfterStartFailureAndMissingDevice(t *testing.T) {
	p := soundFixture(t)
	rec := &bellRecording{events: make(chan int, 4), closed: make(chan struct{}), failStart: true}
	p.sound.open = func() (io.WriteCloser, error) { return rec, nil }
	_, _ = p.soundPlay(context.Background(), struct{ Cue string }{"rfid_success"})
	expectBell(t, rec, 1)
	expectBell(t, rec, 0)
	waitSound(t, p)
	p.sound.open = func() (io.WriteCloser, error) { return nil, os.ErrNotExist }
	_, _ = p.soundPlay(context.Background(), struct{ Cue string }{"rfid_success"})
	waitSound(t, p)
}

func TestBeeperCandidatesIgnoreTouchDevicesRegardlessOfOrder(t *testing.T) {
	for _, tc := range []struct {
		name, driver, soundEvent, touchEvent string
	}{
		{"pwm-beeper", "pwm-beeper", "event0", "event1"},
		{"gpio-beeper", "gpio-beeper", "event7", "event0"},
		{"beeper", "gpio-beeper", "event3", "event1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for event, name := range map[string]string{tc.soundEvent: tc.name, tc.touchEvent: "Goodix Capacitive TouchScreen", "event99": "beeper"} {
				path := filepath.Join(dir, event, "device")
				if err := os.MkdirAll(filepath.Join(path, "device"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "name"), []byte(name+"\n"), 0644); err != nil {
					t.Fatal(err)
				}
				driver := "hid-generic"
				if event == tc.soundEvent {
					driver = tc.driver
				}
				if err := os.Symlink("/sys/bus/platform/drivers/"+driver, filepath.Join(path, "device", "driver")); err != nil {
					t.Fatal(err)
				}
			}
			got := beeperCandidates(dir)
			if len(got) != 1 || got[0] != tc.soundEvent {
				t.Fatalf("candidates = %v, want %s", got, tc.soundEvent)
			}
		})
	}
}
