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
	if err = r.checkPath(dir); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	proofs := make([]ProjectUpload, 0, len(files))
	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok { // privatefile may have an in-progress temporary replacement.
			continue
		}
		var p ProjectUpload
		if _, err = r.readRecord(ctx, filepath.Join(dir, f.Name()), &p); err != nil {
			return nil, err
		}
		if !p.matches(key, name) {
			return nil, ErrUnavailable
		}
		proofs = append(proofs, p)
	}
	return proofs, nil
}
