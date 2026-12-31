// SPDX-License-Identifier: AGPL-3.0-or-later

package nagcgi

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

// The colours of the images: they are indexes in inks.
const (
	white = iota
	black
	grey
	lightGrey
	green
	red
	darkRed
	yellow
	orange
	blue
	paleGreen
	paleRed
	paleYellow
	paleGrey
)

var inks = color.Palette{
	white: color.RGBA{0xff, 0xff, 0xff, 0xff}, black: color.RGBA{0, 0, 0, 0xff}, grey: color.RGBA{0x80, 0x80, 0x80, 0xff},
	lightGrey: color.RGBA{0xd9, 0xd9, 0xd9, 0xff}, green: color.RGBA{0x2e, 0xa0, 0x43, 0xff}, red: color.RGBA{0xd6, 0x33, 0x33, 0xff},
	darkRed: color.RGBA{0x8f, 0x1d, 0x1d, 0xff}, yellow: color.RGBA{0xe6, 0xc2, 0x1a, 0xff}, orange: color.RGBA{0xe8, 0x7d, 0x1e, 0xff},
	blue: color.RGBA{0x2f, 0x6f, 0xd0, 0xff}, paleGreen: color.RGBA{0xdd, 0xf4, 0xe1, 0xff}, paleRed: color.RGBA{0xfb, 0xdc, 0xdc, 0xff},
	paleYellow: color.RGBA{0xfb, 0xf3, 0xc9, 0xff}, paleGrey: color.RGBA{0xf0, 0xf0, 0xf0, 0xff},
}

var stateInks = map[string]uint8{
	"UP": green, "OK": green, "DOWN": red, "CRITICAL": red, "UNREACHABLE": darkRed, "WARNING": yellow, "UNKNOWN": orange,
}

// canvas is an image being drawn. What falls out of it is not drawn.
type canvas struct{ *image.Paletted }

func newCanvas(width, height int) canvas {
	return canvas{image.NewPaletted(image.Rect(0, 0, width, height), inks)}
}

func (c canvas) fill(x0, y0, x1, y1 int, ink uint8) {
	r := image.Rect(x0, y0, x1, y1).Intersect(c.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := c.Pix[c.PixOffset(r.Min.X, y) : c.PixOffset(r.Max.X-1, y)+1]
		for i := range row {
			row[i] = ink
		}
	}
}

func (c canvas) box(x0, y0, x1, y1 int, ink uint8) {
	c.fill(x0, y0, x1, y0+1, ink)
	c.fill(x0, y1-1, x1, y1, ink)
	c.fill(x0, y0, x0+1, y1, ink)
	c.fill(x1-1, y0, x1, y1, ink)
}

func (c canvas) line(x0, y0, x1, y1 int, ink uint8) {
	dx, dy := x1-x0, y1-y0
	steps := max(dx, -dx, dy, -dy, 1)
	for i := 0; i <= steps; i++ {
		c.fill(x0+dx*i/steps, y0+dy*i/steps, x0+dx*i/steps+1, y0+dy*i/steps+1, ink)
	}
}

func (c canvas) disc(x, y, radius int, ink uint8) {
	for dy := -radius; dy <= radius; dy++ {
		for dx := radius; dx >= 0; dx-- {
			if dx*dx+dy*dy <= radius*radius {
				c.fill(x-dx, y+dy, x+dx+1, y+dy+1, ink)
				break
			}
		}
	}
}

func textWidth(text string) int { return font.MeasureString(basicfont.Face7x13, text).Ceil() }

// text writes from the left, x and y being the top left corner.
func (c canvas) text(x, y int, text string, ink uint8) {
	d := font.Drawer{Dst: c.Paletted, Src: image.NewUniform(inks[ink]), Face: basicfont.Face7x13, Dot: fixed.P(x, y+basicfont.Face7x13.Ascent)}
	d.DrawString(text)
}

func (c canvas) centered(x, y int, text string, ink uint8) { c.text(x-textWidth(text)/2, y, text, ink) }

func (c canvas) right(x, y int, text string, ink uint8) { c.text(x-textWidth(text), y, text, ink) }

// paste draws an image centered on a point.
func (c canvas) paste(x, y int, img image.Image) {
	size := img.Bounds().Size()
	at := image.Pt(x-size.X/2, y-size.Y/2)
	draw.Draw(c.Paletted, image.Rectangle{Min: at, Max: at.Add(size)}, img, img.Bounds().Min, draw.Over)
}

func (c canvas) page() (*Page, error) {
	var out bytes.Buffer
	if err := png.Encode(&out, c.Paletted); err != nil {
		return nil, err
	}
	return &Page{ContentType: "image/png", Body: out.Bytes()}, nil
}
