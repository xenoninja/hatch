package hatch

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var trashMove = renameExclusive

type fileID struct{ device, inode uint64 }

func statFileID(info os.FileInfo) fileID {
	stat := info.Sys().(*syscall.Stat_t)
	return fileID{uint64(stat.Dev), uint64(stat.Ino)}
}

func syncTrashParents(source, target string) error {
	return syncMoveParents(source, target)
}

// Linux uses the freedesktop home trash, and never copies across filesystems.
// Per-mount trash discovery is intentionally unsupported: fail rather than
// placing files in a trash that a desktop cannot safely restore.
func nativeTrash(source string, record recordTrashPlan) (string, error) {
	root, err := linuxTrashRoot(source)
	if err != nil {
		return "", fmt.Errorf("Linux trash unavailable for %s: %w", source, err)
	}
	infoDirID, err := directoryIdentity(filepath.Join(root, "info"))
	if err != nil {
		return "", err
	}
	target, err := unusedTrashTarget(root, filepath.Base(source))
	if err != nil {
		return "", err
	}
	infoPath := trashInfoPath(target)
	metadata := "[Trash Info]\nPath=" + (&url.URL{Path: source}).EscapedPath() + "\nDeletionDate=" + now().Local().Format("2006-01-02T15:04:05") + "\n"
	if err := record(target, metadata); err != nil {
		return "", err
	}
	interrupt("linux-trash-planned")
	f, err := os.OpenFile(infoPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", preMoveTrashError{err}
	}
	interrupt("linux-trash-metadata-created")
	stat, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return "", err
	}
	createdID := statFileID(stat)
	_, err = f.WriteString(metadata)
	interrupt("linux-trash-metadata-written")
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		rollbackErr := rollbackOwnedTrashInfo(err, root, infoDirID, infoPath, createdID, metadata, false)
		_ = f.Close()
		return "", rollbackErr
	}
	if err := f.Close(); err != nil {
		return "", rollbackOwnedTrashInfo(err, root, infoDirID, infoPath, createdID, metadata, true)
	}
	if err := syncDirectory(filepath.Dir(infoPath)); err != nil {
		return "", rollbackOwnedTrashInfo(err, root, infoDirID, infoPath, createdID, metadata, true)
	}
	interrupt("linux-trash-metadata-synced")
	if err := trashMove(source, target); err != nil {
		return "", rollbackOwnedTrashInfo(err, root, infoDirID, infoPath, createdID, metadata, true)
	}
	interrupt("linux-trash-payload-moved")
	return target, nil
}

func rollbackOwnedTrashInfo(cause error, root string, infoDirID directoryID, infoPath string, createdID fileID, expected string, verifyContent bool) error {
	if cleanupErr := removeOwnedTrashInfo(root, infoDirID, infoPath, createdID, expected, verifyContent); cleanupErr != nil {
		return fmt.Errorf("%w; metadata cleanup failed: %v", cause, cleanupErr)
	}
	return preMoveTrashError{cause}
}

func verifyOwnedTrashInfoStat(path string, st unix.Stat_t, expected fileID) error {
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("trash metadata is not a regular file: %s", path)
	}
	if st.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("trash metadata owner changed: %s", path)
	}
	if (fileID{uint64(st.Dev), uint64(st.Ino)}) != expected {
		return fmt.Errorf("trash metadata identity changed: %s", path)
	}
	return nil
}

// removeOwnedTrashInfo removes only the exact .trashinfo regular file created
// by this attempt, refusing symlinked/unsafe directories or replaced entries.
func removeOwnedTrashInfo(root string, infoDirID directoryID, infoPath string, createdID fileID, expected string, verifyContent bool) error {
	infoDir := filepath.Dir(infoPath)
	for _, directory := range []string{root, infoDir} {
		if err := checkTrashDirectory(directory); err != nil {
			return err
		}
	}
	dirFD, err := unix.Open(infoDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(dirFD)

	var dirStat unix.Stat_t
	if err := unix.Fstat(dirFD, &dirStat); err != nil {
		return err
	}
	if dirStat.Mode&unix.S_IFMT != unix.S_IFDIR || dirStat.Mode&0777 != 0700 || dirStat.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("unsafe trash directory %s: must be a non-symlink directory owned by the current user with mode 0700", infoDir)
	}
	if (directoryID{fmt.Sprint(dirStat.Dev), fmt.Sprint(dirStat.Ino)}) != infoDirID {
		return fmt.Errorf("trash info directory changed: %s", infoDir)
	}

	base := filepath.Base(infoPath)
	var st unix.Stat_t
	if err := unix.Fstatat(dirFD, base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if err := verifyOwnedTrashInfoStat(infoPath, st, createdID); err != nil {
		return err
	}
	if verifyContent {
		fd, err := unix.Openat(dirFD, base, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(fd), infoPath)
		defer f.Close()
		var openedStat unix.Stat_t
		if err := unix.Fstat(fd, &openedStat); err != nil {
			return err
		}
		if err := verifyOwnedTrashInfoStat(infoPath, openedStat, createdID); err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(f, int64(len(expected))+1))
		if err != nil {
			return err
		}
		if string(data) != expected {
			return fmt.Errorf("trash metadata does not match owned attempt: %s", infoPath)
		}
		if err := unix.Fstatat(dirFD, base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if err := verifyOwnedTrashInfoStat(infoPath, st, createdID); err != nil {
			return err
		}
	}
	if err := unix.Unlinkat(dirFD, base, 0); err != nil {
		return err
	}
	return unix.Fsync(dirFD)
}

func linuxTrashRoot(source string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	data, err := xdgHome("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	if err != nil {
		return "", err
	}
	if err := makeDurableDirectories(data, 0700); err != nil {
		return "", err
	}
	data, err = filepath.EvalSymlinks(data)
	if err != nil {
		return "", err
	}
	sourceID, err := directoryIdentity(source)
	if err != nil {
		return "", err
	}
	dataID, err := directoryIdentity(data)
	if err != nil {
		return "", err
	}
	if sourceID.device != dataID.device {
		return "", fmt.Errorf("home trash %s is on another filesystem; per-mount trash is unsupported (no copy/delete fallback)", data)
	}
	root := filepath.Join(data, "Trash")
	relative, err := filepath.Rel(source, root)
	if err != nil {
		return "", err
	}
	if relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))) {
		return "", fmt.Errorf("trash %s is inside source %s", root, source)
	}
	for _, path := range []string{root, filepath.Join(root, "files"), filepath.Join(root, "info")} {
		if err := privateTrashDirectory(path); err != nil {
			return "", err
		}
		id, err := directoryIdentity(path)
		if err != nil {
			return "", err
		}
		if id.device != sourceID.device {
			return "", fmt.Errorf("trash %s is on another filesystem", path)
		}
	}
	return root, nil
}

func privateTrashDirectory(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := checkTrashDirectory(path); err != nil {
		return err
	}
	if err := syncDirectory(path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func unusedTrashTarget(root, name string) (string, error) {
	for {
		// Keep names short even when the original basename reaches NAME_MAX.
		// Original location is preserved in the metadata, not inferred from this name.
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		if len(name) > 100 {
			name = name[:100]
		}
		target := filepath.Join(root, "files", name+"-"+hex.EncodeToString(random[:]))
		available := true
		for _, path := range []string{target, trashInfoPath(target)} {
			_, err := os.Lstat(path)
			if err == nil {
				available = false
				break
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
		if available {
			return target, nil
		}
	}
}
