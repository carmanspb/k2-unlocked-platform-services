package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type job struct {
	Filename       string
	Last, Count    int
	ByProgress     bool
	Bytes          int64
	LastFrameBytes int64        `json:",omitempty"`
	Plan           *capturePlan `json:",omitempty"`
	LayerFrames    int          `json:",omitempty"`
	ExtraFrames    int          `json:",omitempty"`
	LastProgress   int          `json:",omitempty"`
	LastElapsed    float64      `json:",omitempty"`
	path           string
	full           bool
}

type capturePlan struct {
	FPS, LayerFrames, ExtraFrames, NoLayerFrames, MinimumDuration int
	Interval, NoLayerInterval, EstimatedSeconds                   float64
	MaxBytes, EstimatedFrameBytes                                 int64
	TimedFallback                                                 bool
}

const renderSpaceFactor = 2

var errNoRecordingSpace = errors.New("insufficient timelapse space")

func (c settings) plan(s stats, meta printMetadata, usableBytes int64) capturePlan {
	plan := capturePlan{
		FPS: c.fps, LayerFrames: max(0, min(1000000, meta.Layers)),
		Interval: float64(c.longLayerInterval), MinimumDuration: c.minimumPrintDuration,
		MaxBytes:            min(int64(c.maxCaptureMiB)<<20, usableBytes/(1+renderSpaceFactor)),
		EstimatedFrameBytes: int64(c.estimatedKeyframeKiB) << 10,
		EstimatedSeconds:    meta.Seconds, TimedFallback: meta.Seconds > 0,
	}
	if !s.withoutLayers() {
		plan.LayerFrames = min(1000000, s.Info.Total)
	}
	frameSlots := plan.MaxBytes / plan.EstimatedFrameBytes
	requested := float64(c.fallbackFrames)
	if plan.TimedFallback {
		requested = math.Ceil(meta.Seconds / plan.Interval)
	}
	plan.NoLayerFrames = int(min(requested, float64(frameSlots)))
	plan.ExtraFrames = int(min(requested, float64(max(0, frameSlots-int64(plan.LayerFrames)))))
	plan.NoLayerInterval = plan.extraInterval(plan.Interval, 0, plan.NoLayerFrames)
	plan.Interval = plan.extraInterval(plan.Interval, 0, plan.ExtraFrames)
	return plan
}

func (p capturePlan) extraInterval(interval, elapsed float64, remaining int) float64 {
	if remaining <= 0 {
		return interval
	}
	return max(interval, math.Ceil((p.EstimatedSeconds-elapsed)/float64(remaining)))
}

type sample struct {
	layer, progress int
	elapsed         float64
}

type recorder struct {
	config           settings
	ctx              context.Context
	dir, out, socket string
	enabled          func() bool
	active           *job
	cancel           context.CancelFunc
	done             chan struct{}
	render           chan struct{}
	paused           bool
	metadata         func(string) (printMetadata, error)
	plannedFile      string
	plan             *capturePlan
	fileMetadata     printMetadata
	duration         float64
	captureLayer     int
	capturingExtra   bool
}

func (r *recorder) stop() {
	if r.cancel != nil {
		r.cancel()
		<-r.done
		r.cancel = nil
	}
}

func (r *recorder) update(s stats) {
	if r.active != nil && r.active.Filename == s.Filename {
		r.duration = max(r.duration, s.Elapsed)
	}
	switch s.State {
	case "complete", "cancelled", "error":
		if r.active != nil && r.active.Filename != s.Filename {
			r.finish("interrupted")
		} else {
			r.finish(s.State)
		}
	case "standby":
		r.finish("interrupted")
	case "paused":
		r.stop()
		if r.active != nil && !r.paused {
			log.Printf("timelapse capture paused for %q", r.active.Filename)
			r.paused = true
		}
	case "printing":
		if r.active != nil && r.active.Filename != s.Filename {
			r.finish("interrupted")
			if r.active != nil {
				return
			}
		}
		if s.Filename != "" && r.enabled() {
			if r.paused {
				log.Printf("timelapse capture resumed for %q", s.Filename)
				r.paused = false
			}
			if r.plannedFile != s.Filename {
				r.plannedFile, r.fileMetadata, r.plan = s.Filename, printMetadata{}, nil
				if r.metadata != nil {
					metadata, err := r.metadata(s.Filename)
					if err != nil {
						log.Printf("read timelapse metadata for %q: %v", s.Filename, err)
					} else {
						r.fileMetadata = metadata
					}
				}
			}
			r.schedule(s)
		}
	default:
		r.stop()
	}
}

func (r *recorder) finish(reason string) {
	r.stop()
	r.paused = false
	r.plannedFile, r.plan = "", nil
	if j := r.active; j != nil {
		if j.Count == 0 {
			log.Printf("timelapse ended for %q (%s) without frames", j.Filename, reason)
			r.discard()
		} else if j.Plan != nil && max(r.duration, j.LastElapsed) < float64(j.Plan.MinimumDuration) {
			log.Printf("skipped timelapse for %q (%.0f active seconds, minimum %d)", j.Filename, max(r.duration, j.LastElapsed), j.Plan.MinimumDuration)
			r.discard()
		} else {
			if err := os.Rename(j.path, filepath.Join(r.dir, "ready-"+filepath.Base(j.path))); err != nil {
				log.Printf("queue timelapse for %q (%s): %v", j.Filename, reason, err)
				return
			}
			log.Printf("queued timelapse for %q (%s, %d frames)", j.Filename, reason, j.Count)
			r.active = nil
		}
	}
	r.duration = 0
	r.queueRender()
}

func (r *recorder) queueRender() {
	select {
	case r.render <- struct{}{}:
	default:
	}
}

func (r *recorder) schedule(s stats) {
	if !s.Started {
		return
	}
	layer := 0
	if !s.withoutLayers() && s.Info.Current > 0 && s.Info.Current <= s.Info.Total {
		layer = s.Info.Current
	}
	// A new layer takes priority over an outstanding extra request.
	if r.cancel != nil && r.capturingExtra && layer > r.captureLayer {
		r.stop()
	}
	if r.cancel != nil {
		select {
		case <-r.done:
			r.stop()
		default:
			return
		}
	}

	j := r.active
	if j == nil {
		j = &job{Filename: s.Filename}
	}
	plan := j.Plan
	if plan == nil {
		if r.plan == nil {
			usable, err := usableSpace(r.dir)
			if err != nil {
				log.Printf("plan timelapse for %q: %v", j.Filename, err)
				return
			}
			p := r.config.plan(s, r.fileMetadata, usable)
			r.plan = &p
			if p.MaxBytes < int64(r.config.maxCaptureMiB)<<20 {
				log.Printf("available storage limits timelapse for %q to %.1f MiB of raw frames", j.Filename, float64(p.MaxBytes)/(1<<20))
			}
			if p.MaxBytes == 0 {
				log.Printf("skip timelapse for %q: %v", j.Filename, errNoRecordingSpace)
			}
		}
		plan = r.plan
	}
	if j.full || j.Bytes >= plan.MaxBytes {
		return
	}

	shot := sample{elapsed: s.Elapsed}
	lastLayer, lastProgress := j.Last, j.LastProgress
	if j.ByProgress {
		lastLayer, lastProgress = 0, j.Last
	}
	if layer > lastLayer {
		shot.layer = layer
	} else {
		limit, interval := plan.ExtraFrames, plan.Interval
		remainingLayers := max(0, plan.LayerFrames-j.LayerFrames)
		if layer == 0 && lastLayer == 0 {
			// Metadata can announce a layer total without live layer events.
			// Until a layer arrives, keep the timed or progress fallback usable.
			remainingLayers = 0
			if plan.NoLayerFrames > 0 {
				limit, interval = plan.NoLayerFrames, plan.NoLayerInterval
			}
		}
		extrasLeft := limit - j.ExtraFrames
		if j.Count > 0 && plan.EstimatedFrameBytes > 0 {
			// Use the observed frame size if it exceeds the planning estimate.
			frameBytes := max(plan.EstimatedFrameBytes, j.Bytes/int64(j.Count))
			extrasLeft = int(min(int64(extrasLeft), (plan.MaxBytes-j.Bytes)/frameBytes-int64(remainingLayers)))
		}
		if extrasLeft <= 0 {
			return
		}
		if extrasLeft < limit-j.ExtraFrames {
			interval = plan.extraInterval(interval, j.LastElapsed, extrasLeft)
		}
		if layer == 0 && lastLayer == 0 && !plan.TimedFallback {
			if !s.withoutLayers() && s.Elapsed < interval {
				return
			}
			shot.progress = max(1, int(int64(s.Progress)*int64(limit)/int64(r.config.fallbackFrames)))
			if shot.progress <= lastProgress {
				return
			}
		} else if s.Elapsed-j.LastElapsed < interval && !(j.Count == 0 && s.withoutLayers()) {
			return
		}
	}
	if j.path == "" {
		name, err := os.MkdirTemp(r.dir, "job-")
		if err != nil {
			log.Print(err)
			return
		}
		j.path = name
		r.active = j
	}
	j.Plan = plan
	r.duration = max(r.duration, s.Elapsed)
	ctx, cancel := context.WithCancel(r.ctx)
	r.cancel = cancel
	r.done = make(chan struct{})
	r.capturingExtra, r.captureLayer = shot.layer == 0, layer
	go func(done chan struct{}) {
		defer close(done)
		data, err := keyframe(ctx, r.socket)
		if err == nil && ctx.Err() == nil && r.enabled() {
			err = j.appendFrame(shot, data)
			if err == nil && j.Count == 1 {
				log.Printf("timelapse capture started for %q (%d layer frames, %d extra frames, %.0fs extra interval)",
					j.Filename, plan.LayerFrames, plan.ExtraFrames, plan.Interval)
			}
		}
		if err != nil && ctx.Err() == nil {
			if errors.Is(err, syscall.ENOSPC) {
				j.full = true
			}
			if j.full {
				log.Printf("stopped timelapse capture for %q at %d saved frames: %v", j.Filename, j.Count, err)
			} else {
				log.Printf("capture timelapse for %q: %v", j.Filename, err)
			}
		}
	}(r.done)
}

func keyframe(ctx context.Context, socket string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var n uint32
	if err = binary.Read(conn, binary.BigEndian, &n); err != nil {
		return nil, err
	}
	if n == 0 || n > 2<<20 {
		return nil, errors.New("invalid keyframe size")
	}
	data := make([]byte, n)
	_, err = io.ReadFull(conn, data)
	return data, err
}

func usableSpace(path string) (int64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return 0, err
	}
	return max(0, int64(fs.Bavail)*int64(fs.Bsize)-(64<<20)), nil
}

func space(path string, required int64) error {
	usable, err := usableSpace(path)
	if err != nil {
		return err
	}
	if usable < required {
		return errNoRecordingSpace
	}
	return nil
}

func (j *job) appendFrame(shot sample, data []byte) error {
	if j.Plan != nil && int64(len(data)) > j.Plan.MaxBytes-j.Bytes {
		j.full = shot.layer > 0
		return errors.New("timelapse raw capture reached its storage limit")
	}
	// Reserve room for the finished copy as well as the raw stream.
	frameBytes := int64(len(data))
	if err := space(j.path, frameBytes+renderSpaceFactor*(j.Bytes+frameBytes)); err != nil {
		j.full = errors.Is(err, errNoRecordingSpace)
		return err
	}
	f, err := os.OpenFile(filepath.Join(j.path, "video.h264"), os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteAt(data, j.Bytes)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	next := *j
	if next.ByProgress {
		next.Last, next.LastProgress, next.ByProgress = 0, next.Last, false
	}
	if shot.layer > 0 {
		next.Last = shot.layer
		next.LayerFrames++
	} else {
		next.ExtraFrames++
		next.LastProgress = max(next.LastProgress, shot.progress)
	}
	next.LastElapsed = shot.elapsed
	next.Count++
	next.LastFrameBytes = int64(len(data))
	next.Bytes += next.LastFrameBytes
	b, err := json.Marshal(next)
	if err != nil {
		return err
	}
	tmp := filepath.Join(j.path, "metadata.tmp")
	if err = os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	if err = os.Rename(tmp, filepath.Join(j.path, "metadata.json")); err != nil {
		return err
	}
	// Filename and path remain immutable while the subscription checks job identity.
	j.Last, j.Count, j.Bytes, j.LastFrameBytes = next.Last, next.Count, next.Bytes, next.LastFrameBytes
	j.ByProgress, j.LastProgress, j.LastElapsed = next.ByProgress, next.LastProgress, next.LastElapsed
	j.LayerFrames, j.ExtraFrames = next.LayerFrames, next.ExtraFrames
	return nil
}

func (r *recorder) discard() {
	r.stop()
	if r.active != nil {
		if err := os.RemoveAll(r.active.path); err != nil {
			log.Print(err)
		}
		r.active = nil
	}
}

func readJob(path string) (*job, error) {
	b, err := os.ReadFile(filepath.Join(path, "metadata.json"))
	if err != nil {
		return nil, err
	}
	j := &job{path: path}
	if err = json.Unmarshal(b, j); err != nil {
		return nil, err
	}
	info, err := os.Lstat(filepath.Join(path, "video.h264"))
	if err != nil || !info.Mode().IsRegular() || j.Bytes <= 0 || j.Bytes > info.Size() || j.Count <= 0 {
		return nil, fmt.Errorf("incomplete recording %s", filepath.Base(path))
	}
	if info.Size() != j.Bytes {
		err = os.Truncate(filepath.Join(path, "video.h264"), j.Bytes)
	}
	return j, err
}

func (r *recorder) recover() {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		log.Print(err)
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !ownedJob(entry.Name()) {
			continue
		}
		path := filepath.Join(r.dir, entry.Name())
		j, err := readJob(path)
		if err == nil && r.active == nil {
			r.active = j
			continue
		}
		log.Printf("unmatched timelapse scratch job %s", entry.Name())
		if info, e := entry.Info(); e == nil && time.Since(info.ModTime()) > 24*time.Hour {
			os.RemoveAll(path)
		}
	}
}

// MkdirTemp appends a numeric suffix. Other scratch entries belong to the
// previous recorder or the operator and must survive housekeeping.
func ownedJob(name string) bool {
	suffix, ok := strings.CutPrefix(name, "job-")
	if !ok || suffix == "" {
		return false
	}
	for _, c := range suffix {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
