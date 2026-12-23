package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
)

type rpcMessage = moonraker.Message
type agent struct {
	*moonraker.Client
	service          *service
	light            *float64
	lightRestoreFor  *float64
	printWatchActive *bool
	printState       *string
	lastPrintLayer   int
}

func (a *agent) register(c config) error {
	if err := a.Deadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	defer a.Deadline(time.Time{})
	if _, err := a.Request(1, "server.connection.identify", map[string]any{
		"client_name": c.AgentName, "version": "0.1.0", "type": "agent",
		"url": "https://github.com/carmanspb/k2-unlocked-platform-services",
	}); err != nil {
		return err
	}
	for id, method := range []string{c.StartMethod, c.EndMethod, c.PrintStartMethod, c.PrintEndMethod} {
		if _, err := a.Request(id+2, "connection.register_remote_method", map[string]any{"method_name": method}); err != nil {
			return err
		}
	}
	return nil
}

func (a *agent) respond(id json.RawMessage, value any, err error) error {
	if len(id) == 0 {
		return nil
	}
	message := map[string]any{"jsonrpc": "2.0", "id": id}
	if err == nil {
		message["result"] = value
	} else {
		message["error"] = map[string]any{"code": -32000, "message": err.Error()}
	}
	return a.Write(message)
}

func (a *agent) dispatch(c config, msg rpcMessage) error {
	switch string(msg.ID) {
	case `"chamber-light-subscribe"`:
		if len(msg.Error) != 0 {
			log.Printf("chamber light subscription failed: %s", msg.Error)
			return nil
		}
		var snapshot struct {
			Status    json.RawMessage `json:"status"`
			Eventtime float64         `json:"eventtime"`
		}
		if err := json.Unmarshal(msg.Result, &snapshot); err != nil {
			return fmt.Errorf("decode chamber light snapshot: %w", err)
		}
		a.updateMotion(snapshot.Status, snapshot.Eventtime, true)
		return a.updateSubscribedPrint(snapshot.Status, true)
	case `"chamber-light-on"`:
		requestedFor := a.lightRestoreFor
		a.lightRestoreFor = nil
		if len(msg.Error) != 0 {
			log.Printf("chamber light restore failed: %s", msg.Error)
		} else {
			log.Print("chamber light restore command accepted")
			if a.light != requestedFor {
				return a.restoreLight()
			}
		}
		return nil
	}
	if msg.Method == "" {
		return nil
	}
	var value any
	var err error
	switch msg.Method {
	case "notify_klippy_ready":
		a.resetMotion("unknown")
		return a.subscribeLight()
	case "notify_klippy_disconnected", "notify_klippy_shutdown":
		a.light = nil
		a.resetMotion("unknown")
		a.printWatchActive, a.printState = nil, nil
		return a.endSubscribedPrint()
	case "notify_status_update":
		var params []json.RawMessage
		if err := json.Unmarshal(msg.Params, &params); err == nil && len(params) != 0 {
			var eventtime float64
			if len(params) == 2 && json.Unmarshal(params[1], &eventtime) == nil {
				a.updateMotion(params[0], eventtime, false)
			}
			return a.updateSubscribedPrint(params[0], false)
		}
		return nil
	case c.StartMethod:
		var started bool
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		started, err = a.service.start(ctx)
		cancel()
		value = map[string]bool{"started": started}
	case c.EndMethod:
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err = a.service.end(ctx)
		cancel()
		value = map[string]bool{"ended": err == nil}
	case c.PrintStartMethod:
		var started bool
		started, err = a.service.printStart()
		value = map[string]bool{"started": started}
	case c.PrintEndMethod:
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err = a.service.printEnd(ctx)
		cancel()
		value = map[string]bool{"ended": err == nil}
	case c.StatusMethod:
		value = a.service.status()
	case c.FeatureMethod:
		var body struct {
			Feature string `json:"feature"`
		}
		if err = json.Unmarshal(msg.Params, &body); err == nil {
			value, err = a.service.featureState(body.Feature)
		}
	case c.ProbeMethod:
		var body struct {
			Format string `json:"format"`
		}
		if len(msg.Params) != 0 {
			err = json.Unmarshal(msg.Params, &body)
		}
		if err != nil {
			break
		}
		ctx, cancel := context.WithTimeout(context.Background(), a.service.config.cameraTimeout())
		started := time.Now()
		var frame []byte
		switch body.Format {
		case "":
			frame, err = a.service.frame(ctx)
		case "jpeg":
			frame, err = a.service.frameURL(ctx, c.CameraURL, false)
		case "nv12":
			if c.CameraNV12URL == "" {
				err = errors.New("NV12 camera URL is not configured")
			} else {
				frame, err = a.service.frameURL(ctx, c.CameraNV12URL, true)
			}
		default:
			err = errors.New("unsupported camera probe format")
		}
		cancel()
		if err == nil {
			value = map[string]any{"bytes": len(frame), "elapsed_ms": time.Since(started).Milliseconds()}
		}
	case c.EnabledMethod:
		var body struct {
			Feature string `json:"feature"`
			Enabled *bool  `json:"enabled"`
		}
		if err = json.Unmarshal(msg.Params, &body); err == nil && body.Enabled == nil {
			err = errors.New("enabled is required")
		}
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			value, err = a.service.setFeature(ctx, body.Feature, *body.Enabled)
			cancel()
		}
	default:
		if len(msg.ID) == 0 {
			return nil
		}
		err = errors.New("unknown agent method")
	}
	if err != nil && len(msg.ID) == 0 {
		log.Printf("agent method %s failed: %v", msg.Method, err)
	}
	if responseErr := a.respond(msg.ID, value, err); responseErr != nil {
		return responseErr
	}
	if msg.Method == c.StartMethod || msg.Method == c.PrintStartMethod {
		if result, ok := value.(map[string]bool); ok && result["started"] {
			return a.restoreLight()
		}
	}
	return nil
}

// Klipper's print_active flag becomes true after preparation. The
// snapshot also covers a print that started before this agent connected.
func (a *agent) updateSubscribedPrint(raw json.RawMessage, snapshot bool) error {
	if err := a.updateLight(raw); err != nil {
		return err
	}
	var status struct {
		Watch struct {
			Active *bool `json:"print_active"`
		} `json:"print_watch"`
		Stats struct {
			State *string `json:"state"`
			Info  struct {
				CurrentLayer int `json:"current_layer"`
			} `json:"info"`
		} `json:"print_stats"`
	}
	if json.Unmarshal(raw, &status) != nil {
		return nil
	}
	if snapshot {
		a.printWatchActive, a.printState = nil, nil
		a.lastPrintLayer = status.Stats.Info.CurrentLayer
	}
	if status.Watch.Active != nil {
		a.printWatchActive = status.Watch.Active
	}
	if status.Stats.State != nil {
		a.printState = status.Stats.State
	}
	if a.printWatchActive == nil || a.printState == nil {
		return nil
	}
	state := *a.printState
	a.service.setPrintEligible(*a.printWatchActive && state == "printing")
	lifecycleUpdate := status.Watch.Active != nil || status.Stats.State != nil
	if !*a.printWatchActive || (state != "printing" && state != "paused") {
		if lifecycleUpdate {
			return a.endSubscribedPrint()
		}
		return nil
	}
	started := false
	if lifecycleUpdate && state == "printing" {
		var err error
		started, err = a.service.ensurePrintMonitoring()
		if err != nil {
			log.Printf("failed print monitoring could not reattach: %v", err)
		}
	}
	if current := status.Stats.Info.CurrentLayer; current > a.lastPrintLayer {
		a.lastPrintLayer = current
		if state == "printing" {
			a.service.layerStart()
		}
	}
	if started {
		return a.restoreLight()
	}
	return nil
}

func (a *agent) endSubscribedPrint() error {
	a.lastPrintLayer = 0
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return a.service.printEnd(ctx)
}

func serveAgent(ctx context.Context, c config, s *service) {
	moonraker.Serve(ctx, c.MoonrakerSocket, func(client *moonraker.Client) error {
		a := &agent{Client: client, service: s}
		a.resetMotion("unknown")
		defer a.resetMotion("unknown")
		if err := a.register(c); err != nil {
			return err
		}
		if err := a.subscribeLight(); err != nil {
			return err
		}
		for {
			msg, err := a.Read()
			if err != nil {
				return err
			}
			if err = a.dispatch(c, msg); err != nil {
				return err
			}
		}
	}, s.shutdown)
}
