//go:build darwin

package hatch

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// _PC_CASE_SENSITIVE from <sys/unistd.h> on Darwin.
const pcCaseSensitive = 11

// directoryFilenameSemantics reports the filename matching semantics for
// entries created inside an existing directory, without creating or modifying
// any filesystem entries. Unknown or indeterminate semantics are treated
// conservatively.
func directoryFilenameSemantics(dir string) (filenameSemantics, error) {
	var sem filenameSemantics

	val, err := unix.Pathconf(dir, pcCaseSensitive)
	switch {
	case err == nil && val == 0:
		sem.caseInsensitive = true
	case err == nil && val > 0:
		sem.caseInsensitive = false
	case err == nil && val < 0,
		errors.Is(err, unix.EINVAL),
		errors.Is(err, unix.ENOTSUP),
		errors.Is(err, unix.EOPNOTSUPP):
		probed, known, probeErr := probeDirectoryEquivalence(dir, toggleNameCase)
		if probeErr != nil {
			return filenameSemantics{}, probeErr
		}
		if known {
			sem.caseInsensitive = probed
		} else {
			sem.caseInsensitive = true
		}
	default:
		return filenameSemantics{}, fmt.Errorf("inspect case sensitivity of %s: %w", dir, err)
	}

	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) {
			sem.normalizationInsensitive = true
			return sem, nil
		}
		return filenameSemantics{}, fmt.Errorf("inspect filesystem type of %s: %w", dir, err)
	}
	switch unix.ByteSliceToString(st.Fstypename[:]) {
	case "apfs", "hfs":
		// APFS and HFS+ are normalization-insensitive even on case-sensitive volumes.
		sem.normalizationInsensitive = true
	case "devfs":
		sem.normalizationInsensitive = false
	default:
		probed, known, probeErr := probeDirectoryEquivalence(dir, toggleNameNormalization)
		if probeErr != nil {
			return filenameSemantics{}, probeErr
		}
		if known {
			sem.normalizationInsensitive = probed
		} else {
			sem.normalizationInsensitive = true
		}
	}
	return sem, nil
}
