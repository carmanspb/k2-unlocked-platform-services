package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

func listenControl(path string) (*net.UnixListener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("Print Watch control path is not a socket")
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return nil, errors.New("Print Watch control socket is already active")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0660); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func (s *service) serveControl(ctx context.Context, listener *net.UnixListener) error {
	defer listener.Close()
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		s.exchangeControl(ctx, conn)
		conn.Close()
	}
}

func (s *service) exchangeControl(ctx context.Context, conn *net.UnixConn) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return
	}
	line, err := control.ReadLine(conn, control.RequestLimit)
	if err != nil {
		return
	}
	reply := s.handleControl(ctx, line)
	if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err == nil {
		_ = json.NewEncoder(conn).Encode(reply)
	}
}

func (s *service) handleControl(ctx context.Context, line []byte) control.Response {
	var req control.Request
	var args struct {
		Feature string `json:"feature"`
		Enabled *bool  `json:"enabled"`
	}
	if control.Decode(line, &req) != nil || req.Version != 1 ||
		control.Decode(req.Params, &args) != nil ||
		(args.Feature != "bed_debris" && args.Feature != "failed_print" && args.Feature != "no_extrusion") {
		return controlFailure("invalid_request", "Invalid Print Watch request.")
	}
	switch req.Method {
	case "print_watch.get":
		if args.Enabled == nil {
			state, _ := s.featureState(args.Feature)
			return control.Response{Result: state}
		}
	case "print_watch.set":
		if args.Enabled != nil {
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			state, err := s.setFeature(ctx, args.Feature, *args.Enabled)
			if err != nil {
				return controlFailure("operation_failed", "Could not apply the Print Watch setting.")
			}
			return control.Response{Result: state}
		}
	default:
		return controlFailure("unknown_method", "Unknown Print Watch method.")
	}
	return controlFailure("invalid_request", "Invalid Print Watch request.")
}

func controlFailure(code, message string) control.Response {
	return control.Response{Error: &control.APIError{Code: code, Message: message}}
}
