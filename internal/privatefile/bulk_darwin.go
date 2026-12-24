package privatefile

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ErrBulkUnsupported means the directory must be enumerated again using
// ordinary file operations. It may follow one or more successful visits.
var ErrBulkUnsupported = errors.New("reliable bulk file versions unavailable")

// BulkVersion includes Darwin's content generation in addition to the
// metadata that can be compared directly with a verified open object.
type BulkVersion struct {
	Version
	Generation uint32
}

// getattrlistbulk(2) returns attributes of the link itself. Ask for per-file
// errors so an unreadable entry cannot disappear from the enumeration.
// Only accept the documented fixed layout for regular files. Any mismatch
// requires a fresh portable walk, discarding any partial result.
const (
	bulkCommonAttrs = unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_NAME | unix.ATTR_CMN_DEVID | unix.ATTR_CMN_OBJTYPE | unix.ATTR_CMN_MODTIME | unix.ATTR_CMN_CHGTIME | unix.ATTR_CMN_ACCESSMASK | unix.ATTR_CMN_GEN_COUNT | unix.ATTR_CMN_FILEID
	bulkFileAttrs   = unix.ATTR_FILE_DATALENGTH
)

// WalkVersions enumerates regular files from a newly opened directory.
// The name is valid only until visit returns. Callers that require a stable
// view must fence directory changes across the entire read themselves.
func WalkVersions(ctx context.Context, f *os.File, visit func([]byte, BulkVersion) error) error {
	a := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: bulkCommonAttrs | unix.ATTR_CMN_ERROR, Fileattr: bulkFileAttrs}
	buf := make([]byte, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, _, errno := syscall.Syscall6(unix.SYS_GETATTRLISTBULK, f.Fd(), uintptr(unsafe.Pointer(&a)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), unix.FSOPT_ATTR_CMN_EXTENDED, 0)
		if errno != 0 {
			return ErrBulkUnsupported
		}
		if count == 0 {
			return nil
		}
		data := buf
		for range count {
			name, v, rest, ok := bulkFile(data)
			if !ok {
				return ErrBulkUnsupported
			}
			if err := visit(name, v); err != nil {
				return err
			}
			data = rest
		}
	}
}

func bulkFile(data []byte) ([]byte, BulkVersion, []byte, bool) {
	// 4 byte record length, attribute_set_t, attrreference_t, device, type,
	// mtime, ctime, mode, generation, file ID and data fork length (attr.h).
	const fixed = 96
	u := binary.LittleEndian
	if len(data) < fixed {
		return nil, BulkVersion{}, nil, false
	}
	length := int(u.Uint32(data))
	if length < fixed || length > len(data) || length%8 != 0 || u.Uint32(data[4:]) != bulkCommonAttrs || u.Uint32(data[16:]) != bulkFileAttrs || u.Uint32(data[36:]) != 1 {
		return nil, BulkVersion{}, nil, false
	}
	start, n := 24+int(u.Uint32(data[24:])), int(u.Uint32(data[28:]))
	if start < fixed || n < 2 || start+n > length || data[start+n-1] != 0 {
		return nil, BulkVersion{}, nil, false
	}
	v := BulkVersion{Version: Version{
		Device: uint64(u.Uint32(data[32:])), Inode: u.Uint64(data[80:]), Size: int64(u.Uint64(data[88:])),
		Modified: time.Unix(int64(u.Uint64(data[40:])), int64(u.Uint64(data[48:]))).UTC(),
		Changed:  time.Unix(int64(u.Uint64(data[56:])), int64(u.Uint64(data[64:]))).UTC(),
		Mode:     u.Uint32(data[72:])}, Generation: u.Uint32(data[76:]),
	}
	// As in VersionOf, a whole-second change time cannot certify a
	// reusable object on a coarse-grained volume. Restart with ordinary
	// reads instead of signing metadata the open file cannot confirm.
	if v.Generation == 0 || v.Inode == 0 || v.Changed.Nanosecond() == 0 {
		return nil, BulkVersion{}, nil, false
	}
	return data[start : start+n-1], v, data[length:], true
}

// DirectoryChangeTimeDiffers detects directory mutations even when the
// writer restored the mtime. Unknown timestamps cannot prove stability.
func DirectoryChangeTimeDiffers(before, after os.FileInfo) bool {
	a, ok := before.Sys().(*syscall.Stat_t)
	b, ok2 := after.Sys().(*syscall.Stat_t)
	return !ok || !ok2 || a.Ctimespec != b.Ctimespec
}
