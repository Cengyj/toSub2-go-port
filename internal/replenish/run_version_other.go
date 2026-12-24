//go:build !darwin && !linux

package replenish

import (
	"context"
	"os"
)

const historyVersions = false

func walkRunFiles(ctx context.Context, dir string, visit visitRunFile) error {
	return walkRunFilesPortable(ctx, dir, visit)
}

// Only identity and mtime are portable here. A full scan always rereads
// every relevant journal and cannot publish reusable file versions.
func runDirectoryChange(_, _ os.FileInfo) bool { return false }
