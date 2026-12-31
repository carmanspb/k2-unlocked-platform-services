package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/bootfile"
	"github.com/carmanspb/k2-unlocked-platform-services/internal/udisk"
)

const (
	soundFile        = ".k2-unlocked/system/platform/audible-feedback"
	rfidBellDuration = 100 * time.Millisecond
	evSound          = 0x12
	sndBell          = 0x01
)

type soundControl struct {
	mu      sync.Mutex
	workers sync.WaitGroup
	playing atomic.Bool
	root    func() (*os.Root, error)
	open    func() (io.WriteCloser, error)
}

func (p *platform) soundRoot() (*os.Root, error) {
	if p.sound.root != nil {
		return p.sound.root()
	}
	return udisk.Open(p.mount, p.device)
}

func soundEnabled(root *os.Root) (bool, error) {
	data, err := bootfile.Read(root, soundFile, 16, false)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(data)) {
	case "1":
		return true, nil
	case "0":
		return false, nil
	default:
		return false, errors.New("invalid audible feedback preference")
	}
}

func (p *platform) soundGet(context.Context) (any, error) {
	storage, err := p.soundRoot()
	if err != nil {
		return nil, err
	}
	defer storage.Close()
	enabled, err := soundEnabled(storage)
	return map[string]bool{"enabled": enabled}, err
}

func (p *platform) soundSet(_ context.Context, input struct{ Enabled *bool }) (any, error) {
	if input.Enabled == nil {
		return nil, operationError{"invalid_params", "Choose whether audible feedback is enabled."}
	}
	p.sound.mu.Lock()
	defer p.sound.mu.Unlock()
	storage, err := p.soundRoot()
	if err != nil {
		return nil, err
	}
	defer storage.Close()
	value := []byte("0\n")
	if *input.Enabled {
		value = []byte("1\n")
	}
	err = bootfile.Publish(storage, soundFile, value, 0644, true)
	return map[string]bool{"enabled": *input.Enabled}, err
}

// Play only the fixed, short success cue. Never queue repeated requests or hold
// the API connection while sounding. Recheck the preference at actual playback.
func (p *platform) soundPlay(_ context.Context, input struct{ Cue string }) (any, error) {
	if input.Cue != "rfid_success" {
		return nil, operationError{"invalid_params", "Choose a supported sound."}
	}
	if !p.sound.playing.CompareAndSwap(false, true) {
		return map[string]bool{"queued": false}, nil
	}
	p.sound.workers.Add(1)
	go p.playRFIDBell()
	return map[string]bool{"queued": true}, nil
}

func (p *platform) playRFIDBell() {
	defer p.sound.workers.Done()
	defer p.sound.playing.Store(false)
	device, err := p.startRFIDBell()
	if err != nil || device == nil {
		return
	}
	defer device.Close()
	// Closing the native input beeper is also a hardware stop fallback.
	defer writeBell(device, false)
	time.Sleep(rfidBellDuration)
}

// Serialize admission with preference changes, but do not hold the lock
// during the pulse. A second request while the pulse is active is dropped.
func (p *platform) startRFIDBell() (io.WriteCloser, error) {
	p.sound.mu.Lock()
	defer p.sound.mu.Unlock()
	storage, err := p.soundRoot()
	if err != nil {
		return nil, err
	}
	enabled, err := soundEnabled(storage)
	storage.Close()
	if err != nil || !enabled {
		return nil, err
	}
	open := p.sound.open
	if open == nil {
		open = openBeeper
	}
	device, err := open()
	if err != nil {
		return nil, err
	}
	if err = writeBell(device, true); err != nil {
		_ = writeBell(device, false)
		device.Close()
		return nil, err
	}
	return device, nil
}

// Linux input_event contains an architecture-native timeval followed by
// two uint16 fields and one int32. Use the native layout on both ARM and hosts.
func writeBell(device io.Writer, on bool) error {
	offset := int(unsafe.Sizeof(syscall.Timeval{}))
	event := make([]byte, offset+8)
	binary.NativeEndian.PutUint16(event[offset:], evSound)
	binary.NativeEndian.PutUint16(event[offset+2:], sndBell)
	if on {
		binary.NativeEndian.PutUint32(event[offset+4:], 1)
	}
	n, err := device.Write(event)
	if err == nil && n != len(event) {
		return io.ErrShortWrite
	}
	return err
}

func beeperName(name string) bool {
	return name == "pwm-beeper" || name == "gpio-beeper" || name == "beeper"
}

func inputReadIOCTL(file *os.File, number uintptr, buf []byte) error {
	// Linux asm-generic _IOC(_IOC_READ, 'E', number, size), used on ARMv7
	// and the Linux host test architectures.
	request := 2<<30 | uintptr(len(buf))<<16 | 'E'<<8 | number
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), request, uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return errno
	}
	return nil
}

func validBeeperDevice(file *os.File) bool {
	var name [128]byte
	var sounds [8]byte
	return inputReadIOCTL(file, 0x06, name[:]) == nil &&
		beeperName(strings.TrimRight(string(name[:]), "\x00")) &&
		inputReadIOCTL(file, 0x20+evSound, sounds[:]) == nil &&
		sounds[0]&(1<<sndBell) != 0
}

func beeperCandidates(sysInput string) []string {
	paths, _ := filepath.Glob(filepath.Join(sysInput, "event*/device/name"))
	var candidates []string
	for _, path := range paths {
		name, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// The GPIO driver's input name is the DT platform-device name, so
		// "beeper" alone is not sufficient to identify the physical buzzer.
		driver, err := os.Readlink(filepath.Join(filepath.Dir(path), "device", "driver"))
		if err != nil {
			continue
		}
		inputName := strings.TrimSpace(string(name))
		switch filepath.Base(driver) {
		case "pwm-beeper":
			if inputName != "pwm-beeper" {
				continue
			}
		case "gpio-beeper":
			if inputName != "gpio-beeper" && inputName != "beeper" {
				continue
			}
		default:
			continue
		}
		candidates = append(candidates, filepath.Base(filepath.Dir(filepath.Dir(path))))
	}
	return candidates
}

func openBeeper() (io.WriteCloser, error) {
	for _, event := range beeperCandidates("/sys/class/input") {
		device, err := os.OpenFile(filepath.Join("/dev/input", event), os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		if validBeeperDevice(device) {
			return device, nil
		}
		device.Close()
	}
	return nil, fs.ErrNotExist
}
