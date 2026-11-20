// Command winres embeds build/icon.ico into the .exe: it writes rsrc_windows_amd64.syso
// files, which `go build` links in automatically. Run from the repo root (make icons runs it):
//
//	go run ./build/winres
//
// A .syso is a COFF object file holding a .rsrc section: a resource directory tree with
// one RT_ICON per image size and one RT_GROUP_ICON listing them. The group gets ID 3,
// the ID the Wails window loads, and as the only group it's also Explorer's .exe icon.
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
)

const (
	rtIcon      = 3
	rtGroupIcon = 14
	groupID     = 3      // Wails: winc.AppIconID
	langEnUS    = 0x0409 // resource language
)

type image struct {
	w, h, colors uint8
	planes, bits uint16
	data         []byte
}

// readICO splits a .ico file into its images.
func readICO(b []byte) ([]image, error) {
	if len(b) < 6 || binary.LittleEndian.Uint16(b[2:]) != 1 {
		return nil, errors.New("not an .ico file")
	}
	n := int(binary.LittleEndian.Uint16(b[4:]))
	var out []image
	for i := 0; i < n; i++ {
		e := b[6+16*i:]
		size, off := binary.LittleEndian.Uint32(e[8:]), binary.LittleEndian.Uint32(e[12:])
		if int(off)+int(size) > len(b) {
			return nil, fmt.Errorf("image %d runs past the end of the file", i)
		}
		out = append(out, image{w: e[0], h: e[1], colors: e[2], planes: binary.LittleEndian.Uint16(e[4:]),
			bits: binary.LittleEndian.Uint16(e[6:]), data: b[off : off+size]})
	}
	return out, nil
}

// rsrc lays out the .rsrc section. It returns the bytes and the offsets of every data
// entry's address field, which need an "image-relative address" relocation.
func rsrc(images []image) (data []byte, relocs []uint32) {
	// Group icon resource: GRPICONDIR + one GRPICONDIRENTRY per image.
	var grp bytes.Buffer
	binary.Write(&grp, binary.LittleEndian, [3]uint16{0, 1, uint16(len(images))})
	for i, im := range images {
		binary.Write(&grp, binary.LittleEndian, struct {
			W, H, Colors, Reserved uint8
			Planes, Bits           uint16
			Size                   uint32
			ID                     uint16
		}{im.w, im.h, im.colors, 0, im.planes, im.bits, uint32(len(im.data)), uint16(i + 1)})
	}
	blobs := [][]byte{}
	for _, im := range images {
		blobs = append(blobs, im.data)
	}
	blobs = append(blobs, grp.Bytes())
	n := len(blobs) // images + the group

	dirSize := func(entries int) int { return 16 + 8*entries }
	rootOff := 0
	iconDirOff := rootOff + dirSize(2)
	groupDirOff := iconDirOff + dirSize(len(images))
	langOff := groupDirOff + dirSize(1) // n language dirs, one entry each
	entryOff := langOff + n*dirSize(1)  // n data entries, 16 bytes each
	dataOff := entryOff + 16*n

	var buf bytes.Buffer
	put := func(v any) { binary.Write(&buf, binary.LittleEndian, v) }
	dir := func(entries int) { put([3]uint32{}); put([2]uint16{0, uint16(entries)}) } // 12 zero bytes + named=0, ids
	sub := func(off int) uint32 { return uint32(off) | 0x80000000 }

	dir(2) // root: by type, sorted by ID
	put([2]uint32{rtIcon, sub(iconDirOff)})
	put([2]uint32{rtGroupIcon, sub(groupDirOff)})
	dir(len(images)) // RT_ICON: ids 1..n-1
	for i := range images {
		put([2]uint32{uint32(i + 1), sub(langOff + i*dirSize(1))})
	}
	dir(1) // RT_GROUP_ICON
	put([2]uint32{groupID, sub(langOff + len(images)*dirSize(1))})
	for i := 0; i < n; i++ { // language level: points at the data entry
		dir(1)
		put([2]uint32{langEnUS, uint32(entryOff + 16*i)})
	}
	off := dataOff
	for i, b := range blobs { // data entries
		relocs = append(relocs, uint32(entryOff+16*i))
		put([4]uint32{uint32(off), uint32(len(b)), 0, 0})
		off += (len(b) + 7) &^ 7
	}
	for _, b := range blobs {
		buf.Write(b)
		buf.Write(make([]byte, ((len(b)+7)&^7)-len(b)))
	}
	return buf.Bytes(), relocs
}

// coff wraps the section in a COFF object for one CPU.
func coff(machine uint16, relocType uint16, data []byte, relocs []uint32) []byte {
	var b bytes.Buffer
	put := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	const hdr, sec = 20, 40
	relocAt := hdr + sec + len(data)
	symAt := relocAt + 10*len(relocs)
	put(struct {
		Machine, Sections          uint16
		Time, SymTable, Symbols    uint32
		OptHeader, Characteristics uint16
	}{machine, 1, 0, uint32(symAt), 1, 0, 0})
	put(struct {
		Name                                  [8]byte
		VSize, VAddr, RawSize, RawAt, RelocAt uint32
		LineAt                                uint32
		Relocs, Lines                         uint16
		Characteristics                       uint32
	}{[8]byte{'.', 'r', 's', 'r', 'c'}, 0, 0, uint32(len(data)), hdr + sec, uint32(relocAt), 0, uint16(len(relocs)), 0,
		0x40000040}) // initialized data, readable
	b.Write(data)
	for _, r := range relocs {
		put(struct {
			Addr, Sym uint32
			Type      uint16
		}{r, 0, relocType})
	}
	put(struct { // symbol 0: the section itself, which the relocations are relative to
		Name       [8]byte
		Value      uint32
		Section    int16
		Type       uint16
		Class, Aux uint8
	}{[8]byte{'.', 'r', 's', 'r', 'c'}, 0, 1, 0, 3, 0})
	put(uint32(4)) // empty string table
	return b.Bytes()
}

func main() {
	ico, err := os.ReadFile("build/icon.ico")
	if err != nil {
		log.Fatal(err)
	}
	images, err := readICO(ico)
	if err != nil {
		log.Fatal(err)
	}
	data, relocs := rsrc(images)
	for _, t := range []struct {
		arch     string
		machine  uint16
		relocTyp uint16
	}{
		{"amd64", 0x8664, 3}, // IMAGE_REL_AMD64_ADDR32NB
	} {
		name := "rsrc_windows_" + t.arch + ".syso"
		if err := os.WriteFile(name, coff(t.machine, t.relocTyp, data, relocs), 0o644); err != nil {
			log.Fatal(err)
		}
		log.Printf("wrote %s (%d icon sizes)", name, len(images))
	}
}
