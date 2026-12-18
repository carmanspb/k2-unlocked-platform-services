package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type job struct {
	Filename    string
	Last, Count int
	ByProgress  bool
	Bytes       int64
	path        string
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
}

func (r *recorder) stop() {
	if r.cancel != nil {
		r.cancel()
		<-r.done
		r.cancel = nil
	}
}

func (r *recorder) update(s stats) {
	switch s.State {
	case "complete":
		r.stop()
		if j := r.active; j != nil {
			if j.Filename != s.Filename || j.Count == 0 {
				r.discard()
				return
			}
			if err := os.Rename(j.path, filepath.Join(r.dir, "ready-"+filepath.Base(j.path))); err != nil {
				log.Printf("queue recording: %v", err)
				return
			}
			r.active = nil
		}
		r.queueRender()
	case "cancelled", "error", "standby":
		r.discard()
		r.queueRender()
	case "paused":
		r.stop()
	case "printing":
		if r.active != nil && r.active.Filename != s.Filename {
			r.discard()
		}
		if s.Filename != "" && r.enabled() {
			r.schedule(s)
		}
	default:
		r.stop()
	}
}

func (r *recorder) queueRender() {
	select {
	case r.render <- struct{}{}:
	default:
	}
}

func (r *recorder) schedule(s stats) {
	l := s.Info
	fallback := s.withoutLayers()
	if fallback {
		l = &layers{Current: s.Progress, Total: r.config.frames(r.config.short)}
	}
	if l.Current <= 0 || l.Current > l.Total || (!fallback && l.Current%r.config.interval(l.Total) != 0) {
		return
	}
	// Never queue stale captures or stall the subscription behind camera I/O.
	if r.cancel != nil {
		select {
		case <-r.done:
			r.cancel()
			r.cancel = nil
		default:
			return
		}
	}
	if r.active == nil {
		name, err := os.MkdirTemp(r.dir, "job-")
		if err != nil {
			log.Print(err)
			return
		}
		r.active = &job{Filename: s.Filename, path: name}
	}
	if r.active.ByProgress != fallback {
		if fallback && r.active.Count > 0 {
			return
		}
		r.active.ByProgress = fallback
		r.active.Last = 0
	}
	if l.Current <= r.active.Last {
		return
	}
	ctx, cancel := context.WithCancel(r.ctx)
	r.cancel = cancel
	r.done = make(chan struct{})
	go func(j *job, done chan struct{}) {
		defer close(done)
		data, err := keyframe(ctx, r.socket)
		if err == nil && ctx.Err() == nil && r.enabled() {
			err = j.appendFrame(l.Current, data)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("timelapse layer %d: %v", l.Current, err)
		}
	}(r.active, r.done)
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

func space(path string, required int64) error {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(path, &fs); err != nil {
		return err
	}
	if int64(fs.Bavail)*int64(fs.Bsize) < required+(64<<20) {
		return errors.New("insufficient recording space")
	}
	return nil
}

func (j *job) appendFrame(layer int, data []byte) error {
	// Reserve room for the finished copy as well as the raw stream.
	if err := space(j.path, j.Bytes+2*int64(len(data))); err != nil {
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
	next.Last = layer
	next.Count++
	next.Bytes += int64(len(data))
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
	j.Last, j.Count, j.Bytes = next.Last, next.Count, next.Bytes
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
