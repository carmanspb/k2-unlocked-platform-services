package main

import (
	"errors"
	"image"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

type display struct {
	file                          *os.File
	memory                        []byte
	width, height, stride, offset int
	bgr                           bool
}

var errDisplayOwned = errors.New("framebuffer is already owned by another renderer")

func openDisplay(device, stridePath string) (*display, error) {
	f, err := os.OpenFile(device, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errDisplayOwned
		}
		return nil, err
	}
	screen, err := mapDisplay(f, stridePath)
	if err != nil {
		f.Close()
	}
	return screen, err
}

func mapDisplay(f *os.File, stridePath string) (*display, error) {
	var info [40]uint32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0x4600, uintptr(unsafe.Pointer(&info[0]))); errno != 0 {
		return nil, errno
	}
	bgr := slices.Equal(info[8:17], []uint32{16, 8, 0, 8, 8, 0, 0, 8, 0})
	rgb := slices.Equal(info[8:17], []uint32{0, 8, 0, 8, 8, 0, 16, 8, 0})
	width, height := int(info[0]), int(info[1])
	if !((width == 800 && height == 480) || (width == 480 && height == 800)) ||
		info[6] != 32 || info[7] != 0 || info[20] != 0 || !(bgr || rgb) {
		return nil, errors.New("unsupported framebuffer geometry or pixel format")
	}
	data, err := os.ReadFile(stridePath)
	if err != nil {
		return nil, err
	}
	stride, err := strconv.Atoi(strings.TrimSpace(string(data)))
	x, y := int(info[4]), int(info[5])
	if err != nil || x < 0 || y < 0 || x > 4096 || y > 1600 ||
		uint32(x+width) > info[2] || uint32(y+height) > info[3] ||
		stride < 4*(x+width) || stride > 16384 {
		return nil, errors.New("invalid framebuffer stride or offset")
	}
	offset := y*stride + x*4
	span := offset + (height-1)*stride + width*4
	memory, err := syscall.Mmap(int(f.Fd()), 0, span, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	return &display{f, memory, width, height, stride, offset, bgr}, nil
}

func (d *display) draw(frame *image.RGBA) {
	for y := range d.height {
		for x := range d.width {
			sx, sy := x, y
			if d.width == 480 {
				sx, sy = y, 479-x
			}
			src := frame.PixOffset(sx, sy)
			dst := d.offset + y*d.stride + x*4
			r, g, b := frame.Pix[src], frame.Pix[src+1], frame.Pix[src+2]
			if d.bgr {
				r, b = b, r
			}
			d.memory[dst], d.memory[dst+1], d.memory[dst+2], d.memory[dst+3] = r, g, b, 0
		}
	}
}

func (d *display) close() error { return errors.Join(syscall.Munmap(d.memory), d.file.Close()) }
