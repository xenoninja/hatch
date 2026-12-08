//go:build hatchtest

package hatch

import (
	"os"
	"syscall"
	"time"
)

// Only compiled into the CLI test binary, never the distributed binary.
func init() {
	if os.Getenv("HATCH_TEST_TERMINAL") == "1" {
		terminalInput = func() bool { return true }
	}
	if target := os.Getenv("HATCH_TEST_TRASH_TARGET"); target != "" {
		trashDirectory = func(source string, _ recordTrashPlan) (string, error) { return target, renameExclusive(source, target) }
	}
	if os.Getenv("HATCH_TEST_TRASH_FAIL") == "1" {
		trashDirectory = func(string, recordTrashPlan) (string, error) { return "", syscall.EACCES }
	}
	if os.Getenv("HATCH_TEST_RENAME_EXDEV") == "1" {
		moveDirectory = func(string, string) error { return syscall.EXDEV }
	}
	if path := os.Getenv("HATCH_TEST_CHMOD_AFTER_MOVE"); path != "" {
		baseMove := moveDirectory
		moveDirectory = func(source, target string) error {
			if err := baseMove(source, target); err != nil {
				return err
			}
			return os.Chmod(path, 0300)
		}
	}
	var moved bool
	if failPath := os.Getenv("HATCH_TEST_SYNC_FAIL_BEFORE_MOVE"); failPath != "" {
		baseSync := syncDirectoryHandle
		syncDirectoryHandle = func(f *os.File) error {
			if !moved && f.Name() == failPath {
				return &os.PathError{Op: "sync", Path: f.Name(), Err: syscall.EIO}
			}
			return baseSync(f)
		}
	}
	if failPath := os.Getenv("HATCH_TEST_SYNC_FAIL_AFTER_MOVE"); failPath != "" {
		baseMove := moveDirectory
		moveDirectory = func(source, target string) error {
			err := baseMove(source, target)
			if err == nil {
				moved = true
			}
			return err
		}
		baseSync := syncDirectoryHandle
		syncDirectoryHandle = func(f *os.File) error {
			if moved && f.Name() == failPath {
				return &os.PathError{Op: "sync", Path: f.Name(), Err: syscall.EIO}
			}
			return baseSync(f)
		}
	}
	if value := os.Getenv("HATCH_TEST_TIME"); value != "" {
		instant, err := time.Parse(time.RFC3339, value)
		if err != nil {
			panic(err)
		}
		now = func() time.Time { return instant }
	}
	interrupt = func(point string) {
		if os.Getenv("HATCH_TEST_INTERRUPT") == point {
			os.Exit(86)
		}
	}
}
