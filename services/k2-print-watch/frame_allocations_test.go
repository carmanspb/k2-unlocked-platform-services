package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
)

type frameTransport func(*http.Request) (*http.Response, error)

func (f frameTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func frameFixture(data []byte) *service {
	s := newService(config{CameraTimeoutMS: 1000})
	s.client = &http.Client{Transport: frameTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/octet-stream"}}, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data))}, nil
	})}
	return s
}

func TestNV12ReadBoundaries(t *testing.T) {
	for _, size := range []int{nv12FrameSize - 1, nv12FrameSize, nv12FrameSize + 1} {
		data := bytes.Repeat([]byte{0x71}, size)
		got, err := frameFixture(data).frameURL(context.Background(), "http://synthetic/frame", true)
		if size != nv12FrameSize {
			if err == nil {
				t.Fatalf("accepted %d bytes", size)
			}
			continue
		}
		if err != nil || !bytes.Equal(data, got) {
			t.Fatalf("valid frame changed: len=%d err=%v", len(got), err)
		}
	}
}

func BenchmarkNV12FrameFetch(b *testing.B) {
	s := frameFixture(make([]byte, nv12FrameSize))
	b.ReportAllocs()
	b.SetBytes(nv12FrameSize)
	for b.Loop() {
		if _, err := s.frameURL(context.Background(), "http://synthetic/frame", true); err != nil {
			b.Fatal(err)
		}
	}
}
