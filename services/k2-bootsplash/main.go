package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/carmanspb/k2-unlocked-platform-services/internal/control"
)

const assetLimit = 2 << 20

func skipGIFBlocks(data []byte) ([]byte, error) {
	for len(data) > 0 {
		n := int(data[0])
		data = data[1:]
		if n == 0 {
			return data, nil
		}
		if n > len(data) {
			break
		}
		data = data[n:]
	}
	return nil, errors.New("truncated GIF blocks")
}

// Bound decoded memory before gif.DecodeAll allocates frame buffers.
func checkGIF(data []byte) error {
	if len(data) < 13 || string(data[:3]) != "GIF" ||
		binary.LittleEndian.Uint16(data[6:]) != 800 ||
		binary.LittleEndian.Uint16(data[8:]) != 480 {
		return errors.New("expected an 800x480 GIF")
	}
	header := 13
	if data[10]&0x80 != 0 {
		header += 3 << ((data[10] & 7) + 1)
	}
	if header > len(data) {
		return errors.New("truncated GIF palette")
	}
	data = data[header:]
	var frames, pixels int
	for len(data) > 0 {
		switch data[0] {
		case 0x3b:
			if frames > 0 {
				return nil
			}
		case 0x21:
			if len(data) < 2 {
				break
			}
			rest, err := skipGIFBlocks(data[2:])
			if err != nil {
				return err
			}
			data = rest
			continue
		case 0x2c:
			if len(data) < 10 {
				break
			}
			x := int(binary.LittleEndian.Uint16(data[1:]))
			y := int(binary.LittleEndian.Uint16(data[3:]))
			width := int(binary.LittleEndian.Uint16(data[5:]))
			height := int(binary.LittleEndian.Uint16(data[7:]))
			frames++
			if width == 0 || height == 0 || x+width > 800 || y+height > 480 || frames > 256 {
				return errors.New("invalid GIF frame dimensions or count")
			}
			pixels += width * height
			if pixels > 32<<20 {
				return errors.New("GIF frames exceed the decoded size limit")
			}
			start := 11
			if data[9]&0x80 != 0 {
				start += 3 << ((data[9] & 7) + 1)
			}
			if start > len(data) {
				break
			}
			rest, err := skipGIFBlocks(data[start:])
			if err != nil {
				return err
			}
			data = rest
			continue
		}
		break
	}
	return errors.New("invalid GIF structure")
}

func loadAnimation(path string) (*gif.GIF, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, assetLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > assetLimit {
		return nil, errors.New("GIF exceeds the encoded size limit")
	}
	if err := checkGIF(data); err != nil {
		return nil, err
	}
	return gif.DecodeAll(bytes.NewReader(data))
}

func requireJobs(stateDirectory string, jobs []string) (bool, error) {
	for _, job := range jobs {
		_, err := os.Stat(filepath.Join(stateDirectory, "failed", job))
		if err == nil {
			return false, fmt.Errorf("OpenRC job %s failed", job)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	for _, job := range jobs {
		_, err := os.Stat(filepath.Join(stateDirectory, "started", job))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

func handoff(ctx context.Context, path string, group int, client chan<- net.Conn) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	oldMask := syscall.Umask(0177)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(oldMask)
	if err != nil {
		return err
	}
	if err := errors.Join(os.Chown(path, -1, group), os.Chmod(path, 0660)); err != nil {
		listener.Close()
		return err
	}
	go func() {
		defer listener.Close()
		stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
		defer stop()
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
			line, err := control.ReadLine(conn, 64)
			if err == nil && string(line) == "display.ready\n" {
				select {
				case client <- conn:
				case <-ctx.Done():
					conn.Close()
				}
				return
			}
			conn.Close()
		}
	}()
	return nil
}

func show(ctx context.Context, animation *gif.GIF, paint func(*image.RGBA), ready func() (bool, error), client <-chan net.Conn) (net.Conn, error) {
	canvas := image.NewRGBA(image.Rect(0, 0, 800, 480))
	previous := image.NewRGBA(canvas.Bounds())
	index := 0
	for {
		if ready != nil {
			done, err := ready()
			if err != nil || done {
				return nil, err
			}
		}
		select {
		case conn := <-client:
			return conn, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		if index == 0 {
			draw.Draw(canvas, canvas.Bounds(), image.Black, image.Point{}, draw.Src)
		}
		frame := animation.Image[index]
		disposal := byte(0)
		if index < len(animation.Disposal) {
			disposal = animation.Disposal[index]
		}
		if disposal == gif.DisposalPrevious {
			draw.Draw(previous, frame.Bounds(), canvas, frame.Bounds().Min, draw.Src)
		}
		draw.Draw(canvas, frame.Bounds(), frame, frame.Bounds().Min, draw.Over)
		paint(canvas)
		delay := time.Duration(animation.Delay[index]) * 10 * time.Millisecond
		timer := time.NewTimer(max(20*time.Millisecond, min(time.Second, delay)))
		select {
		case conn := <-client:
			timer.Stop()
			return conn, nil
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		switch disposal {
		case gif.DisposalBackground:
			var background color.Color = color.Black
			if palette, ok := animation.Config.ColorModel.(color.Palette); ok && int(animation.BackgroundIndex) < len(palette) {
				background = palette[animation.BackgroundIndex]
			}
			draw.Draw(canvas, frame.Bounds(), image.NewUniform(background), image.Point{}, draw.Src)
		case gif.DisposalPrevious:
			draw.Draw(canvas, frame.Bounds(), previous, frame.Bounds().Min, draw.Src)
		}
		index = (index + 1) % len(animation.Image)
	}
}

var serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func run() (result error) {
	mode := flag.String("mode", "assembled", "assembled or developer")
	asset := flag.String("asset", "/usr/share/k2-unlocked/boot-splash.gif", "startup animation")
	device := flag.String("framebuffer", "/dev/fb0", "Linux framebuffer device")
	stride := flag.String("stride", "/sys/class/graphics/fb0/stride", "framebuffer stride file")
	group := flag.Int("socket-gid", 0, "group authorized to request display handoff")
	socket := flag.String("socket", "/run/k2-unlocked/display.sock", "display handoff socket")
	jobs := flag.String("jobs", "k2-network,k2-dev-wifi", "required developer preparation jobs")
	rcState := flag.String("openrc-state", "/run/openrc", "OpenRC service state directory")
	openrcCompletion := flag.Bool("openrc-completion", false, "record successful completion when launched by OpenRC")
	timeout := flag.Duration("timeout", 120*time.Second, "startup deadline")
	flag.Parse()
	if (*mode != "developer" && *mode != "assembled") || *timeout <= 0 || *timeout > 10*time.Minute {
		return errors.New("invalid splash mode or timeout")
	}
	if *openrcCompletion {
		defer func() {
			if result == nil {
				result = completeOpenRC()
			}
		}()
	}
	var ready func() (bool, error)
	if *mode == "developer" {
		required := strings.Split(*jobs, ",")
		for _, job := range required {
			if !serviceName.MatchString(job) {
				return errors.New("invalid developer readiness job name")
			}
		}
		ready = func() (bool, error) { return requireJobs(*rcState, required) }
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	var screen *display
	var err error
	for attempt := 0; ; attempt++ {
		screen, err = openDisplay(*device, *stride)
		if err == nil {
			break
		}
		if errors.Is(err, errDisplayOwned) {
			return nil
		}
		if attempt == 20 || !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	animation, err := loadAnimation(*asset)
	if err != nil {
		screen.draw(statusFrame(false))
		return errors.Join(err, screen.close())
	}
	client := make(chan net.Conn)
	if *mode == "assembled" {
		if err := handoff(ctx, *socket, *group, client); err != nil {
			screen.draw(statusFrame(false))
			return errors.Join(err, screen.close())
		}
	}
	conn, err := show(ctx, animation, screen.draw, ready, client)
	if conn != nil {
		defer conn.Close()
		if err := screen.close(); err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_, err := io.WriteString(conn, "display.released\n")
		return err
	}
	if !errors.Is(err, context.Canceled) {
		screen.draw(statusFrame(err == nil))
	}
	return errors.Join(err, screen.close())
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
