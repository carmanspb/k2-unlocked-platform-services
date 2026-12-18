package main

import (
	"bufio"
	"encoding/json"
	"net"

	mrclient "github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
	"testing"
)

func TestAgentRegistersMethodsWithoutSubscription(t *testing.T) {
	client, moonraker := net.Pipe()
	defer client.Close()
	defer moonraker.Close()
	c := config{AgentName: "k2-print-watch", StartMethod: "print_watch_bed_rise_start", EndMethod: "print_watch_bed_rise_end",
		PrintStartMethod: "print_watch_print_started", LayerStartMethod: "print_watch_layer_started", PrintEndMethod: "print_watch_print_ended"}
	done := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(moonraker)
		for _, want := range []string{"server.connection.identify", "connection.register_remote_method", "connection.register_remote_method",
			"connection.register_remote_method", "connection.register_remote_method", "connection.register_remote_method"} {
			data, err := reader.ReadBytes(3)
			if err != nil {
				done <- err
				return
			}
			var request rpcMessage
			if err := json.Unmarshal(data[:len(data)-1], &request); err != nil {
				done <- err
				return
			}
			if request.Method != want {
				done <- &unexpectedMethod{got: request.Method, want: want}
				return
			}
			response, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": "ok"})
			_, err = moonraker.Write(append(response, 3))
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	a := &agent{Client: mrclient.New(client), service: newService(c)}
	if err := a.register(c); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAgentFeatureToggle(t *testing.T) {
	client, moonraker := net.Pipe()
	defer client.Close()
	defer moonraker.Close()
	c := config{EnabledMethod: "print_watch_set_enabled", FeatureMethod: "print_watch_feature_get"}
	s := newService(c)
	a := &agent{Client: mrclient.New(client), service: s}
	for _, test := range []struct {
		method  string
		params  string
		wantErr bool
	}{
		{c.FeatureMethod, `{"feature":"failed_print"}`, false},
		{c.EnabledMethod, `{"feature":"unknown","enabled":true}`, true},
		{c.EnabledMethod, `{"feature":"failed_print","enabled":true}`, false},
		{c.EnabledMethod, `{"feature":"bed_debris","enabled":true}`, false},
		{c.EnabledMethod, `{"feature":"bed_debris","enabled":false}`, false},
	} {
		done := make(chan error, 1)
		go func() {
			done <- a.dispatch(c, rpcMessage{Method: test.method, ID: []byte("1"), Params: []byte(test.params)})
		}()
		response, err := bufio.NewReader(moonraker).ReadBytes(3)
		if err != nil {
			t.Fatal(err)
		}
		var got rpcMessage
		if err := json.Unmarshal(response[:len(response)-1], &got); err != nil {
			t.Fatal(err)
		}
		if (len(got.Error) != 0) != test.wantErr {
			t.Fatalf("params %s: response %s", test.params, response)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if s.status().Enabled {
		t.Fatal("disable did not update the running service")
	}
}

type unexpectedMethod struct{ got, want string }

func (e *unexpectedMethod) Error() string { return "got " + e.got + ", want " + e.want }
