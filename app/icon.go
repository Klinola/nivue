package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

// trayIconPNG is drawn at start-up: a dark dial with a vermilion index mark,
// so no binary asset is needed.
var trayIconPNG = drawIcon(64)

func drawIcon(n int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	c := float64(n-1) / 2
	ring := float64(n) * 0.46
	inner := float64(n) * 0.30
	body := color.NRGBA{0x1A, 0x1A, 0x19, 0xFF}
	silver := color.NRGBA{0xC9, 0xCA, 0xC6, 0xFF}
	mark := color.NRGBA{0xE2, 0x59, 0x2A, 0xFF}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			dx, dy := float64(x)-c, float64(y)-c
			d := math.Hypot(dx, dy)
			switch {
			case d > ring:
				continue
			case d > ring-float64(n)*0.07:
				// knurled rim: alternate light and dark every 15 degrees
				a := math.Atan2(dy, dx)*180/math.Pi + 360
				if int(a/15)%2 == 0 {
					img.SetNRGBA(x, y, silver)
				} else {
					img.SetNRGBA(x, y, body)
				}
			case d > inner:
				img.SetNRGBA(x, y, body)
			default:
				img.SetNRGBA(x, y, silver)
			}
			// index mark: a wedge at the top of the dial face
			if dy < -inner*0.15 && dy > -ring+float64(n)*0.08 && math.Abs(dx) < float64(n)*0.05 {
				img.SetNRGBA(x, y, mark)
			}
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
}
