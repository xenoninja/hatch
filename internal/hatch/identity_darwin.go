package hatch

import (
	"encoding/hex"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func directoryVolumeUUID(path string, info os.FileInfo) (string, error) {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return "", err
	}
	attrs := unix.Attrlist{
		Bitmapcount: unix.ATTR_BIT_MAP_COUNT,
		Commonattr:  unix.ATTR_CMN_DEVID,
		Volattr:     unix.ATTR_VOL_INFO | unix.ATTR_VOL_UUID,
	}
	// The packed attribute buffer holds a length, dev_t, and 16-byte UUID.
	var result struct {
		length uint32
		device int32
		uuid   [16]byte
	}
	_, _, errno := syscall.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&result)), unsafe.Sizeof(result), unix.FSOPT_NOFOLLOW, 0)
	switch errno {
	case 0:
	case unix.ENOTSUP, unix.EINVAL:
		return "", nil
	default:
		return "", &os.PathError{Op: "read volume UUID", Path: path, Err: errno}
	}
	if result.length != uint32(unsafe.Sizeof(result)) {
		return "", fmt.Errorf("invalid volume UUID attribute size for %s: %d", path, result.length)
	}
	current, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !os.SameFile(info, current) {
		return "", fmt.Errorf("directory changed while reading volume identity: %s", path)
	}
	// Some macOS paths, such as the boot-volume root, report different
	// devices through stat and volume attributes. Keep their numeric ID.
	if result.device != info.Sys().(*syscall.Stat_t).Dev || result.uuid == ([16]byte{}) {
		return "", nil
	}
	return hex.EncodeToString(result.uuid[:]), nil
}
