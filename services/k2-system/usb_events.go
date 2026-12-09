package main

import (
	"context"
	"log"
	"os"
	"strings"
	"syscall"
	"time"
)

func usbBlockEvent(data []byte) bool {
	values := map[string]string{}
	for _, field := range strings.Split(string(data), "\x00") {
		key, value, ok := strings.Cut(field, "=")
		if ok {
			values[key] = value
		}
	}
	action := values["ACTION"]
	return values["SUBSYSTEM"] == "block" && (values["DEVTYPE"] == "disk" || values["DEVTYPE"] == "partition") &&
		(action == "add" || action == "change" || action == "remove")
}

func usbEvents(ctx context.Context) (<-chan struct{}, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, syscall.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		return nil, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 1}); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "USB uevents")
	events := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			file.Close()
		case <-done:
		}
	}()
	go func() {
		defer close(done)
		defer close(events)
		defer file.Close()
		data := make([]byte, 8192)
		for {
			n, err := file.Read(data)
			if err != nil {
				return
			}
			if n < len(data) && usbBlockEvent(data[:n]) {
				select {
				case events <- struct{}{}:
				default:
				}
			}
		}
	}()
	return events, nil
}

func runUSBWatcher(ctx context.Context, events <-chan struct{}, scan func(context.Context) bool) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case _, open := <-events:
			if !open {
				events = nil
				continue
			}
			timer.Reset(200 * time.Millisecond)
		case <-timer.C:
			if !scan(ctx) {
				timer.Reset(300 * time.Millisecond)
			}
		}
	}
}

func (p *platform) watchUSB(ctx context.Context) {
	events, err := usbEvents(ctx)
	if err != nil {
		log.Print("USB automatic mount event source unavailable")
	}
	runUSBWatcher(ctx, events, func(ctx context.Context) bool {
		if !p.change.TryLock() {
			return false
		}
		defer p.change.Unlock()
		attempt, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := p.refreshUSB(attempt); err != nil {
			log.Print("USB automatic mount did not complete")
		}
		return true
	})
}
