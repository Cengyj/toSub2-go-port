package privatefile

import (
	"io"
	"os"
	"runtime"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// ReadVersionAt opens a single directory entry and checks the descriptor's
// version both before and after decode. If expected is supplied, require the
// same version observed by WalkVersions. Decode must not publish any results
// before this function succeeds or retain bytes owned by the scratch buffer.
func ReadVersionAt(dir *os.File, name string, expected *Version, limit int, buf *[]byte, decode func([]byte) error) (Version, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return Version{}, ErrPermissions
	}
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	runtime.KeepAlive(dir)
	if err != nil {
		return Version{}, ErrBulkUnsupported
	}
	defer unix.Close(fd)
	v := descriptorVersion(fd)
	if v.Inode == 0 || expected != nil && !expected.Matches(v) {
		return Version{}, ErrBulkUnsupported
	}
	if err := verifyUnixFile(v.Mode&syscall.S_IFMT == syscall.S_IFREG, os.FileMode(v.Mode).Perm()); err != nil {
		return Version{}, ErrPermissions
	}
	var scratch []byte
	if buf != nil {
		scratch = *buf
	}
	data, err := readSized(regularDescriptor(fd), v.Size, limit, scratch)
	if buf != nil {
		*buf = data
	}
	if err != nil {
		return Version{}, err
	}
	if err := decode(data); err != nil {
		return Version{}, err
	}
	if !v.Matches(descriptorVersion(fd)) {
		return Version{}, ErrBulkUnsupported
	}
	return v, nil
}

func descriptorVersion(fd int) Version {
	var stat syscall.Stat_t
	for {
		err := syscall.Fstat(fd, &stat)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return Version{}
		}
		return darwinVersion(&stat)
	}
}

// A verified regular file needs neither a runtime poller nor a finalizer.
type regularDescriptor int

func (fd regularDescriptor) Read(p []byte) (int, error) {
	for {
		n, err := syscall.Read(int(fd), p)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 && len(p) != 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}
