// k2-timelapse records compressed camera frames at layer starts and during long layers.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const (
	cameraSocket  = "/run/k2-unlocked/camera/keyframe.sock"
	printerSocket = "/run/k2-unlocked/moonraker/moonraker.sock"
	scratch       = "/mnt/UDISK/.k2-unlocked/scratch/timelapse"
	library       = "/mnt/UDISK/printer_data/timelapse"
	enableMarker  = ".k2-unlocked/timelapse.enabled"
)

type layers struct {
	Current int `json:"current_layer"`
	Total   int `json:"total_layer"`
}
type stats struct {
	Filename string
	State    string
	Info     *layers
	Progress int
	Started  bool
	Elapsed  float64
}

func (s *stats) merge(data json.RawMessage, config settings) (bool, error) {
	var update struct {
		Print json.RawMessage             `json:"print_stats"`
		SD    struct{ Progress *float64 } `json:"virtual_sdcard"`
	}
	if err := json.Unmarshal(data, &update); err != nil {
		return false, err
	}
	previous := *s
	if len(update.Print) > 0 {
		if err := s.mergePrint(update.Print); err != nil {
			return false, err
		}
	}
	changed := s.Filename != previous.Filename || s.State != previous.State ||
		s.Started != previous.Started || s.Elapsed != previous.Elapsed || !sameLayers(s.Info, previous.Info)
	if progress := update.SD.Progress; progress != nil && *progress >= 0 && *progress <= 1 {
		// Files without SET_PRINT_STATS_INFO still receive a short clip
		// of samples, evenly spaced by G-code progress rather than wall time.
		bucket := int(*progress * float64(config.fallbackFrames))
		changed = changed || (s.State == "printing" && s.withoutLayers() && bucket != s.Progress)
		s.Progress = bucket
	}
	return changed, nil
}

func sameLayers(a, b *layers) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (s stats) withoutLayers() bool { return s.Info == nil || s.Info.Total <= 0 }

func (s *stats) mergePrint(data json.RawMessage) error {
	var delta struct {
		Filename      *string
		State         *string
		Info          json.RawMessage
		PrintDuration *float64 `json:"print_duration"`
	}
	if err := json.Unmarshal(data, &delta); err != nil {
		return err
	}
	newFile := delta.Filename != nil && *delta.Filename != s.Filename
	restarting := delta.State != nil && *delta.State == "printing" && s.State != "printing" && s.State != "paused"
	if newFile || restarting {
		s.Info = nil
		s.Progress = 0
		s.Started = false
		s.Elapsed = 0
	}
	if delta.Filename != nil {
		s.Filename = *delta.Filename
	}
	if delta.State != nil {
		s.State = *delta.State
	}
	if delta.PrintDuration != nil && *delta.PrintDuration > 0 {
		s.Started = true
		s.Elapsed = max(s.Elapsed, *delta.PrintDuration)
	}
	if len(delta.Info) > 0 {
		var info *layers
		if err := json.Unmarshal(delta.Info, &info); err != nil {
			return err
		}
		s.Info = info
	}
	return nil
}

func (r *recorder) listen(client *moonraker.Client) error {
	if err := client.Deadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	raw, err := client.Subscribe(map[string][]string{"print_stats": {"filename", "state", "info", "print_duration"}, "virtual_sdcard": {"progress"}})
	if err != nil {
		return err
	}
	if err = client.Deadline(time.Time{}); err != nil {
		return err
	}
	log.Print("subscribed to Moonraker print status")
	var s stats
	initial := true
	for {
		changed, err := s.merge(raw, r.config)
		if err != nil {
			return err
		}
		if initial || changed {
			r.update(s)
			initial = false
		}
		raw, err = nextUpdate(client)
		if err != nil {
			return err
		}
	}
}

func nextUpdate(client *moonraker.Client) (json.RawMessage, error) {
	for {
		msg, err := client.Read()
		if err != nil {
			return nil, err
		}
		switch msg.Method {
		case "notify_klippy_disconnected", "notify_klippy_shutdown", "notify_klippy_ready":
			return nil, errors.New("Klipper state changed")
		case "notify_status_update":
			var params []json.RawMessage
			if json.Unmarshal(msg.Params, &params) != nil || len(params) == 0 {
				return nil, errors.New("invalid status update")
			}
			return params[0], nil
		}
	}
}

type printMetadata struct {
	Layers  int     `json:"layer_count"`
	Seconds float64 `json:"estimated_time"`
}

func readPrintMetadata(ctx context.Context, socket, filename string) (printMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return printMetadata{}, err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return printMetadata{}, err
	}
	data, err := moonraker.New(conn).Request(1, "server.files.metadata", map[string]string{"filename": filename})
	if err != nil {
		return printMetadata{}, err
	}
	var metadata printMetadata
	err = json.Unmarshal(data, &metadata)
	return metadata, err
}

func captureEnabled(root *os.Root) (bool, error) {
	info, err := root.Lstat(enableMarker)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%s must be a regular file", enableMarker)
	}
	return true, nil
}

func main() {
	log.Print("starting timelapse recorder")
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	root, err := udisk.Open(udisk.Mount, udisk.Device)
	if err != nil {
		log.Fatal(err)
	}
	defer root.Close()
	r := recorder{config: loadSettings(root), ctx: ctx, dir: scratch, out: library, socket: cameraSocket, metadata: func(filename string) (printMetadata, error) {
		return readPrintMetadata(ctx, printerSocket, filename)
	}, enabled: func() bool {
		enabled, err := captureEnabled(root)
		if err != nil {
			log.Printf("read timelapse switch: %v", err)
		}
		return enabled
	}}
	log.Printf("timelapse recorder ready: enabled=%t, output_fps=%d", r.enabled(), r.config.fps)
	r.recover()
	r.render = make(chan struct{}, 1)
	r.queueRender()
	done := make(chan struct{})
	retry := make(chan os.Signal, 1)
	signal.Notify(retry, syscall.SIGUSR1)
	defer signal.Stop(retry)
	go func() { defer close(done); r.renderer(retry) }()
	defer func() { cancel(); <-done }()
	defer r.stop()
	moonraker.Serve(ctx, printerSocket, r.listen, r.stop)
}
