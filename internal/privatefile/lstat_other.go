//go:build !linux

package privatefile

import "os"

// LstatVersion checks the current file type even without a reusable version.
func LstatVersion(path string) (Version, bool, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return Version{}, false, err
	}
	return VersionOf(info), true, nil
}
