package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"testing"

	mrclient "github.com/carmanspb/k2-unlocked-platform-services/internal/moonraker"
)

func replayConfig() config {
	return config{NoExtrusionEnabled: true,
		NoExtrusionWindow: 3, NoExtrusionWindows: 2, NoExtrusionMinForward: 8,
		NoExtrusionRatio: .5, NoExtrusionSlack: 12, NoExtrusionMinDuty: .5,
		NoExtrusionMaxAge: 2.5, NoExtrusionReverseMM: 2, NoExtrusionMaxRate: 100}
}

func TestNoExtrusionReplay(t *testing.T) {
	var cases []struct {
		Name   string `json:"name"`
		Alerts int    `json:"alerts"`
		Steps  []struct {
			Samples    int     `json:"samples"`
			E          float64 `json:"e"`
			CFS        float64 `json:"cfs"`
			Age        float64 `json:"age"`
			State      string  `json:"state"`
			Slot       int     `json:"slot"`
			Epoch      int64   `json:"epoch"`
			Session    int64   `json:"session"`
			Generation int64   `json:"generation"`
			Excluded   int64   `json:"excluded"`
		} `json:"steps"`
	}
	raw, err := os.ReadFile("testdata/no_extrusion_replay.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range cases {
		t.Run(scenario.Name, func(t *testing.T) {
			// Dispatch through the real Moonraker notification handler with no
			// client connection, camera, or model. Any RPC write fails the test.
			c := replayConfig()
			a := &agent{service: newService(c)}
			a.resetMotion("unknown")
			s := motionSample{Source: "test executed trajectory", Session: 1, Epoch: 1}
			slot, travel := 1, 100.
			var last *noExtrusionEvent
			alerts := 0
			for _, step := range scenario.Steps {
				for range step.Samples {
					s.State = step.State
					if s.State == "" {
						s.State = "sample"
					}
					if step.Slot != 0 {
						slot = step.Slot
					}
					if step.Epoch != 0 {
						s.Epoch = step.Epoch
					}
					if step.Session != 0 {
						s.Session = step.Session
					}
					s.Generation = step.Generation
					s.Excluded += step.Excluded
					s.Sequence++
					s.Time++
					s.Request = s.Time - .1
					s.Forward += step.E
					if step.E > 0 {
						s.Deposition++
					}
					travel -= step.CFS
					// Keep each sample's pointer values immutable.
					slotNow, travelNow := slot, travel
					s.Slot, s.Encoder = &slotNow, &travelNow
					status := map[string]any{motionObject: map[string]any{"sample": s}}
					params, err := json.Marshal([]any{status, s.Time + step.Age})
					if err != nil {
						t.Fatal(err)
					}
					if err := a.dispatch(c, rpcMessage{Method: "notify_status_update", Params: params}); err != nil {
						t.Fatal(err)
					}
					event := a.service.status().NoExtrusion.LastEvent
					if event != last {
						alerts++
						last = event
						if event.Slot != slot || event.Source != s.Source || event.Windows < 2 ||
							event.WindowSeconds < 6 || event.SampleAge > c.NoExtrusionMaxAge ||
							event.ForwardMM*c.NoExtrusionRatio-event.TravelMM <= c.NoExtrusionSlack {
							t.Fatalf("invalid event: %+v", event)
						}
					}
				}
			}
			if alerts != scenario.Alerts {
				t.Fatalf("got %d events, want %d, last=%+v", alerts, scenario.Alerts, last)
			}
		})
	}
}

func TestNoExtrusionUnavailableAndReconnect(t *testing.T) {
	c := replayConfig()
	a := &agent{service: newService(c)}
	a.updateMotion(json.RawMessage(`{}`), 0, true)
	if got := a.service.status().NoExtrusion.State; got != "unavailable" {
		t.Fatalf("missing status object: %s", got)
	}
	a.service.motion.reported = true
	if err := a.dispatch(c, rpcMessage{Method: "notify_klippy_disconnected"}); err != nil {
		t.Fatal(err)
	}
	if a.service.motion.reported || a.service.status().NoExtrusion.State != "unknown" {
		t.Fatal("Klipper disconnect did not reset detection")
	}
	c.NoExtrusionEnabled = false
	d := noExtrusionDetector{config: c}
	d.observe(motionSample{}, 0)
	if d.state != "disabled" {
		t.Fatalf("disabled detector: %s", d.state)
	}
}

func TestNoExtrusionUsesExistingSubscription(t *testing.T) {
	client, peer := net.Pipe()
	defer client.Close()
	defer peer.Close()
	c := replayConfig()
	a := &agent{Client: mrclient.New(client), service: newService(c)}
	done := make(chan error, 1)
	go func() { done <- a.subscribeLight() }()
	data, err := bufio.NewReader(peer).ReadBytes(3)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var request struct {
		Method string `json:"method"`
		Params struct {
			Objects map[string][]string `json:"objects"`
		} `json:"params"`
	}
	if err := json.Unmarshal(data[:len(data)-1], &request); err != nil {
		t.Fatal(err)
	}
	objects := request.Params.Objects
	if request.Method != "printer.objects.subscribe" ||
		strings.Join(objects[motionObject], ",") != "sample" ||
		strings.Join(objects[chamberLight], ",") != "value" ||
		strings.Join(objects["print_stats"], ",") != "state,info" {
		t.Fatalf("unexpected subscription: %s", data)
	}
}

func TestNoExtrusionSettingsInPrintWatchCFG(t *testing.T) {
	c, err := readConfig("config.cfg")
	if err != nil || c.NoExtrusionEnabled || c.PrintObserveOnly || c.LegacyEncoderDirection != 0 ||
		c.NoExtrusionWindows < 2 || c.NoExtrusionSlack <= 0 {
		t.Fatalf("bundled config: %+v, %v", c, err)
	}
	raw, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	for _, optional := range []string{"failed_print_observe_only", "no_extrusion_encoder_direction"} {
		if strings.Contains(string(raw), optional) {
			t.Fatalf("optional setting %s is listed in the shipped config", optional)
		}
	}
	body := strings.ReplaceAll(string(raw), "no_extrusion_enabled = false", "no_extrusion_enabled = true")
	body += "\nno_extrusion_encoder_direction = -1\n"
	path := filepath.Join(t.TempDir(), "print-watch.cfg")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, err = readConfig(path)
	if err != nil || !c.NoExtrusionEnabled || c.LegacyEncoderDirection != -1 {
		t.Fatalf("configured tuning: %+v, %v", c, err)
	}
}

func TestNoExtrusionFeatureTogglePersistsAndClearsEvidence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "print-watch.cfg")
	seed, err := os.ReadFile("config.cfg")
	if err != nil {
		t.Fatal(err)
	}
	// Reproduce installed configs that contain the former unconfigured value.
	body := string(seed) + "\nno_extrusion_encoder_direction = 0\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	s := newService(c)
	s.configPath = path
	a := &agent{service: s}
	a.updateMotion(json.RawMessage(`{"print_watch_motion":{"sample":{"state":"inactive"}}}`), 1, true)
	for _, want := range []bool{true, false, true} {
		s.motion.windows = 2
		line, err := json.Marshal(map[string]any{
			"version": 1, "method": "print_watch.set",
			"params": map[string]any{"feature": "no_extrusion", "enabled": want},
		})
		if err != nil {
			t.Fatal(err)
		}
		reply := s.handleControl(context.Background(), line)
		state, ok := reply.Result.(map[string]any)
		if reply.Error != nil || !ok || state["enabled"] != want || state["available"] != true ||
			s.motion.windows != 0 {
			t.Fatalf("toggle %t did not apply: %+v", want, reply)
		}
		saved, err := readConfig(s.configPath)
		if err != nil || saved.NoExtrusionEnabled != want || saved.LegacyEncoderDirection != 0 ||
			saved.Enabled || saved.PrintEnabled {
			t.Fatalf("unexpected persistent config: %+v, %v", saved, err)
		}
	}
}

type eventTransport func(*http.Request) (*http.Response, error)

func (f eventTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestNoExtrusionPublishesDedicatedEventOnce(t *testing.T) {
	c := replayConfig()
	c.NoExtrusionResultURL = "http://127.0.0.1:7125/printer/print_watch/no_extrusion"
	a := &agent{service: newService(c)}
	calls := 0
	a.service.client.Transport = eventTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		var event noExtrusionEvent
		if err := json.NewDecoder(req.Body).Decode(&event); err != nil {
			t.Fatal(err)
		}
		if req.Method != "POST" || req.URL.Path != "/printer/print_watch/no_extrusion" ||
			event.Message != "suspected no extrusion" ||
			event.Title != "Filament may not be extruding" || event.Slot != 2 ||
			event.Session != 1 || event.Epoch != 1 || event.Generation != 3 {
			t.Fatalf("unexpected result request: %s %s %+v", req.Method, req.URL, event)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`{"result":{"accepted":true}}`))}, nil
	})
	slot, encoder := 2, 0.
	for i := range 24 {
		at := float64(i + 1)
		sample := motionSample{State: "waiting_for_deposition",
			Sequence: int64(i + 1), Session: 1, Slot: &slot, Epoch: 1, Generation: 3,
			Time: at, Request: at - .1, Encoder: &encoder, Source: "test trajectory"}
		if i >= 8 {
			sample.State = "sample"
			sample.Forward = float64(i-7) * 5
			sample.Deposition = float64(i - 7)
		}
		status, err := json.Marshal(map[string]any{motionObject: map[string]any{"sample": sample}})
		if err != nil {
			t.Fatal(err)
		}
		a.updateMotion(status, at, false)
		if i < 14 && (calls != 0 || (i < 8 && a.service.motion.prev != nil)) {
			t.Fatalf("reported or compared before enough executed deposition at sample %d", i)
		}
	}
	if calls != 1 || a.service.status().NoExtrusion.Delivery != "accepted" {
		t.Fatalf("got %d events, status %+v", calls, a.service.status().NoExtrusion)
	}
}

func TestNoExtrusionLearnsDirectionFromDeposition(t *testing.T) {
	for _, sign := range []int{-1, 1} {
		t.Run(fmt.Sprint(sign), func(t *testing.T) {
			c := replayConfig()
			c.LegacyEncoderDirection = -sign // An installed setting cannot override live evidence.
			d := noExtrusionDetector{config: c}
			slot := 1
			s := motionSample{State: "sample", Session: 1, Epoch: 1, Source: "test", Slot: &slot}
			encoder := 100.
			step := func(feed float64) *noExtrusionEvent {
				s.Sequence++
				s.Time++
				s.Request = s.Time
				s.Forward += 5
				s.Deposition++
				encoder += feed
				value := encoder
				s.Encoder = &value
				return d.observe(s, s.Time)
			}
			if got := d.encoderDirection(); got != -1 {
				t.Fatalf("default direction = %v, want -1", got)
			}
			for range 10 {
				if event := step(float64(sign) * 5); event != nil {
					t.Fatalf("healthy feed was reported: %+v", event)
				}
			}
			if d.direction != sign {
				t.Fatalf("learned direction = %d, want %d", d.direction, sign)
			}
			events := 0
			for range 12 {
				if step(0) != nil {
					events++
				}
			}
			if events != 1 {
				t.Fatalf("zero-flow episodes = %d, want 1", events)
			}
			s.Epoch++
			step(0)
			if d.direction != 0 || d.encoderDirection() != -1 {
				t.Fatal("new tracking epoch retained learned direction")
			}
		})
	}
}

func TestNoExtrusionDoesNotLearnFromSingleCounterJump(t *testing.T) {
	d := noExtrusionDetector{config: replayConfig()}
	slot := 1
	s := motionSample{State: "sample", Session: 1, Epoch: 1, Source: "test", Slot: &slot}
	for i := range 10 {
		s.Sequence++
		s.Time++
		s.Request = s.Time
		s.Forward += 5
		s.Deposition++
		value := 100.
		if i >= 3 {
			value = 112.
		}
		s.Encoder = &value
		d.observe(s, s.Time)
	}
	if d.direction != 0 || d.encoderDirection() != -1 {
		t.Fatal("a single encoder jump changed the default direction")
	}
}
