package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func alertPrintService(t *testing.T, result http.HandlerFunc) (*service, *atomic.Int32) {
	t.Helper()
	s := loadingPrintService(t)
	var calls atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); result(w, r) }))
	t.Cleanup(endpoint.Close)
	camera := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xd9})
	}))
	t.Cleanup(camera.Close)
	s.config.PrintResultURL = endpoint.URL
	s.config.PrintCameraURL = camera.URL
	s.config.PrintCaptureDir = filepath.Join(t.TempDir(), "captures")
	s.config.CaptureIntervalMS = 50
	s.config.MinLayerMS = 100
	s.config.PrintThreshold = .75
	s.config.CameraTimeoutMS = 1000
	s.config.PrintInferenceTimeoutMS = 1000
	s.config.ResultTimeoutMS = 100
	script := "#!/bin/sh\nprintf R\ni=0\nwhile [ $i -lt 200 ]; do printf '\\000\\000\\000\\100'; i=$((i + 1)); done\nexec sleep 30\n"
	if err := os.WriteFile(s.config.RunnerPath, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.printEnd(context.Background()) })
	return s, &calls
}

func TestFailedPrintRetriesRejectedDelivery(t *testing.T) {
	var attempt atomic.Int32
	s, calls := alertPrintService(t, func(w http.ResponseWriter, r *http.Request) {
		if attempt.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"result":{"accepted":false}}`))
			return
		}
		_, _ = w.Write([]byte(`{"result":{"accepted":true}}`))
	})
	if started, err := s.printStart(); err != nil || !started {
		t.Fatalf("start: %v %v", started, err)
	}
	waitForPrintState(t, func() bool { return s.status().FailedPrint.NotifyAccepted })
	if calls.Load() != 2 {
		t.Fatalf("sent %d notifications, want rejected attempt and accepted retry", calls.Load())
	}
	for range 3 {
		s.layerStart()
		time.Sleep(20 * time.Millisecond)
	}
	if calls.Load() != 2 {
		t.Fatal("retried an accepted notification")
	}
}

func TestFailedPrintRetriesDeliveryTimeout(t *testing.T) {
	var attempt atomic.Int32
	s, calls := alertPrintService(t, func(w http.ResponseWriter, r *http.Request) {
		if attempt.Add(1) == 1 {
			time.Sleep(200 * time.Millisecond)
			return
		}
		_, _ = w.Write([]byte(`{"result":{"accepted":true}}`))
	})
	if _, err := s.printStart(); err != nil {
		t.Fatal(err)
	}
	waitForPrintState(t, func() bool { return s.status().FailedPrint.NotifyAccepted })
	if calls.Load() != 2 {
		t.Fatalf("notification attempts=%d", calls.Load())
	}
}
