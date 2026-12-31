package studio

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// No MOVEFILE_REPLACE_EXISTING or cross-volume copying. In particular this
// supports removable volumes with no hard-link support (FAT and exFAT).
func (o *backupOutput) publishExclusive() error {
	from := filepath.Join(o.root.Name(), o.part)
	info, err := os.Lstat(from)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(o.info, info) {
		return backupIO
	}
	src, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(filepath.Join(o.root.Name(), o.name))
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(src, dst, 0)
	if err == windows.ERROR_NOT_SUPPORTED || err == windows.ERROR_INVALID_FUNCTION || err == windows.ERROR_FILENAME_EXCED_RANGE {
		return o.root.Link(o.part, o.name)
	}
	return err
}
