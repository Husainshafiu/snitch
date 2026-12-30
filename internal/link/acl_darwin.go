package link

import (
	"encoding/binary"
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// sharedByACL reports whether a macOS access control list grants anyone
// access. The permission bits do not show this, and a file can inherit such an
// entry from its directory. See sys/attr.h and sys/kauth.h.
func sharedByACL(file *os.File) (bool, error) {
	const extendedSecurity = 0x00400000 // ATTR_CMN_EXTENDED_SECURITY
	request := struct {
		bitmapCount, reserved          uint16
		common, volume, dir, file, ext uint32
	}{bitmapCount: 5, common: extendedSecurity}
	// The total length, an attribute reference (offset and length), then a
	// kauth_filesec with at most 128 entries.
	var reply [8192]byte
	_, _, errno := unix.Syscall6(unix.SYS_FGETATTRLIST, file.Fd(), uintptr(unsafe.Pointer(&request)),
		uintptr(unsafe.Pointer(&reply)), uintptr(len(reply)), 0, 0)
	if errno == unix.ENOTSUP || errno == unix.EINVAL {
		return false, nil // This filesystem has no access control lists.
	}
	if errno != 0 {
		return false, errno
	}
	return aclGrants(reply[:])
}

func aclGrants(reply []byte) (bool, error) {
	const (
		reference = 4
		header    = 44 // Magic number, owner, group, entry count and flags.
		entrySize = 24 // Who (16 bytes), flags and rights.
		noACL     = 0xffffffff
		permit    = 1
	)
	malformed := errors.New("unexpected access control list format")
	word := func(at int) uint32 { return binary.LittleEndian.Uint32(reply[at:]) }
	size := int(word(reference + 4))
	if size == 0 {
		return false, nil
	}
	start := reference + int(int32(word(reference)))
	if size < header || start < 0 || start+size > len(reply) || word(start) != 0x012cc16d {
		return false, malformed
	}
	count := word(start + 36)
	if count == noACL {
		return false, nil
	}
	if int64(header)+int64(count)*entrySize > int64(size) {
		return false, malformed
	}
	for i := range int(count) {
		if word(start+header+i*entrySize+16)&0xf == permit {
			return true, nil
		}
	}
	return false, nil
}
