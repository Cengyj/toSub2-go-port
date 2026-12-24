//go:build ignore

// Darwin-only diagnostic. This does not implement a reader. It measures
// directory attribute enumeration before decoding any rows or validating a
// page. Weaker attribute sets are deliberately excluded from production.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	entries = 10000
	base    = unix.ATTR_CMN_RETURNED_ATTRS | unix.ATTR_CMN_NAME
	content = base | unix.ATTR_CMN_GEN_COUNT | unix.ATTR_CMN_FILEID
	full    = content | unix.ATTR_CMN_DEVID | unix.ATTR_CMN_OBJTYPE | unix.ATTR_CMN_MODTIME | unix.ATTR_CMN_CHGTIME | unix.ATTR_CMN_ACCESSMASK
)

type variant struct {
	name         string
	common, file uint32
	kib          int
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func walk(dir string, v variant, buf []byte) int {
	f, err := os.Open(dir)
	check(err)
	defer f.Close()
	a := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: v.common | unix.ATTR_CMN_ERROR, Fileattr: v.file}
	n, calls := 0, 0
	for {
		count, _, errno := syscall.Syscall6(unix.SYS_GETATTRLISTBULK, f.Fd(), uintptr(unsafe.Pointer(&a)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), unix.FSOPT_ATTR_CMN_EXTENDED, 0)
		if errno != 0 {
			panic(errno)
		}
		calls++
		if count == 0 {
			break
		}
		data := buf
		for range count {
			u := binary.LittleEndian
			length := int(u.Uint32(data))
			if length < 32 || length > len(data) || u.Uint32(data[4:]) != v.common || u.Uint32(data[16:]) != v.file {
				panic("incomplete attribute set")
			}
			offset, size := 24+int(u.Uint32(data[24:])), int(u.Uint32(data[28:]))
			if offset < 32 || offset+size > length || size != len("local-00000000.json")+1 || data[offset+size-1] != 0 {
				panic("invalid synthetic journal name")
			}
			data = data[length:]
			n++
		}
	}
	if n != entries {
		panic("wrong entry count")
	}
	return calls
}

func main() {
	dir, err := os.MkdirTemp("", "history-attributes-")
	check(err)
	defer os.RemoveAll(dir)
	for i := range entries {
		check(os.WriteFile(filepath.Join(dir, fmt.Sprintf("local-%08d.json", i)), make([]byte, 304), 0600))
	}
	variants := []variant{
		{"name-only", base, 0, 64},
		{"name-inode-generation", content, 0, 64},
		{"full-small", full, unix.ATTR_FILE_DATALENGTH, 16},
		{"full", full, unix.ATTR_FILE_DATALENGTH, 64},
		{"full-large", full, unix.ATTR_FILE_DATALENGTH, 512},
	}
	fmt.Println("round,variant,entries,buffer_kib,calls,reads,p50_ns,p95_ns")
	for i := range 5 {
		for _, v := range variants {
			buf := make([]byte, v.kib<<10)
			calls := walk(dir, v, buf)
			samples := make([]int64, 40)
			for j := range samples {
				start := time.Now()
				current := walk(dir, v, buf)
				samples[j] = time.Since(start).Nanoseconds()
				if current != calls {
					panic("unstable number of batches")
				}
			}
			slices.Sort(samples)
			fmt.Printf("%d,%s,%d,%d,%d,%d,%d,%d\n", i+1, v.name, entries, v.kib, calls, len(samples), samples[len(samples)/2], samples[(len(samples)-1)*95/100])
		}
		variants = append(variants[1:], variants[0])
	}
}
