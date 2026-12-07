package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestValidateAnimation(t *testing.T) {
	var buf bytes.Buffer
	frame := image.NewPaletted(image.Rect(0, 0, 800, 480), color.Palette{color.Black, color.White})
	if err := gif.Encode(&buf, frame, nil); err != nil {
		t.Fatal(err)
	}
	if err := checkGIF(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := checkGIF(buf.Bytes()[:buf.Len()-2]); err == nil {
		t.Fatal("accepted incomplete GIF")
	}
	wrong := bytes.Clone(buf.Bytes())
	wrong[6] = 0
	if err := checkGIF(wrong); err == nil {
		t.Fatal("accepted unsupported geometry")
	}
}

func TestDeveloperReadiness(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"started", "failed"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	required := []string{"k2-network", "k2-dev-wifi"}
	if ready, err := requireJobs(dir, required); ready || err != nil {
		t.Fatalf("missing preparation returned %v, %v", ready, err)
	}
	for _, name := range required {
		if err := os.WriteFile(filepath.Join(dir, "started", name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if conn, err := show(ctx, nil, nil, func() (bool, error) { return requireJobs(dir, required) }, nil); conn != nil || err != nil {
		t.Fatalf("completed preparation returned %v, %v", conn, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "failed", required[0]), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if ready, err := requireJobs(dir, required); ready || err == nil {
		t.Fatalf("failed job returned %v, %v", ready, err)
	}
}

func TestFramebufferRotation(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 800, 480))
	frame.SetRGBA(0, 479, color.RGBA{10, 20, 30, 255})
	screen := display{memory: make([]byte, 480*800*4), width: 480, height: 800, stride: 480 * 4, bgr: true}
	screen.draw(frame)
	if !bytes.Equal(screen.memory[:4], []byte{30, 20, 10, 0}) {
		t.Fatalf("first rotated pixel: %v", screen.memory[:4])
	}
}

func TestFramebufferOwnershipBlocksAnotherRendererUntilClose(t *testing.T) {
	device := filepath.Join(t.TempDir(), "framebuffer")
	holder, err := os.Create(device)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if _, err := openDisplay(device, ""); err != errDisplayOwned {
		t.Fatalf("second renderer got %v, want framebuffer ownership error", err)
	}
	memory, err := syscall.Mmap(-1, 0, os.Getpagesize(), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		t.Fatal(err)
	}
	if err := (&display{file: holder, memory: memory}).close(); err != nil {
		t.Fatal(err)
	}
	// The regular test file cannot respond to framebuffer ioctls. Reaching
	// that check confirms a new renderer acquired the lock after close.
	if _, err := openDisplay(device, ""); err != syscall.ENOTTY {
		t.Fatalf("renderer after close got %v, want framebuffer ioctl error", err)
	}
}

func TestBundledAnimation(t *testing.T) {
	animation, err := loadAnimation("boot-splash.gif")
	if err != nil {
		t.Fatal(err)
	}
	if len(animation.Image) < 2 {
		t.Fatal("the bundled splash must animate")
	}
}
