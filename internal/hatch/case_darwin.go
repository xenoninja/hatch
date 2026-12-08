//go:build darwin

package hatch

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// _PC_CASE_SENSITIVE from <sys/unistd.h> on Darwin.
const pcCaseSensitive = 11

// directoryCaseInsensitive reports whether entries created inside an existing
// directory use case-insensitive filename matching, without creating or
// modifying any filesystem entries.
func directoryCaseInsensitive(dir string) (bool, error) {
	val, err := unix.Pathconf(dir, pcCaseSensitive)
	if err == nil {
		if val == 0 {
			return true, nil
		}
		if val > 0 {
			return false, nil
		}
		return probeDirectoryCaseInsensitive(dir)
	}
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
		return probeDirectoryCaseInsensitive(dir)
	}
	return false, fmt.Errorf("inspect case sensitivity of %s: %w", dir, err)
}
