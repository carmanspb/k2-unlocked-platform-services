// Package control implements the local, versioned, one-request-per-connection API.
package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	Socket        = "/run/k2-unlocked/system.sock"
	RequestLimit  = 16 << 10
	ResponseLimit = 64 << 10
)

type Request struct {
	Version int             `json:"version"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

type Response struct {
	Result any       `json:"result,omitempty"`
	Error  *APIError `json:"error,omitempty"`
}

func Decode(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("unexpected data after JSON value")
	}
	return nil
}

func ReadLine(src io.Reader, max int) ([]byte, error) {
	reader := bufio.NewReaderSize(src, max+1)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	if len(line) > max {
		return nil, errors.New("message exceeds size limit")
	}
	return line, nil
}

func Call(ctx context.Context, socket, method string, result any) error {
	return CallWithParams(ctx, socket, method, nil, result)
}

func CallWithParams(ctx context.Context, socket, method string, params json.RawMessage, result any) error {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline := time.Now().Add(3 * time.Second)
	if end, ok := ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	if err := json.NewEncoder(conn).Encode(Request{Version: 1, Method: method, Params: params}); err != nil {
		return err
	}
	line, err := ReadLine(conn, ResponseLimit)
	if err != nil {
		return err
	}
	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  *APIError       `json:"error"`
	}
	if err := Decode(line, &reply); err != nil {
		return err
	}
	if reply.Error != nil {
		return reply.Error
	}
	if err := Decode(reply.Result, result); err != nil {
		return fmt.Errorf("invalid %s result: %w", method, err)
	}
	return nil
}
