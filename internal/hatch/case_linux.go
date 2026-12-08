//go:build linux

package hatch

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// FS_CASEFOLD_FL from <uapi/linux/fs.h>.
const fsCasefoldFl = 0x40000000

// directoryCaseInsensitive reports whether entries created inside an existing
// directory use case-insensitive filename matching, without creating or
// modifying any filesystem entries.
func directoryCaseInsensitive(dir string) (bool, error) {
	hasFlags := false
	if fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
		flags, ioctlErr := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS)
		unix.Close(fd)
		if ioctlErr == nil {
			hasFlags = true
			if flags&fsCasefoldFl != 0 {
				return true, nil
			}
		}
	}
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err == nil {
		switch uint64(uint32(st.Type)) {
		case unix.MSDOS_SUPER_MAGIC, unix.EXFAT_SUPER_MAGIC:
			return true, nil
		case unix.EXT4_SUPER_MAGIC, unix.F2FS_SUPER_MAGIC:
			if hasFlags {
				return false, nil
			}
		}
	}
	caseInsensitive, err := probeDirectoryCaseInsensitive(dir)
	if err != nil {
		return false, fmt.Errorf("inspect case sensitivity of %s: %w", dir, err)
	}
	return caseInsensitive, nil
}
