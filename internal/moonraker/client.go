// Package moonraker provides a single-reader JSON-RPC session over Moonraker IPC.
package moonraker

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

const MaxMessage = 64 * 1024

type Message struct {
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	ID     json.RawMessage `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}

type Client struct {
	reader *bufio.Reader
	conn   net.Conn
}

func (a *Client) Write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, 3)
	return writeFrame(a.conn, data)
}

func (a *Client) Read() (Message, error) {
	var data []byte
	for {
		chunk, err := a.reader.ReadSlice(3)
		if len(data)+len(chunk) > MaxMessage {
			return Message{}, errors.New("Moonraker message too large")
		}
		data = append(data, chunk...)
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return Message{}, err
		}
	}
	var msg Message
	if err := json.Unmarshal(data[:len(data)-1], &msg); err != nil {
		return Message{}, err
	}
	return msg, nil
}

func New(conn net.Conn) *Client              { return &Client{conn: conn, reader: bufio.NewReader(conn)} }
func (a *Client) Deadline(t time.Time) error { return a.conn.SetDeadline(t) }
func writeFrame(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func (a *Client) Request(id int, method string, params any) (json.RawMessage, error) {
	if err := a.Write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	for {
		msg, err := a.Read()
		if err != nil {
			return nil, err
		}
		if bytes.Equal(msg.ID, []byte(fmt.Sprint(id))) {
			if len(msg.Error) > 0 {
				return nil, fmt.Errorf("Moonraker %s: %s", method, msg.Error)
			}
			return msg.Result, nil
		}
	}
}

func (a *Client) Subscribe(objects map[string][]string) (json.RawMessage, error) {
	raw, err := a.Request(1, "printer.objects.subscribe", map[string]any{"objects": objects})
	if err != nil {
		return nil, err
	}
	var reply struct{ Status json.RawMessage }
	if err = json.Unmarshal(raw, &reply); err != nil {
		return nil, err
	}
	if len(reply.Status) == 0 {
		return nil, errors.New("missing subscription status")
	}
	return reply.Status, nil
}

func session(ctx context.Context, path string, run func(*Client) error) error {
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	return run(New(conn))
}

func Serve(ctx context.Context, path string, run func(*Client) error, disconnected func()) {
	for ctx.Err() == nil {
		err := session(ctx, path, run)
		disconnected()
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, io.EOF) {
			log.Printf("Moonraker connection ended: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
