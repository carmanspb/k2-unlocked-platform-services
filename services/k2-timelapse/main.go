// k2-timelapse records compressed camera frames on selected layer changes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os/signal"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const (
	cameraSocket   = "/run/k2-unlocked/camera/keyframe.sock"
	printerSocket  = "/run/k2-unlocked/moonraker/moonraker.sock"
	scratch        = "/mnt/UDISK/.k2-unlocked/scratch/timelapse"
	library        = "/mnt/UDISK/printer_data/timelapse"
	fps            = 15
	minimumSeconds = 2
)

// Match the stock three duration bands. Keep the integer +1 even for exact divisors.
func interval(total int) int {
	factor := 2
	if total > 900 {
		factor = 12
	} else if total > 150 {
		factor = 4
	}
	return total/(fps*(factor*minimumSeconds+1)) + 1
}

type layers struct {
	Current int `json:"current_layer"`
	Total   int `json:"total_layer"`
}
type stats struct {
	Filename string
	State    string
	Info     *layers
	Progress int
}

func (s *stats) merge(data json.RawMessage) (bool, error) {
	var update struct {
		Print json.RawMessage             `json:"print_stats"`
		SD    struct{ Progress *float64 } `json:"virtual_sdcard"`
	}
	if err := json.Unmarshal(data, &update); err != nil {
		return false, err
	}
	if len(update.Print) > 0 {
		if err := s.mergePrint(update.Print); err != nil {
			return false, err
		}
	}
	changed := len(update.Print) > 0
	if progress := update.SD.Progress; progress != nil && *progress >= 0 && *progress <= 1 {
		// Files without SET_PRINT_STATS_INFO still receive up to five seconds
		// of samples, evenly spaced by G-code progress rather than wall time.
		bucket := int(*progress * (5 * fps))
		changed = changed || (s.State == "printing" && s.withoutLayers() && bucket != s.Progress)
		s.Progress = bucket
	}
	return changed, nil
}

func (s stats) withoutLayers() bool { return s.Info == nil || s.Info.Total <= 0 }

func (s *stats) mergePrint(data json.RawMessage) error {
	var delta struct {
		Filename *string
		State    *string
		Info     json.RawMessage
	}
	if err := json.Unmarshal(data, &delta); err != nil {
		return err
	}
	if delta.Filename != nil && *delta.Filename != s.Filename {
		s.Filename = *delta.Filename
		s.Info = nil
		s.Progress = 0
	}
	if delta.State != nil {
		s.State = *delta.State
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
	raw, err := client.Subscribe(map[string][]string{"print_stats": {"filename", "state", "info"}, "virtual_sdcard": {"progress"}})
	if err != nil {
		return err
	}
	if err = client.Deadline(time.Time{}); err != nil {
		return err
	}
	var s stats
	for {
		changed, err := s.merge(raw)
		if err != nil {
			return err
		}
		if changed {
			r.update(s)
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

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	root, err := udisk.Open(udisk.Mount, udisk.Device)
	if err != nil {
		log.Fatal(err)
	}
	defer root.Close()
	r := recorder{ctx: ctx, dir: scratch, out: library, socket: cameraSocket, enabled: func() bool {
		info, err := root.Lstat(".k2-unlocked/timelapse.enabled")
		return err == nil && info.Mode().IsRegular()
	}}
	r.recover()
	r.render = make(chan struct{}, 1)
	done := make(chan struct{})
	go func() { defer close(done); r.renderer() }()
	defer func() { cancel(); <-done }()
	defer r.stop()
	moonraker.Serve(ctx, printerSocket, r.listen, r.stop)
}
