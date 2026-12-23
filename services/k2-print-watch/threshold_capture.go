package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const (
	thresholdCaptureBase       = udisk.Mount + "/.k2-unlocked/scratch/print-watch"
	defaultThresholdCaptureDir = thresholdCaptureBase + "/failed-print-threshold"
	thresholdCaptureBudget     = 128 << 20
	thresholdCaptureReserve    = 64 << 20
	thresholdSummaryAllowance  = 64 << 10
	thresholdFrameAllowance    = 8 << 10
	thresholdEntryLimit        = 4096
)

type thresholdCapture struct {
	dir    string
	root   *os.Root
	file   *os.File
	used   int64
	frames int
	space  func(*os.Root) (uint64, error)
}

func validThresholdCaptureDir(path string) bool {
	return filepath.IsAbs(path) && strings.HasPrefix(filepath.Clean(path), thresholdCaptureBase+"/")
}

func openThresholdCapture(path string) (*thresholdCapture, error) {
	if !validThresholdCaptureDir(path) {
		return nil, fmt.Errorf("threshold capture must be inside %s", thresholdCaptureBase)
	}
	// Verify the real writable partition before creating anything. Rooted access
	// also prevents a configured symlink from redirecting writes to /tmp.
	udiskRoot, err := udisk.Open(udisk.Mount, udisk.Device)
	if err != nil {
		return nil, err
	}
	defer udiskRoot.Close()
	relative, err := filepath.Rel(udisk.Mount, filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	if err := udiskRoot.MkdirAll(relative, 0700); err != nil {
		return nil, err
	}
	root, err := udiskRoot.OpenRoot(relative)
	if err != nil {
		return nil, err
	}
	mountInfo, mountErr := udiskRoot.Stat(".")
	info, statErr := root.Stat(".")
	if mountErr != nil || statErr != nil || info.Sys().(*syscall.Stat_t).Dev != mountInfo.Sys().(*syscall.Stat_t).Dev {
		root.Close()
		return nil, errors.New("threshold capture directory is not on UDISK")
	}
	return newThresholdCapture(root, path, thresholdDiskSpace)
}

// Takes ownership of root, including on failure. Only fixed-size directory
// batches and one frame's metadata are held in memory; images are never queued.
func newThresholdCapture(root *os.Root, path string, space func(*os.Root) (uint64, error)) (_ *thresholdCapture, err error) {
	defer root.Close()
	used, err := thresholdUsage(root)
	if err != nil {
		return nil, err
	}
	c := &thresholdCapture{used: used + thresholdSummaryAllowance, space: space}
	if err := c.checkSpace(root, nv12FrameSize+thresholdFrameAllowance); err != nil {
		return nil, err
	}
	name := "failed-print-threshold-" + rand.Text()
	if err := root.Mkdir(name, 0700); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = root.RemoveAll(name)
		}
	}()
	c.root, err = root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	c.file, err = c.root.OpenFile("frames.jsonl", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		c.root.Close()
		return nil, err
	}
	c.dir = filepath.Join(path, name)
	return c, nil
}

func thresholdDiskSpace(root *os.Root) (uint64, error) {
	dir, err := root.Open(".")
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	var stat syscall.Statfs_t
	if err := syscall.Fstatfs(int(dir.Fd()), &stat); err != nil {
		return 0, err
	}
	if stat.Type != 0xef53 { // UDISK is ext4; never capture on a RAM filesystem.
		return 0, errors.New("threshold capture requires the UDISK ext4 filesystem")
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

func (c *thresholdCapture) checkSpace(root *os.Root, size int64) error {
	if size > thresholdCaptureBudget-c.used {
		return errors.New("threshold capture reached the 128 MiB retention budget; remove reviewed captures")
	}
	free, err := c.space(root)
	if err != nil {
		return err
	}
	if free < thresholdCaptureReserve+uint64(size)+thresholdSummaryAllowance {
		return errors.New("threshold capture requires 64 MiB of free-space headroom")
	}
	return nil
}

func (c *thresholdCapture) recordInput(frame frameTrace, data []byte, maxFrames int) error {
	if c.frames >= maxFrames {
		return errors.New("threshold capture reached capture_max_frames")
	}
	if frame.FrameFormat != "nv12" || len(data) != nv12FrameSize {
		return errors.New("threshold capture requires one complete NV12 frame")
	}
	size := int64(len(data)) + thresholdFrameAllowance
	if err := c.checkSpace(c.root, size); err != nil {
		return err
	}
	frame.ImageFile = fmt.Sprintf("frame-%04d.%s", frame.Number, frame.FrameFormat)
	metadata, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	if len(metadata)+1 > thresholdFrameAllowance {
		return errors.New("threshold frame metadata exceeds allowance")
	}
	if err := c.writeFile(frame.ImageFile, data); err != nil {
		return err
	}
	if _, err := c.file.Write(append(metadata, '\n')); err != nil {
		_ = c.root.Remove(frame.ImageFile)
		return err
	}
	c.frames++
	c.used += size
	return nil
}

func (c *thresholdCapture) writeFile(name string, data []byte) error {
	file, err := c.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	err = errors.Join(err, file.Close())
	if err != nil {
		_ = c.root.Remove(name)
	}
	return err
}

func (c *thresholdCapture) close(summary any) error {
	defer c.root.Close()
	data, err := json.MarshalIndent(summary, "", "  ")
	if err == nil && len(data) > thresholdSummaryAllowance {
		err = errors.New("threshold capture summary exceeds allowance")
	}
	if err == nil {
		err = c.writeFile("summary.json", data)
	}
	return errors.Join(err, c.file.Sync(), c.file.Close())
}

// Account for retained sessions after restarts, without reading images or
// allocating a directory-sized list. Reject symlinks and unexpected nesting.
func thresholdUsage(root *os.Root) (int64, error) {
	inventory := thresholdInventory{}
	err := inventory.walk(root, ".", 0)
	return inventory.used, err
}

type thresholdInventory struct {
	used    int64
	entries int
}

func (i *thresholdInventory) walk(root *os.Root, path string, depth int) error {
	if depth > 2 {
		return errors.New("unexpected threshold capture nesting")
	}
	dir, err := root.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		batch, err := dir.ReadDir(64)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		for _, entry := range batch {
			if err := i.add(entry); err != nil {
				return err
			}
			if entry.IsDir() {
				if err := i.walk(root, filepath.Join(path, entry.Name()), depth+1); err != nil {
					return err
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
	}
}

func (i *thresholdInventory) add(entry os.DirEntry) error {
	i.entries++
	if i.entries > thresholdEntryLimit || entry.Type()&os.ModeSymlink != 0 {
		return errors.New("threshold capture entry limit or unsafe symlink; review retained captures")
	}
	info, err := entry.Info()
	if err != nil {
		return err
	}
	i.used += info.Size() + 4096 // Include directory and allocation overhead.
	if i.used >= thresholdCaptureBudget {
		return errors.New("threshold capture reached the 128 MiB retention budget; remove reviewed captures")
	}
	return nil
}
