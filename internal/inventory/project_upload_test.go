package inventory

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestProjectUploadBoundToInstallationTargetAndIdentity(t *testing.T) {
	repo, _ := setup(t)
	ctx := t.Context()
	target := "https://fixture.test"
	issue := func(r *Repository, instance string, n int, id string) string {
		t.Helper()
		m, err := r.ProjectUploadMarker(ctx, "sub2api", instance, account(n), id)
		if err != nil || !ValidProjectMarker(m) {
			t.Fatalf("issue project marker: %v", err)
		}
		return m
	}
	first := issue(repo, target, 1, "")
	same := New(filepath.Dir(filepath.Dir(repo.root)), nil)
	if issue(same, target, 1, "") != first {
		t.Fatal("reopening the same installation changed the marker")
	}
	for _, marker := range []string{issue(repo, target+"/other", 1, ""), issue(repo, target, 2, ""), issue(repo, target, 1, "7"), issue(New(t.TempDir(), nil), target, 1, "")} {
		if marker == first {
			t.Fatal("marker reused across an ownership boundary")
		}
	}
	proofs, err := repo.ProjectUploads(ctx, "sub2api", target)
	if err != nil || len(proofs) != 3 {
		t.Fatalf("target references: %d, %v", len(proofs), err)
	}
	if m, err := repo.ProjectUploadMarker(ctx, "sub2api", target, map[string]any{"credentials": map[string]any{"access_token": "incomplete-fixture"}}, ""); err != nil || m != "" {
		t.Fatal("incomplete legacy grant acquired project ownership or was refused")
	}
	dir, _, _ := repo.projectUploadDir("sub2api", target)
	bad := proofs[0]
	path := filepath.Join(dir, projectUploadKey(bad.Email, bad.UserID, bad.AccountID, bad.RemoteID)+".json")
	bad.TargetKey = "corrupt"
	if err := repo.writeRecord(ctx, path, bad); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ProjectUploads(ctx, "sub2api", target); !errors.Is(err, ErrUnavailable) {
		t.Fatal("corrupt evidence silently presented as an empty scope")
	}
}
