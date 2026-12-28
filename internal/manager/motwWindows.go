//go:build windows

package manager

import (
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// markFromInternet adds Windows' "Mark of the Web" to downloaded files, like browsers do.
// Windows then warns before running a downloaded program (SmartScreen) and Office opens
// downloaded documents in Protected View. For a folder (torrent) every file is marked.
func markFromInternet(path, source string) {
	zone := "[ZoneTransfer]\r\nZoneId=3\r\n" // 3 = Internet
	if u, err := url.Parse(source); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		u.User = nil // never write a password into the file's metadata
		zone += "HostUrl=" + strings.ReplaceAll(u.String(), "\r\n", "") + "\r\n"
	}
	mark := func(p string) {
		// Best effort: drives without NTFS streams (FAT32 USB sticks) just don't get the mark.
		os.WriteFile(p+":Zone.Identifier", []byte(zone), 0o644)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	if !fi.IsDir() {
		mark(path)
		return
	}
	filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			mark(p)
		}
		return nil
	})
}
