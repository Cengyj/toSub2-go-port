package privatefile

import "time"

// Version describes a regular file already checked by a reader. An inode
// identifies a replacement, and ctime detects in-place writes or permission
// changes even if the original length and mtime have been restored.
type Version struct {
	Device, Inode     uint64
	Size              int64
	Modified, Changed time.Time
	Mode              uint32
}

// Matches never reuses a projection when a filesystem lacks change metadata.
// This includes platforms where FileInfo cannot report the verified ACL.
func (v Version) Matches(other Version) bool { return v.Inode != 0 && v == other }
