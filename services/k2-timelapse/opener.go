package main

import (
	"bytes"
	_ "embed"
	"io"
	"os"
)

// These clips contain 60 pre-encoded access units. Every prefix starts at the
// same IDR and can be played at the configured output rate without encoding.
//
//go:embed opener/1280x720.h264
var opener720 []byte

//go:embed opener/1920x1080.h264
var opener1080 []byte

func openingFrames(source string, fps int) ([]byte, error) {
	file, err := os.Open(source)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var prefix [4096]byte
	n, err := io.ReadFull(file, prefix[:])
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	var clip []byte
	switch w, h := h264Dimensions(prefix[:n]); {
	case w == 1280 && h == 720:
		clip = opener720
	case w == 1920 && h == 1080:
		clip = opener1080
	default:
		return nil, nil
	}

	// The bundled encoder emits an access-unit delimiter ahead of each frame.
	// Leave the following delimiter out so the next frame is the first print IDR.
	delimiter := []byte{0, 0, 0, 1, 9}
	offset := len(delimiter) // The first delimiter starts at offset zero.
	for frame := 1; frame <= fps; frame++ {
		i := bytes.Index(clip[offset:], delimiter)
		if i < 0 {
			return clip, nil
		}
		offset += i + len(delimiter)
	}
	return clip[:offset-len(delimiter)], nil
}

func h264Dimensions(data []byte) (int, int) {
	// Parameter sets precede the first IDR. Find the SPS in the Annex B prefix.
	for {
		start := bytes.Index(data, []byte{0, 0, 1})
		if start < 0 || start+3 >= len(data) {
			return 0, 0
		}
		data = data[start+3:]
		if data[0]&31 == 7 {
			break
		}
	}
	data = data[1:]
	if end := bytes.Index(data, []byte{0, 0, 1}); end >= 0 {
		data = data[:end]
	}
	b := spsBits{data: bytes.ReplaceAll(data, []byte{0, 0, 3}, []byte{0, 0})}
	profile := b.read(8)
	b.read(16) // constraints and level
	b.ue()     // SPS ID
	chroma := 1
	separateColour := false
	switch profile {
	case 44, 83, 86, 100, 110, 118, 122, 128, 134, 135, 138, 139, 144, 244:
		chroma = b.ue()
		if chroma > 3 {
			return 0, 0
		}
		separateColour = chroma == 3 && b.read(1) == 1
		b.ue() // luma bit depth
		b.ue() // chroma bit depth
		b.read(1)
		if b.read(1) == 1 {
			count := 8
			if chroma == 3 {
				count = 12
			}
			for i := 0; i < count; i++ {
				if b.read(1) == 1 {
					b.skipScalingList(i)
				}
			}
		}
	}
	b.ue() // frame number width
	switch b.ue() {
	case 0:
		b.ue()
	case 1:
		b.read(1)
		b.ue() // signed offsets have the same bit layout
		b.ue()
		count := b.ue()
		if count > 255 {
			return 0, 0
		}
		for i := 0; i < count; i++ {
			b.ue()
		}
	}
	b.ue() // reference frames
	b.read(1)
	width, height := (b.ue()+1)*16, (b.ue()+1)*16
	frameOnly := b.read(1)
	height *= 2 - frameOnly
	if frameOnly == 0 {
		b.read(1)
	}
	b.read(1)
	if b.read(1) == 1 {
		cropX, cropY := 1, 2-frameOnly
		if !separateColour && (chroma == 1 || chroma == 2) {
			cropX = 2
			if chroma == 1 {
				cropY *= 2
			}
		}
		width -= (b.ue() + b.ue()) * cropX
		height -= (b.ue() + b.ue()) * cropY
	}
	if b.invalid {
		return 0, 0
	}
	return width, height
}

type spsBits struct {
	data    []byte
	pos     int
	invalid bool
}

func (b *spsBits) read(n int) int {
	if b.pos+n > len(b.data)*8 {
		b.invalid = true
		return 0
	}
	value := 0
	for range n {
		value = value<<1 | int(b.data[b.pos/8]>>(7-b.pos%8)&1)
		b.pos++
	}
	return value
}

func (b *spsBits) ue() int {
	zeros := 0
	for b.read(1) == 0 {
		zeros++
		if b.invalid || zeros > 23 {
			b.invalid = true
			return 0
		}
	}
	return (1 << zeros) - 1 + b.read(zeros)
}

func (b *spsBits) skipScalingList(index int) {
	size := 16
	if index >= 6 {
		size = 64
	}
	last, next := 8, 8
	for range size {
		if next != 0 {
			code := b.ue()
			delta := (code + 1) / 2
			if code%2 == 0 {
				delta = -delta
			}
			next = (last + delta) & 255
		}
		if next != 0 {
			last = next
		}
	}
}
