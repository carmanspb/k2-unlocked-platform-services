package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
	"log"
	"time"
)

type rpcMessage = moonraker.Message
type agent struct {
	*moonraker.Client
	service *service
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
	for id, method := range []string{c.StartMethod, c.EndMethod, c.PrintStartMethod, c.LayerStartMethod, c.PrintEndMethod} {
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
	if msg.Method == "" {
		return nil
	}
	var value any
	var err error
	switch msg.Method {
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
	case c.LayerStartMethod:
		value = map[string]bool{"accepted": a.service.layerStart()}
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
	return a.respond(msg.ID, value, err)
}

func serveAgent(ctx context.Context, c config, s *service) {
	moonraker.Serve(ctx, c.MoonrakerSocket, func(client *moonraker.Client) error {
		a := &agent{client, s}
		if err := a.register(c); err != nil {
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
