// Command icongen draws the app icon at every size we ship. Run from the repo root:
//
//	go run ./build/icongen
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
)

// The Turbo look: a charcoal tile lit softly from the top left (the neumorphic touch),
// a yellow speedometer arc, and a light download arrow as the needle.
var (
	tileLight = [3]float64{0x34, 0x39, 0x41} // top-left of the tile
	tileDark  = [3]float64{0x17, 0x19, 0x1d} // bottom-right
	yellow    = [3]float64{0xfa, 0xcc, 0x15}
	arrowInk  = [3]float64{0xec, 0xee, 0xf1}
)

// draw renders the icon at size px, supersampled 4x for smooth edges.
func draw(size int) *image.NRGBA {
	const ss = 4
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var sum [3]float64
			inside := 0
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					// u, v in 0..1 across the icon
					u := (float64(x) + (float64(sx)+0.5)/ss) / float64(size)
					v := (float64(y) + (float64(sy)+0.5)/ss) / float64(size)
					if !inRoundedSquare(u, v) {
						continue
					}
					inside++
					c := shade(u, v)
					switch {
					case inArrow(u, v):
						c = arrowInk
					case inArc(u, v):
						c = yellow
					}
					for i := range sum {
						sum[i] += c[i]
					}
				}
			}
			if inside == 0 {
				continue
			}
			n := float64(inside)
			img.SetNRGBA(x, y, color.NRGBA{
				uint8(sum[0]/n + 0.5), uint8(sum[1]/n + 0.5), uint8(sum[2]/n + 0.5),
				uint8(255 * inside / (ss * ss)),
			})
		}
	}
	return img
}

// shade is the tile's soft diagonal light.
func shade(u, v float64) [3]float64 {
	t := clamp((u+v)/2, 0, 1)
	var c [3]float64
	for i := range c {
		c[i] = tileLight[i]*(1-t) + tileDark[i]*t
	}
	return c
}

// inArc is the upper half of a thick ring: the speedometer, with round ends.
func inArc(u, v float64) bool {
	const cx, cy, r, half = 0.5, 0.62, 0.30, 0.065
	d := math.Hypot(u-cx, v-cy)
	if v <= cy && d >= r-half && d <= r+half {
		return true
	}
	// round caps at both ends of the arc
	return math.Hypot(u-(cx-r), v-cy) <= half || math.Hypot(u-(cx+r), v-cy) <= half
}

// inArrow is the download arrow, sitting in the dial like a needle.
func inArrow(u, v float64) bool {
	if u >= 0.445 && u <= 0.555 && v >= 0.30 && v <= 0.60 {
		return true // shaft
	}
	if v >= 0.52 && v <= 0.78 { // head: triangle, tip at v=0.78
		half := 0.17 * (0.78 - v) / 0.26
		return u >= 0.5-half && u <= 0.5+half
	}
	return false
}

func inRoundedSquare(u, v float64) bool {
	const m, r = 0.04, 0.22 // margin, corner radius
	if u < m || u > 1-m || v < m || v > 1-m {
		return false
	}
	cx := clamp(u, m+r, 1-m-r)
	cy := clamp(v, m+r, 1-m-r)
	return (u-cx)*(u-cx)+(v-cy)*(v-cy) <= r*r
}

func clamp(x, lo, hi float64) float64 { return max(lo, min(hi, x)) }

func pngBytes(img image.Image) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

// ico packs PNG images into a .ico file (PNG entries are supported since Windows Vista).
func ico(sizes []int) []byte {
	var head, body bytes.Buffer
	binary.Write(&head, binary.LittleEndian, [3]uint16{0, 1, uint16(len(sizes))})
	offset := 6 + 16*len(sizes)
	for _, s := range sizes {
		data := pngBytes(draw(s))
		dim := uint8(s)
		if s >= 256 {
			dim = 0 // 0 means 256 in the ICO format
		}
		binary.Write(&head, binary.LittleEndian, struct {
			W, H, Colors, Reserved uint8
			Planes, Bits           uint16
			Size, Offset           uint32
		}{dim, dim, 0, 0, 1, 32, uint32(len(data)), uint32(offset)})
		body.Write(data)
		offset += len(data)
	}
	return append(head.Bytes(), body.Bytes()...)
}

func write(path string, data []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		log.Fatal(err)
	}
	log.Println("wrote", path)
}

func main() {
	write("build/icon.ico", ico([]int{16, 24, 32, 48, 64, 256}))
	for _, s := range []int{16, 32, 48, 128} {
		write(filepath.Join("extension", "icons", "icon"+strconv.Itoa(s)+".png"), pngBytes(draw(s)))
	}
}
