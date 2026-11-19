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
	"os"
	"path/filepath"
	"strconv"
)

// draw renders the icon at size px, supersampled 4x for smooth edges.
func draw(size int) *image.NRGBA {
	const ss = 4
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	teal := color.NRGBA{13, 148, 136, 255}
	white := color.NRGBA{255, 255, 255, 255}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var bg, fg int
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					// u, v in 0..1 across the icon
					u := (float64(x) + (float64(sx)+0.5)/ss) / float64(size)
					v := (float64(y) + (float64(sy)+0.5)/ss) / float64(size)
					if inRoundedSquare(u, v) {
						bg++
						if inGlyph(u, v) {
							fg++
						}
					}
				}
			}
			if bg == 0 {
				continue
			}
			// Blend white over teal by glyph coverage; alpha from background coverage.
			t := float64(fg) / float64(bg)
			mix := func(a, b uint8) uint8 { return uint8(float64(a)*(1-t) + float64(b)*t + 0.5) }
			img.SetNRGBA(x, y, color.NRGBA{
				mix(teal.R, white.R), mix(teal.G, white.G), mix(teal.B, white.B),
				uint8(255 * bg / (ss * ss)),
			})
		}
	}
	return img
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

// inGlyph is a down arrow over a bar: "download, fast".
func inGlyph(u, v float64) bool {
	// shaft
	if u >= 0.43 && u <= 0.57 && v >= 0.18 && v <= 0.50 {
		return true
	}
	// head: triangle with top edge at v=0.42, tip at v=0.68
	if v >= 0.42 && v <= 0.68 {
		half := 0.22 * (0.68 - v) / 0.26
		if u >= 0.5-half && u <= 0.5+half {
			return true
		}
	}
	// bar
	return u >= 0.24 && u <= 0.76 && v >= 0.74 && v <= 0.82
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
	write("build/icon.png", pngBytes(draw(256)))
	write("build/icon.ico", ico([]int{16, 24, 32, 48, 64, 256}))
	for _, s := range []int{16, 32, 48, 128} {
		write(filepath.Join("extension", "icons", "icon"+strconv.Itoa(s)+".png"), pngBytes(draw(s)))
	}
}
