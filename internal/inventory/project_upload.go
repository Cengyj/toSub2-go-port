package inventory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// An account-management upload can be identified after a lost acknowledgement
// only if the target returns the locally issued marker and the same identity.
// Keep this evidence separate from inventory ownership and cleanup authority.
type ProjectUpload struct {
	Schema    int    `json:"schema"`
	TargetKey string `json:"targetKey"`
	Marker    string `json:"marker"`
	Email     string `json:"email"`
	UserID    string `json:"userId"`
	AccountID string `json:"accountId"`
	RemoteID  string `json:"remoteId,omitempty"`
}

const projectUploadPrefix = "tosub2-upload-v1-"

func ValidProjectMarker(marker string) bool {
	suffix, ok := strings.CutPrefix(marker, projectUploadPrefix)
	return ok && validID(suffix)
}

func projectUploadKey(email, user, workspace, remoteID string) string {
	return hashParts("project-upload-v1", email, user, workspace, remoteID)
}

func (r *Repository) projectUploadDir(target, instance string) (string, string, error) {
	if r == nil || r.root == "" || (target != "cpa" && target != "sub2api") || instance == "" {
		return "", "", ErrInvalid
	}
	key := hashParts("project-target-v1", target, instance)
	return filepath.Join(r.root, "project-uploads", key), key, nil
}

func (r *Repository) ProjectUploadMarker(ctx context.Context, target, instance string, account map[string]any, remoteID string) (string, error) {
	return r.projectUploadMarker(ctx, target, instance, account, remoteID, true)
}

// ExistingProjectUploadMarker looks up a prior upload without issuing a new
// marker for an account encountered in a remote listing.
func (r *Repository) ExistingProjectUploadMarker(ctx context.Context, target, instance string, account map[string]any, remoteID string) (string, error) {
	return r.projectUploadMarker(ctx, target, instance, account, remoteID, false)
}

func (r *Repository) projectUploadMarker(ctx context.Context, target, instance string, account map[string]any, remoteID string, create bool) (string, error) {
	if r == nil {
		return "", nil
	}
	dir, targetKey, err := r.projectUploadDir(target, instance)
	if err != nil {
		return "", err
	}
	c, _ := legacyUploadCandidate(account)
	if c == nil || c.item.UserID == "" {
		// Older uploads can carry incomplete/access-only grants. Preserve their
		// existing upload contract without claiming project provenance.
		return "", nil
	}
	item := c.item
	key := projectUploadKey(item.Email, item.UserID, item.Workspace, remoteID)
	path := filepath.Join(dir, key+".json")
	release, err := r.lock("project-upload/" + targetKey + "/" + key)
	if err != nil {
		return "", err
	}
	defer release()
	var proof ProjectUpload
	_, err = r.readRecord(ctx, path, &proof)
	if errors.Is(err, ErrNotFound) {
		if !create {
			return "", nil
		}
		var nonce [32]byte
		rand.Read(nonce[:])
		proof = ProjectUpload{Schema: 1, TargetKey: targetKey, Marker: projectUploadPrefix + hex.EncodeToString(nonce[:]),
			Email: item.Email, UserID: item.UserID, AccountID: item.Workspace, RemoteID: remoteID}
		err = r.writeRecord(ctx, path, proof)
	}
	if err != nil {
		return "", err
	}
	if !proof.matches(targetKey, key) {
		return "", ErrUnavailable
	}
	if err = r.syncDirectory(dir); err != nil {
		return "", ErrUncertain
	}
	return proof.Marker, nil
}

func (p ProjectUpload) matches(targetKey, key string) bool {
	return p.Schema == 1 && p.TargetKey == targetKey && p.Email != "" && p.UserID != "" && p.AccountID != "" &&
		ValidProjectMarker(p.Marker) && key == projectUploadKey(p.Email, p.UserID, p.AccountID, p.RemoteID)
}

func (r *Repository) ProjectUploads(ctx context.Context, target, instance string) ([]ProjectUpload, error) {
	dir, key, err := r.projectUploadDir(target, instance)
	if err != nil {
		return nil, err
	}
	var proofs []ProjectUpload
	err = r.visitProjectUploads(ctx, dir, key, func(p ProjectUpload) {
		proofs = append(proofs, p)
	})
	if err != nil {
		return nil, err
	}
	return proofs, nil
}

// ForeignProjectMarkers checks only exact marker collisions. A remote ID,
// mailbox or workspace in a different installation has no authority here.
func (r *Repository) ForeignProjectMarkers(ctx context.Context, target, instance string, markers map[string]string) (map[string]bool, error) {
	dir, current, err := r.projectUploadDir(target, instance)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(dir)
	if err := r.checkPath(root); err != nil {
		return nil, err
	}
	dirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	blocked := make(map[string]bool)
	for _, d := range dirs {
		if d.Name() == current {
			continue
		}
		if !d.IsDir() || !validID(d.Name()) {
			return nil, ErrUnavailable
		}
		err := r.visitProjectUploads(ctx, filepath.Join(root, d.Name()), d.Name(), func(p ProjectUpload) {
			if id := markers[p.Marker]; id != "" {
				blocked[id] = true
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return blocked, ctx.Err()
}

func (r *Repository) visitProjectUploads(ctx context.Context, dir, key string, visit func(ProjectUpload)) error {
	if err := r.checkPath(dir); err != nil {
		return err
	}
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ErrUnavailable
	}
	var buf []byte
	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok { // privatefile may have an in-progress temporary replacement.
			continue
		}
		var p ProjectUpload
		if _, err = r.readBufferedRecord(ctx, filepath.Join(dir, f.Name()), &p, &buf); err != nil {
			return err
		}
		if !p.matches(key, name) {
			return ErrUnavailable
		}
		visit(p)
	}
	return ctx.Err()
}
