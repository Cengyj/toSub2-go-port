package inventoryremote

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestCPACheckManualUploadIsReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"absent", http.StatusNotFound, `{"error":"file not found"}`, nil},
		{"occupied", http.StatusOK, "body not needed for a presence check", ErrCPAFilenameConflict},
		{"proxy 404", http.StatusNotFound, "route not found", ErrIncomplete},
		{"management denied", http.StatusForbidden, "", ErrManagementForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != credentialsPath+"/download" || r.URL.Query().Get("name") != "member1@example.test.json" {
					t.Errorf("unexpected preflight request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reads.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}).(*cpaTarget)
			d, err := a.Prepare(syntheticAccount(1), "manual-preflight")
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithBeforeSend(t.Context(), func() error {
				t.Error("read-only preflight reached the write fence")
				return nil
			})
			err = a.CheckManualUpload(ctx, d)
			if reads.Load() != 1 || !errors.Is(err, tc.want) || errors.Is(err, ErrUnsent) != (tc.want != nil) ||
				errors.Is(err, ErrConflict) != (tc.want == ErrCPAFilenameConflict) {
				t.Fatalf("reads=%d, err=%v, want %v", reads.Load(), err, tc.want)
			}
			if tc.want == ErrManagementForbidden {
				var response *HTTPError
				if !errors.As(err, &response) || response.Status != tc.status {
					t.Fatalf("lost management status: %v", err)
				}
			}
		})
	}
}

func TestCPACreateManualRechecksFilename(t *testing.T) {
	for _, tc := range []struct {
		name         string
		hasHistory   bool
		modifiedFile bool
		want         error
	}{
		{"file appears after preflight", false, false, ErrCPAFilenameConflict},
		{"previous file changes after preflight", true, true, ErrCPAFilenameConflict},
		{"previous file is unchanged", true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var onDisk atomic.Value // []byte, initially absent
			var reads, writes atomic.Int32
			a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("name") != "member1@example.test.json" {
					t.Error("wrong destination filename")
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == credentialsPath+"/download":
					reads.Add(1)
					if body, ok := onDisk.Load().([]byte); ok {
						_, _ = w.Write(body)
						return
					}
					w.WriteHeader(http.StatusNotFound)
					sendJSON(w, map[string]string{"error": "file not found"})
				case r.Method == http.MethodPost && r.URL.Path == credentialsPath:
					writes.Add(1)
					sendJSON(w, map[string]string{"status": "ok"})
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}).(*cpaTarget)
			previous, err := a.Prepare(syntheticAccount(1), "previous-upload")
			if err != nil {
				t.Fatal(err)
			}
			d, err := a.Prepare(syntheticAccount(1), "new-upload")
			if err != nil {
				t.Fatal(err)
			}
			if tc.hasHistory {
				d.PreviousUploads = map[string]string{previous.Binding: previous.Digest}
				onDisk.Store(previous.body)
			}
			if err := a.CheckManualUpload(t.Context(), d); err != nil || reads.Load() != 1 || writes.Load() != 0 {
				t.Fatalf("preflight reads=%d, writes=%d, err=%v", reads.Load(), writes.Load(), err)
			}
			if tc.modifiedFile {
				changed, err := json.Marshal(map[string]string{"note": previous.Binding, "email": previous.Email})
				if err != nil {
					t.Fatal(err)
				}
				onDisk.Store(changed)
			} else {
				onDisk.Store(previous.body)
			}
			id, err := a.CreateManual(t.Context(), d)
			wantWrites := int32(0)
			if tc.want == nil {
				wantWrites = 1
				if id != d.RemoteID {
					t.Fatalf("unexpected destination %q", id)
				}
			}
			if !errors.Is(err, tc.want) || reads.Load() != 2 || writes.Load() != wantWrites {
				t.Fatalf("readback reads=%d, writes=%d, err=%v, want %v", reads.Load(), writes.Load(), err, tc.want)
			}
		})
	}
}
