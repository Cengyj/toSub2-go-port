//go:build ignore

// Hypothesis test: can a later, independent directory read safely reuse
// partial Darwin enumeration positions from an earlier pass? Darwin only
// documents restarting from zero. This tests and rejects a shortcut, and
// must never be used for reading actual records.
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const common = unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_NAME | unix.ATTR_CMN_DEVID | unix.ATTR_CMN_OBJTYPE | unix.ATTR_CMN_MODTIME | unix.ATTR_CMN_CHGTIME | unix.ATTR_CMN_ACCESSMASK | unix.ATTR_CMN_GEN_COUNT | unix.ATTR_CMN_FILEID

type chunk struct {
	total  int
	stamp  [32]byte
	offset int64
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func read(f *os.File, buf []byte, seen map[string]bool) (chunk, error) {
	a := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: common | unix.ATTR_CMN_ERROR, Fileattr: unix.ATTR_FILE_DATALENGTH}
	count, _, errno := syscall.Syscall6(unix.SYS_GETATTRLISTBULK, f.Fd(), uintptr(unsafe.Pointer(&a)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), unix.FSOPT_ATTR_CMN_EXTENDED, 0)
	if errno != 0 {
		return chunk{}, errno
	}
	h := sha256.New()
	data := buf
	u := binary.LittleEndian
	for range count {
		if len(data) < 96 {
			panic("short chunk")
		}
		size := int(u.Uint32(data))
		off := 24 + int(u.Uint32(data[24:]))
		n := int(u.Uint32(data[28:]))
		if size < 96 || size > len(data) || off < 96 || off+n > size || n <= 1 || data[off+n-1] != 0 || u.Uint32(data[4:]) != common || u.Uint32(data[16:]) != unix.ATTR_FILE_DATALENGTH || u.Uint32(data[36:]) != 1 || u.Uint32(data[76:]) == 0 {
			panic("unexpected attributes")
		}
		seen[string(data[off:off+n-1])] = true
		h.Write(data[:96])
		h.Write(data[off : off+n])
		data = data[size:]
	}
	off, err := f.Seek(0, io.SeekCurrent)
	c := chunk{total: int(count), offset: off}
	copy(c.stamp[:], h.Sum(nil))
	return c, err
}

func main() {
	dir, err := os.MkdirTemp("", "synthetic-position-")
	check(err)
	defer os.RemoveAll(dir)
	for i := range 10000 {
		check(os.WriteFile(filepath.Join(dir, fmt.Sprintf("local-%08d.json", i)), make([]byte, 304), 0600))
	}
	f, err := os.Open(dir)
	check(err)
	defer f.Close()
	buf := make([]byte, 64<<10)
	var prior int64
	var chunks []chunk
	total := 0
	control := make(map[string]bool)
	for {
		c, err := read(f, buf, control)
		if err != nil {
			fmt.Println("cannot observe position", err)
			return
		}
		chunks = append(chunks, c)
		total += c.total
		if c.total == 0 {
			break
		}
		if c.offset == prior {
			fmt.Printf("position did not advance after %d entries\n", total)
			return
		}
		prior = c.offset
	}
	if total != 10000 || len(control) != total {
		panic("incomplete control")
	}
	fmt.Printf("control entries=%d nonempty_batches=%d\n", total, len(chunks)-1)
	// A fresh sequential pass is the positive control.
	repeat, err := os.Open(dir)
	check(err)
	again := make(map[string]bool)
	for _, c := range chunks {
		got, err := read(repeat, buf, again)
		check(err)
		if got.total != c.total || got.stamp != c.stamp {
			panic("sequential replay disagreed")
		}
	}
	check(repeat.Close())
	fmt.Printf("sequential_replay distinct=%d\n", len(again))
	for pass := range 3 {
		var matched, observed, positions int
		seen := make(map[string]bool)
		for i, c := range chunks {
			other, err := os.Open(dir)
			check(err)
			if i != 0 {
				_, err = other.Seek(chunks[i-1].offset, io.SeekStart)
				if err != nil {
					other.Close()
					fmt.Println("cannot resume", i, err)
					return
				}
			}
			saw, err := read(other, buf, seen)
			check(other.Close())
			if err != nil {
				fmt.Println("cannot resume enumeration", i, err)
				return
			}
			if saw.stamp == c.stamp && saw.total == c.total {
				matched++
			}
			if saw.offset == c.offset {
				positions++
			}
			observed += saw.total
		}
		for name := range seen {
			if !control[name] {
				panic("unrecognized name")
			}
		}
		fmt.Printf("pass=%d batches_with_eof=%d matching_bodies=%d matching_offsets=%d observed_entries=%d distinct=%d missing=%d duplicates=%d\n",
			pass+1, len(chunks), matched, positions, observed, len(seen), len(control)-len(seen), observed-len(seen))
	}
}
