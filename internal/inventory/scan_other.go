//go:build !darwin

package inventory

import "context"

func (r *Repository) scanDirectory(ctx context.Context, dir string) ([]*record, error) {
	return r.portableRecords(ctx, dir)
}
