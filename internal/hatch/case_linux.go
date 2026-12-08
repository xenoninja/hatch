//go:build linux

package hatch

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// FS_CASEFOLD_FL from <uapi/linux/fs.h>.
const fsCasefoldFl = 0x40000000

// directoryFilenameSemantics reports the filename matching semantics for
// entries created inside an existing directory, without creating or modifying
// any filesystem entries. Unknown or indeterminate semantics are treated
// conservatively.
func directoryFilenameSemantics(dir string) (filenameSemantics, error) {
	hasFlags := false
	ioctlUnsupported := false
	if fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err == nil {
		flags, ioctlErr := unix.IoctlGetInt(fd, unix.FS_IOC_GETFLAGS)
		unix.Close(fd)
		if ioctlErr == nil {
			hasFlags = true
			if flags&fsCasefoldFl != 0 {
				// Linux kernel FS_CASEFOLD_FL applies Unicode NFD normalization
				// and full case folding (utf8_casefold).
				return filenameSemantics{caseInsensitive: true, normalizationInsensitive: true}, nil
			}
		} else if errors.Is(ioctlErr, unix.ENOTTY) || errors.Is(ioctlErr, unix.EOPNOTSUPP) || errors.Is(ioctlErr, unix.ENOSYS) || errors.Is(ioctlErr, unix.EINVAL) {
			ioctlUnsupported = true
		}
	}

	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err == nil {
		switch uint64(uint32(st.Type)) {
		case unix.EXT4_SUPER_MAGIC, unix.F2FS_SUPER_MAGIC:
			if hasFlags {
				return filenameSemantics{caseInsensitive: false, normalizationInsensitive: false}, nil
			}
			// Could not verify per-directory FS_CASEFOLD_FL (e.g. unreadable directory).
			return conservativeFilenameSemantics, nil
		case unix.TMPFS_MAGIC:
			if hasFlags || ioctlUnsupported {
				return filenameSemantics{caseInsensitive: false, normalizationInsensitive: false}, nil
			}
			return conservativeFilenameSemantics, nil
		case unix.BTRFS_SUPER_MAGIC, unix.RAMFS_MAGIC, unix.OVERLAYFS_SUPER_MAGIC:
			return filenameSemantics{caseInsensitive: false, normalizationInsensitive: false}, nil
		case unix.XFS_SUPER_MAGIC:
			caseInsensitive, known, err := probeDirectoryEquivalence(dir, toggleNameCase)
			if err != nil {
				return filenameSemantics{}, fmt.Errorf("inspect case sensitivity of %s: %w", dir, err)
			}
			if !known {
				caseInsensitive = true
			}
			return filenameSemantics{caseInsensitive: caseInsensitive, normalizationInsensitive: false}, nil
		case unix.MSDOS_SUPER_MAGIC, unix.EXFAT_SUPER_MAGIC:
			return filenameSemantics{caseInsensitive: true, normalizationInsensitive: false}, nil
		}
	}

	caseInsensitive, knownCase, err := probeDirectoryEquivalence(dir, toggleNameCase)
	if err != nil {
		return filenameSemantics{}, fmt.Errorf("inspect case sensitivity of %s: %w", dir, err)
	}
	if !knownCase {
		caseInsensitive = true
	}
	normInsensitive, knownNorm, err := probeDirectoryEquivalence(dir, toggleNameNormalization)
	if err != nil {
		return filenameSemantics{}, fmt.Errorf("inspect normalization sensitivity of %s: %w", dir, err)
	}
	if !knownNorm {
		normInsensitive = true
	}
	return filenameSemantics{caseInsensitive: caseInsensitive, normalizationInsensitive: normInsensitive}, nil
}
