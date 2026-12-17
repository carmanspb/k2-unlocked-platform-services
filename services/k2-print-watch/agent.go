package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"time"
)

const maxAgentMessage = 64 * 1024

type rpcMessage struct {
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	ID     json.RawMessage `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

type agent struct {
	reader  *bufio.Reader
	conn    net.Conn
	service *service
}

func (a *agent) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, 3)
	return writeAll(a.conn, data)
}

func (a *agent) read() (rpcMessage, error) {
	var data []byte
	for {
		chunk, err := a.reader.ReadSlice(3)
		if len(data)+len(chunk) > maxAgentMessage {
			return rpcMessage{}, errors.New("Moonraker message too large")
		}
		data = append(data, chunk...)
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return rpcMessage{}, err
		}
	}
	var msg rpcMessage
	if err := json.Unmarshal(data[:len(data)-1], &msg); err != nil {
		return rpcMessage{}, err
	}
	return msg, nil
}

func (a *agent) request(id int, method string, params any) error {
	if err := a.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	for {
		msg, err := a.read()
		if err != nil {
			return err
		}
		if bytes.Equal(msg.ID, []byte(fmt.Sprint(id))) {
			if len(msg.Error) != 0 {
				return fmt.Errorf("Moonraker %s: %s", method, msg.Error)
			}
			return nil
		}
	}
}

func (a *agent) register(c config) error {
	if err := a.conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	defer a.conn.SetDeadline(time.Time{})
	if err := a.request(1, "server.connection.identify", map[string]any{
		"client_name": c.AgentName, "version": "0.1.0", "type": "agent",
		"url": "https://github.com/carmanspb/k2-unlocked-platform-services",
	}); err != nil {
		return err
	}
	for id, method := range []string{c.StartMethod, c.EndMethod, c.PrintStartMethod, c.LayerStartMethod, c.PrintEndMethod} {
		if err := a.request(id+2, "connection.register_remote_method", map[string]any{"method_name": method}); err != nil {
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
	return a.write(message)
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
			switch body.Feature {
			case "bed_debris":
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				err = a.service.setEnabled(ctx, *body.Enabled)
				cancel()
				if err == nil {
					value, err = a.service.featureState(body.Feature)
				}
			case "failed_print":
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				err = a.service.setPrintEnabled(ctx, *body.Enabled)
				cancel()
				if err == nil {
					value, err = a.service.featureState(body.Feature)
				}
			default:
				err = errors.New("unsupported feature")
			}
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

func runAgent(ctx context.Context, c config, s *service) error {
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", c.MoonrakerSocket)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	a := &agent{reader: bufio.NewReader(conn), conn: conn, service: s}
	if err := a.register(c); err != nil {
		return err
	}
	for {
		msg, err := a.read()
		if err != nil {
			return err
		}
		if err := a.dispatch(c, msg); err != nil {
			return err
		}
	}
}

func serveAgent(ctx context.Context, c config, s *service) {
	for ctx.Err() == nil {
		err := runAgent(ctx, c, s)
		s.shutdown()
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, io.EOF) {
			log.Printf("Moonraker connection ended: %v", err)
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return
		}
	}
}
