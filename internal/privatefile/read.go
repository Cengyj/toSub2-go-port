package privatefile

import (
	"errors"
	"io"
	"os"
)

var errSizeChanged = errors.New("invalid or changed private file size")

// ReadSized reads a previously verified, newly opened regular file. Require
// EOF exactly at the observed size. The extra byte detects growth without
// growing a buffer from scratch with each read. The caller owns scratch and
// may reuse it once the returned bytes are no longer needed.
func ReadSized(f *os.File, size int64, limit int, scratch []byte) ([]byte, error) {
	return readSized(f, size, limit, scratch)
}

func readSized(f io.Reader, size int64, limit int, scratch []byte) ([]byte, error) {
	if size < 0 || size > int64(limit) || int(size)+1 <= 0 {
		return nil, errSizeChanged
	}
	want := int(size)
	if cap(scratch) <= want {
		scratch = make([]byte, want+1)
	}
	n, err := io.ReadFull(f, scratch[:want+1])
	if n != want || err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, errSizeChanged
	}
	return scratch[:n], nil
}
