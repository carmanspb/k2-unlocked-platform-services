package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"math"
	"net/http"
	"time"
)

const motionObject = "print_watch_motion"
const defaultEncoderDirection = -1

type encoderDirectionProbe struct {
	prev, start *motionSample
	windows     int
	candidate   int
}

type motionSample struct {
	State      string   `json:"state"`
	Sequence   int64    `json:"sequence"`
	Session    int64    `json:"session"`
	Epoch      int64    `json:"epoch"`
	Generation int64    `json:"generation"`
	Slot       *int     `json:"slot"`
	Time       float64  `json:"time"`
	Request    float64  `json:"request_time"`
	Encoder    *float64 `json:"encoder_mm"`
	Forward    float64  `json:"forward_mm"`
	Deposition float64  `json:"deposition_seconds"`
	Excluded   int64    `json:"excluded"`
	Source     string   `json:"source"`
}

type noExtrusionEvent struct {
	Message       string  `json:"message"`
	Title         string  `json:"title"`
	Session       int64   `json:"print_session"`
	Epoch         int64   `json:"tracking_epoch"`
	Generation    int64   `json:"telemetry_generation"`
	Slot          int     `json:"slot"`
	Source        string  `json:"extrusion_source"`
	ForwardMM     float64 `json:"estimated_executed_forward_mm"`
	TravelMM      float64 `json:"measured_travel_mm"`
	SampleAge     float64 `json:"sample_age_seconds"`
	WindowSeconds float64 `json:"confirmation_seconds"`
	Windows       int     `json:"confirmation_windows"`
}

type noExtrusionStatus struct {
	State     string            `json:"state"`
	LastEvent *noExtrusionEvent `json:"last_event,omitempty"`
	Delivery  string            `json:"delivery,omitempty"`
}

type noExtrusionDetector struct {
	config             config
	state              string
	prev, start, first *motionSample
	identity           *motionSample
	windows            int
	reported           bool
	direction          int
	probe              encoderDirectionProbe
}

func (d *noExtrusionDetector) resetEvidence() {
	d.prev, d.start, d.first, d.windows = nil, nil, nil, 0
}

func (d *noExtrusionDetector) observe(s motionSample, now float64) *noExtrusionEvent {
	c := d.config
	if !c.NoExtrusionEnabled {
		d.state = "disabled"
		return nil
	}
	if s.State != "sample" {
		switch s.State {
		case "inactive", "unavailable", "waiting_for_deposition":
			d.state = s.State
		default:
			d.state = "unknown"
		}
		d.resetEvidence()
		d.probe = encoderDirectionProbe{}
		if s.State == "inactive" || s.State == "unavailable" {
			d.reported = false
		}
		return nil
	}
	age := now - s.Request
	if s.Slot == nil || s.Encoder == nil || s.Source == "" ||
		s.Time < s.Request || now < s.Time || age > c.NoExtrusionMaxAge {
		d.state = "unknown"
		d.resetEvidence()
		d.probe = encoderDirectionProbe{}
		return nil
	}
	d.state = "observing"
	if identity := d.identity; identity != nil && (s.Session != identity.Session ||
		s.Epoch != identity.Epoch || *s.Slot != *identity.Slot) {
		d.reported = false
		d.direction = 0
		d.probe = encoderDirectionProbe{}
		d.resetEvidence()
	}
	d.identity = &s
	d.learnDirection(s)
	if d.probe.candidate != 0 && float64(d.probe.candidate) != d.encoderDirection() {
		// Give a plausible opposite direction time to confirm before alerting.
		d.resetEvidence()
		return nil
	}
	if prev := d.prev; prev != nil {
		if s.Sequence == prev.Sequence {
			return nil
		}
		if !d.comparable(*prev, s) {
			d.resetEvidence()
		}
	}
	d.prev = &s
	if d.start == nil {
		d.start = &s
		return nil
	}
	if s.Time-d.start.Time < c.NoExtrusionWindow {
		return nil
	}
	return d.finishWindow(s, age)
}

func (d *noExtrusionDetector) encoderDirection() float64 {
	if d.direction != 0 {
		return float64(d.direction)
	}
	return defaultEncoderDirection
}

func (d *noExtrusionDetector) continuous(prev, s motionSample) bool {
	dt := s.Time - prev.Time
	return s.Sequence == prev.Sequence+1 && dt > 0 && dt <= d.config.NoExtrusionMaxAge &&
		s.Generation == prev.Generation && s.Excluded == prev.Excluded &&
		s.Forward >= prev.Forward && s.Deposition >= prev.Deposition && s.Source == prev.Source
}

func (d *noExtrusionDetector) plausibleTravel(prev, s motionSample) bool {
	c := d.config
	return math.Abs(*s.Encoder-*prev.Encoder) <= c.NoExtrusionMaxRate*(s.Time-prev.Time)+c.NoExtrusionSlack
}

func (d *noExtrusionDetector) comparable(prev, s motionSample) bool {
	if !d.continuous(prev, s) {
		return false
	}
	delta := (*s.Encoder - *prev.Encoder) * d.encoderDirection()
	if delta < -d.config.NoExtrusionReverseMM || !d.plausibleTravel(prev, s) {
		d.reported = false
		return false
	}
	return true
}

// Use comparable deposition windows to distinguish direction from a single
// reset, retraction or delayed reading. Keep the result for this tracking path.
func (d *noExtrusionDetector) learnDirection(s motionSample) {
	if d.direction != 0 {
		return
	}
	p := &d.probe
	if p.prev != nil && s.Sequence == p.prev.Sequence {
		return
	}
	if p.prev == nil || !d.continuous(*p.prev, s) || !d.plausibleTravel(*p.prev, s) {
		*p = encoderDirectionProbe{prev: &s, start: &s}
		return
	}
	p.prev = &s
	if s.Time-p.start.Time < d.config.NoExtrusionWindow {
		return
	}
	start := *p.start
	p.start = &s
	forward := s.Forward - start.Forward
	delta := *s.Encoder - *start.Encoder
	travel := math.Abs(delta)
	if !d.sustained(start, s) || travel < d.config.NoExtrusionRatio*forward ||
		travel > 2*forward+d.config.NoExtrusionSlack {
		p.windows, p.candidate = 0, 0
		return
	}
	direction := 1
	if delta < 0 {
		direction = -1
	}
	if p.candidate != direction {
		p.candidate, p.windows = direction, 0
	}
	p.windows++
	if p.windows == 2 {
		changed := float64(direction) != d.encoderDirection()
		d.direction = direction
		d.probe = encoderDirectionProbe{}
		if changed {
			d.resetEvidence()
		}
	}
}

func (d *noExtrusionDetector) sustained(start, s motionSample) bool {
	return s.Forward-start.Forward >= d.config.NoExtrusionMinForward &&
		s.Deposition-start.Deposition >= (s.Time-start.Time)*d.config.NoExtrusionMinDuty
}

func (d *noExtrusionDetector) finishWindow(s motionSample, age float64) *noExtrusionEvent {
	c := d.config
	start := *d.start
	d.start = &s
	forward := s.Forward - start.Forward
	if !d.sustained(start, s) {
		d.first, d.windows = nil, 0
		return nil
	}
	travel := (*s.Encoder - *start.Encoder) * d.encoderDirection()
	if d.first == nil {
		d.first = &start
	}
	totalForward := s.Forward - d.first.Forward
	totalTravel := math.Max(0, (*s.Encoder-*d.first.Encoder)*d.encoderDirection())
	deficit := c.NoExtrusionRatio*totalForward - totalTravel
	if travel >= c.NoExtrusionRatio*forward || deficit <= 0 {
		d.first, d.windows = nil, 0
		d.reported = false
		return nil
	}
	d.windows++
	if d.reported || d.windows < c.NoExtrusionWindows || deficit <= c.NoExtrusionSlack {
		return nil
	}
	d.reported = true
	return &noExtrusionEvent{
		Message: "suspected no extrusion", Title: "Filament may not be extruding", Slot: *s.Slot, Source: s.Source,
		Session: s.Session, Epoch: s.Epoch, Generation: s.Generation,
		ForwardMM: totalForward, TravelMM: totalTravel, SampleAge: age,
		WindowSeconds: s.Time - d.first.Time, Windows: d.windows,
	}
}

func (a *agent) updateMotion(raw json.RawMessage, eventtime float64, snapshot bool) {
	s := a.service
	var objects map[string]struct {
		Sample *motionSample `json:"sample"`
	}
	if json.Unmarshal(raw, &objects) != nil {
		return
	}
	sample := objects[motionObject].Sample
	if sample == nil {
		if snapshot {
			a.resetMotion("unavailable")
		}
		return
	}
	event := s.observeMotion(*sample, eventtime)
	if event != nil {
		s.reportNoExtrusion(event)
	}
}

func (s *service) observeMotion(sample motionSample, eventtime float64) *noExtrusionEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.motionCapable = sample.State != "unavailable"
	if !s.motion.config.NoExtrusionEnabled {
		return nil
	}
	event := s.motion.observe(sample, eventtime)
	s.motionSeen = time.Now()
	s.noExtrusion.State = s.motion.state
	if event != nil {
		s.noExtrusion.LastEvent = event
		s.noExtrusion.Delivery = ""
	}
	return event
}

func (s *service) reportNoExtrusion(event *noExtrusionEvent) {
	log.Printf("print watch: %s slot=%d source=%q age_s=%.3f extrusion_mm=%.2f travel_mm=%.2f confirmation_s=%.2f windows=%d",
		event.Message, event.Slot, event.Source, event.SampleAge, event.ForwardMM,
		event.TravelMM, event.WindowSeconds, event.Windows)
	if s.config.NoExtrusionResultURL == "" {
		return
	}
	payload, err := json.Marshal(event)
	if err == nil {
		client := *s.client
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		err = s.postResult(context.Background(), &client, s.config.NoExtrusionResultURL, bytes.NewReader(payload))
	}
	delivery := "accepted"
	if err != nil {
		delivery = "failed"
		log.Printf("print watch: no-extrusion event delivery failed: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noExtrusion.LastEvent == event {
		s.noExtrusion.Delivery = delivery
	}
}

func (a *agent) resetMotion(state string) {
	s := a.service
	s.mu.Lock()
	defer s.mu.Unlock()
	s.motionCapable = false
	s.motion = noExtrusionDetector{config: s.motion.config}
	s.noExtrusion.State = state
}

func (s *service) setNoExtrusionEnabled(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.motion.config
	if c.NoExtrusionEnabled == enabled {
		return nil
	}
	if err := saveFeatureSwitch(s.configPath, "no_extrusion_enabled", enabled); err != nil {
		return err
	}
	c.NoExtrusionEnabled = enabled
	s.motion = noExtrusionDetector{config: c}
	s.noExtrusion.State = "unknown"
	return nil
}
