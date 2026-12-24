#!/usr/bin/env python3
"""Exercise the local expiry HTTP route across real commit boundaries.

The Go overlay adds fault points to one temporary Store instance. No fixture
switch, global interceptor, real account or production data is needed.
"""
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile


STORE = r'''
type CommitObservation struct {
    Fail string
    Writes, Replacements, DirectorySyncs int
    Last error
}
type Store struct {
    Root string
    Observe *CommitObservation
}
'''

POINTS = r'''
    rename := os.Rename
    if observation := s.Observe; observation != nil && name == "job-meta.json" {
        observation.Writes++
        original := write
        write = func(file *os.File, data []byte) (int, error) {
            if observation.Fail == "short" || observation.Fail == "full" {
                n, err := original(file, data[:len(data)/2])
                if err == nil && observation.Fail == "full" {
                    err = syscall.ENOSPC
                }
                return n, err
            }
            return original(file, data)
        }
        rename = func(from, to string) error {
            if observation.Fail == "rename" {return os.ErrPermission}
            err := os.Rename(from, to)
            if err == nil { observation.Replacements++ }
            return err
        }
        sync := syncDir
        syncDir = func(root string) error {
            observation.DirectorySyncs++
            if observation.Fail == "directory" {return syscall.EIO}
            return sync(root)
        }
    }
'''

CASE = r'''
package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

func TestSyntheticExpiryCommitBoundary(t *testing.T) {
	const initial = `{"version":2,"jobs":[{"id":"local-date","email":"one@example.test","status":"imported","manual_expires_at":"2030-01-01T00:00:00Z","logs":["line"]}],"trash":[{"id":"retained","email":"deleted@example.test","state":"trashed","deletedAt":"2026-01-01T00:00:00Z","jobs":[{"id":"gone","email":"deleted@example.test","status":"imported","logs":["retained line"]}]}]}`
	const old, next, last = "2030-01-01T00:00:00Z", "2031-01-01T00:00:00Z", "2032-01-01T00:00:00Z"
	const name = "job-meta.json"
	const route = "/api/jobs/local-date/expiration"
	restore := func(t *testing.T, data []byte) (*store.Store, *jobs.Manager, credentials.Store) {
		t.Helper()
		disk, err := store.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err = disk.WriteBytes(t.Context(), name, data); err != nil {
			t.Fatal(err)
		}
		vault := credentials.NewMemoryStore()
		manager := jobs.NewManager(t.Context(), 1, disk, nil)
		manager.SetCredentialStore(vault)
		if err = manager.Restore(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			disk.Observe = nil
			if err := manager.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		return disk, manager, vault
	}
	check := func(t *testing.T, manager *jobs.Manager, want string) {
		t.Helper()
		row, ok := manager.Get("local-date")
		removed, retained := manager.GetTrash("retained")
		if !ok || len(manager.List()) != 1 || row.ManualExpiresAt != want || row.Attempts != 0 ||
			row.Status != jobs.StatusImported || len(row.Logs) != 1 || row.Logs[0] != "line" ||
			!retained || len(manager.ListTrash()) != 1 || len(removed.Jobs) != 1 ||
			len(removed.Jobs[0].Logs) != 1 || removed.Jobs[0].Logs[0] != "retained line" {
			t.Fatal("inconsistent account or trash snapshot")
		}
	}
	for _, tc := range []struct {
		fault                  string
		status                 int
		writes, renames, syncs int
		cause                  error
	}{
		{"cancel", 409, 0, 0, 0, nil},
		{"short", 409, 1, 0, 0, io.ErrShortWrite},
		{"full", 409, 1, 0, 0, syscall.ENOSPC},
		{"file-sync", 409, 1, 0, 0, syscall.EIO},
		{"rename", 409, 1, 0, 0, os.ErrPermission},
		{"directory", 503, 1, 1, 1, syscall.EIO},
		{"confirmed", 200, 1, 1, 1, nil},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			disk, m, vault := restore(t, []byte(initial))
			server := NewServer(config.Config{OutputRoot: disk.Root, StartupToken: "synthetic-token"}, m, embed.FS{}, nil, vault)
			if err := server.InitializationError(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := server.CloseContext(context.Background()); err != nil {
					t.Error(err)
				}
			})
			read := func() []byte {
				t.Helper()
				body, err := os.ReadFile(disk.Path(name))
				if err != nil {
					t.Fatal(err)
				}
				return body
			}
			before := read()
			check(t, m, old)
			observation := &store.CommitObservation{Fail: tc.fault}
			disk.Observe = observation
			request := func(date string, cancel bool) *httptest.ResponseRecorder {
				if !cancel {
					return frontendRequest(server, http.MethodPost, route, map[string]any{"expiresAt": date}, "synthetic-token")
				}
				ctx, stop := context.WithCancel(t.Context())
				stop()
				r := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"expiresAt":"2031-01-01T00:00:00Z"}`)).WithContext(ctx)
				r.Host = "127.0.0.1"
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("X-Console-Token", "synthetic-token")
				w := httptest.NewRecorder()
				server.Handler().ServeHTTP(w, r)
				return w
			}
			reply := request(next, tc.fault == "cancel")
			var receipt struct {
				Uncertain bool
				Error     string
				Job       json.RawMessage
			}
			if reply.Code != tc.status || reply.Header().Get("Cache-Control") != "no-store" ||
				json.Unmarshal(reply.Body.Bytes(), &receipt) != nil || receipt.Uncertain != (tc.fault == "directory") ||
				(len(receipt.Job) > 0) != (tc.status == 200) || (receipt.Error != "") != (tc.status != 200) ||
				strings.Contains(reply.Body.String(), disk.Root) {
				t.Fatalf("wrong public receipt status=%d", reply.Code)
			}
			if observation.Writes != tc.writes || observation.Replacements != tc.renames ||
				observation.DirectorySyncs != tc.syncs || !errors.Is(observation.Last, tc.cause) ||
				errors.Is(observation.Last, store.ErrDurabilityUncertain) != (tc.fault == "directory") {
				t.Fatal("wrong durable boundary")
			}
			want := old
			if tc.renames != 0 {
				want = next
			}
			check(t, m, want)
			published := read()
			if bytes.Equal(before, published) != (tc.renames == 0) {
				t.Fatal("incorrect replacement")
			}
			var doc struct {
				Version int
				Jobs    []map[string]any
				Trash   []json.RawMessage
			}
			if json.Unmarshal(published, &doc) != nil || doc.Version != 2 || len(doc.Jobs) != 1 ||
				doc.Jobs[0]["manual_expires_at"] != want || len(doc.Trash) != 1 {
				t.Fatal("wrong document")
			}
			if left, err := filepath.Glob(filepath.Join(disk.Root, ".job-meta.json.*.tmp")); err != nil || len(left) != 0 {
				t.Fatal("temporary file leak")
			}
			// Restart from the exact visible bytes, before any shutdown flush.
			_, restart, _ := restore(t, published)
			check(t, restart, want)
			if observation.Writes != tc.writes {
				t.Fatal("read or restart retried publication")
			}
			t.Logf("verified fault=%s status=%d attempts=%d replacements=%d syncs=%d uncertain=%t consistent=true",
				tc.fault, reply.Code, observation.Writes, observation.Replacements, observation.DirectorySyncs, receipt.Uncertain)
			// A later distinct, explicit edit succeeds. Its duplicate is a no-op.
			observation.Fail = ""
			for range 2 {
				if request(last, false).Code != http.StatusOK {
					t.Fatal("later local edit failed")
				}
			}
			check(t, m, last)
			if observation.Writes != tc.writes+1 || observation.Replacements != tc.renames+1 || observation.DirectorySyncs != tc.syncs+1 || observation.Last != nil {
				t.Fatal("later duplicate published a second write")
			}
			_, again, _ := restore(t, read())
			check(t, again, last)
		})
	}
}
'''


def patched_store(path):
    text = path.read_text()
    edits = [
        ('"path/filepath"', '"path/filepath"\n\t"syscall"'),
        ('type Store struct{ Root string }', STORE),
        ('return s.writeBytesWith(ctx, name, data, (*os.File).Write, syncDir, nil)',
         '''err := s.writeBytesWith(ctx, name, data, (*os.File).Write, syncDir, nil)
            if s.Observe!=nil && name=="job-meta.json" {s.Observe.Last=err}
            return err'''),
        ('target := s.Path(name)', POINTS + '\n target := s.Path(name)'),
        ('err = tmp.Sync()', '''if s.Observe!=nil && name=="job-meta.json" && s.Observe.Fail=="file-sync" {
            err = syscall.EIO
        } else {err = tmp.Sync()}'''),
        ('err = os.Rename(tmpName, target)', 'err = rename(tmpName, target)'),
    ]
    for src, dest in edits:
        if text.count(src) != 1:
            raise SystemExit("unexpected storage code, check overlay")
        text = text.replace(src, dest)
    return text


def main():
    root = Path.cwd() / "internal"
    store = root / "store/store.go"
    with tempfile.TemporaryDirectory(prefix="local-commit-") as name:
        temp = Path(name)
        (temp / "store.go").write_text(patched_store(store))
        test = temp / "local_commit_boundary_test.go"
        test.write_text(CASE)
        overlay = temp / "local.json"
        overlay.write_text(json.dumps({"Replace": {
            str(store): str(temp / "store.go"), str(root / "console" / test.name): str(test)}}))
        run = subprocess.run(
            ["go", "test", "-buildvcs=false", "-overlay=" + str(overlay), "-race", "-shuffle=20261215",
             "-count=3", "-timeout=3m", "-v", "-run", "^TestSyntheticExpiryCommitBoundary$", "./internal/console"],
            env=dict(os.environ, PWD=os.getcwd(), GOPROXY="off", GOTELEMETRY="off"), stdout=subprocess.PIPE, text=True)
    rows = [line.split("verified ")[1] for line in run.stdout.splitlines() if "verified fault=" in line]
    if run.returncode or len(rows) != 21 or len(set(rows)) != 7 or any(rows.count(v) != 3 for v in rows):
        for line in run.stdout.splitlines():
            if re.search(r"(local_commit_boundary_test[.]go|--- FAIL|panic:|WARNING: DATA RACE)", line):
                print(line)
        raise SystemExit("failed local publication matrix")
    for line in sorted(set(rows)):
        print(line)
    print("21/21 checks passed, 42 restarts from captured metadata, 21 later edits, 0 duplicate writes")


if __name__ == "__main__":
    main()
