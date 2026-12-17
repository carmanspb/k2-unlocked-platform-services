package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type bufferCloser struct{ bytes.Buffer }

func (*bufferCloser) Close() error { return nil }

func TestNV12FetchAndDiagnosticJPEG(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xd9}
	raw := bytes.Repeat([]byte{128}, nv12FrameSize)
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/raw" {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(raw)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpeg)
	}))
	defer camera.Close()
	s := newService(config{CameraTimeoutMS: 1000})
	frame, nv12, _, _, err := s.nextFrame(context.Background(), false, camera.URL+"/jpeg", camera.URL+"/raw")
	if err != nil || !nv12 || !bytes.Equal(frame, raw) {
		t.Fatalf("raw frame: nv12=%t bytes=%d error=%v", nv12, len(frame), err)
	}
	frame, nv12, _, _, err = s.nextFrame(context.Background(), true, camera.URL+"/jpeg", camera.URL+"/raw")
	if err != nil || nv12 || !bytes.Equal(frame, jpeg) {
		t.Fatalf("capture JPEG: nv12=%t bytes=%d error=%v", nv12, len(frame), err)
	}
	frame, nv12, _, _, err = s.nextFrame(context.Background(), false, camera.URL+"/jpeg", camera.URL+"/missing")
	if err == nil || nv12 || len(frame) != 0 {
		t.Fatalf("missing NV12 route unexpectedly fell back: nv12=%t bytes=%d error=%v", nv12, len(frame), err)
	}
}

func TestNV12RejectsWrongLength(t *testing.T) {
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(make([]byte, nv12FrameSize-1))
	}))
	defer camera.Close()
	s := newService(config{CameraTimeoutMS: 1000})
	if _, err := s.frameURL(context.Background(), camera.URL, true); err == nil {
		t.Fatal("accepted truncated NV12 frame")
	}
}

func TestRunnerNV12Framing(t *testing.T) {
	written := &bufferCloser{}
	r := &modelRunner{stdin: written, stdout: io.NopCloser(bytes.NewReader(make([]byte, 4)))}
	frame := make([]byte, nv12FrameSize)
	if _, err := r.infer(frame, true); err != nil {
		t.Fatal(err)
	}
	got := written.Bytes()
	if len(got) != 4+nv12FrameSize || binary.LittleEndian.Uint32(got[:4]) != uint32(nv12FrameSize)|nv12FrameFlag {
		t.Fatalf("wrong NV12 framing: bytes=%d header=%x", len(got), got[:4])
	}
}
