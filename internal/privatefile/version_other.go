//go:build !darwin && !linux

package privatefile

import "os"

func VersionOf(os.FileInfo) Version { return Version{} }
