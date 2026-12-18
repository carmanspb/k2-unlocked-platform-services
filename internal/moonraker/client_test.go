package moonraker

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"
)

func TestAgentRejectsOversizedMessage(t *testing.T) {
	a := &Client{reader: bufio.NewReader(strings.NewReader(strings.Repeat("x", MaxMessage+1) + "\x03"))}
	if _, err := a.Read(); err == nil || err.Error() != "Moonraker message too large" {
		t.Fatalf("oversized message: %v", err)
	}
}

func TestSubscribeAndReceive(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	client.SetDeadline(time.Now().Add(2 * time.Second))
	go func() {
		defer server.Close()
		req, err := New(server).Read()
		if err != nil || req.Method != "printer.objects.subscribe" || string(req.Params) != `{"objects":{"print_stats":["state"]}}` {
			return
		}
		server.Write([]byte(`{"id":1,"result":{"status":{"print_stats":{"state":"printing"}}}}` + "\x03" + `{"method":"notify_status_update","params":[{"print_stats":{"state":"complete"}},2]}` + "\x03"))
	}()
	c := New(client)
	snap, err := c.Subscribe(map[string][]string{"print_stats": {"state"}})
	if err != nil || string(snap) != `{"print_stats":{"state":"printing"}}` {
		t.Fatal(string(snap), err)
	}
	msg, err := c.Read()
	if err != nil || msg.Method != "notify_status_update" {
		t.Fatal(msg, err)
	}
}
