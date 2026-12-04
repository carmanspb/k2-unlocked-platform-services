package main

import (
	"image"
	"image/color"
	"image/draw"
)

// Five-by-seven glyphs used for the two final status messages.
var glyphs = map[rune][7]uint8{
	'A': {14, 17, 17, 31, 17, 17, 17},
	'B': {30, 17, 17, 30, 17, 17, 30},
	'D': {30, 17, 17, 17, 17, 17, 30},
	'E': {31, 16, 16, 30, 16, 16, 31},
	'L': {16, 16, 16, 16, 16, 16, 31},
	'O': {14, 17, 17, 17, 17, 17, 14},
	'P': {30, 17, 17, 30, 16, 16, 16},
	'R': {30, 17, 17, 30, 20, 18, 17},
	'S': {15, 16, 16, 14, 1, 1, 30},
	'T': {31, 4, 4, 4, 4, 4, 4},
	'U': {17, 17, 17, 17, 17, 17, 14},
	'V': {17, 17, 17, 17, 17, 10, 4},
	'Y': {17, 17, 10, 4, 4, 4, 4},
}

func statusFrame(ready bool) *image.RGBA {
	frame := image.NewRGBA(image.Rect(0, 0, 800, 480))
	draw.Draw(frame, frame.Bounds(), image.Black, image.Point{}, draw.Src)
	message := "STARTUP ERROR"
	ink := image.NewUniform(color.RGBA{255, 112, 100, 255})
	if ready {
		message = "DEVELOPER BOOT READY"
		ink = image.NewUniform(color.RGBA{155, 231, 168, 255})
	}
	const scale = 6
	x := (800 - (len(message)*6-1)*scale) / 2
	y := (480 - 7*scale) / 2
	for _, letter := range message {
		for row, bits := range glyphs[letter] {
			for column := range 5 {
				if bits&(1<<(4-column)) != 0 {
					pixel := image.Rect(x+column*scale, y+row*scale, x+(column+1)*scale, y+(row+1)*scale)
					draw.Draw(frame, pixel, ink, image.Point{}, draw.Src)
				}
			}
		}
		x += 6 * scale
	}
	return frame
}
