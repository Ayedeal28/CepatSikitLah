//go:build windows

package manager

import (
	"os"

	"golang.org/x/sys/windows"
)

// createSparse makes an empty file NTFS treats as sparse: disk space is only used for the
// parts that get written. The torrent library sizes every file up front, so without this a
// file the user unticked (or a part not downloaded yet) would take its full size on disk.
func createSparse(p string) error {
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	var ret uint32
	return windows.DeviceIoControl(windows.Handle(f.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &ret, nil)
}
