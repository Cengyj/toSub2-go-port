package inventoryremote

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestProjectMarkerSelectionIsImmutableAndComposes(t *testing.T) {
	first := accountMarkerFixture
	second := "tosub2-upload-v1-" + strings.Repeat("b", 64)
	invalid := "tosub2-upload-v1-not-a-marker"
	markers := []string{first, invalid}
	ctx := WithProjectMarkers(t.Context(), markers)
	markers[0] = second
	if !wantsProjectMarker(ctx, first) || wantsProjectMarker(ctx, second) || wantsProjectMarker(ctx, invalid) {
		t.Fatal("the caller's input changed the retained project selection")
	}
	combined := WithProjectMarkers(ctx, []string{second, first, ""})
	if !wantsProjectMarker(combined, first) || !wantsProjectMarker(combined, second) || wantsProjectMarker(ctx, second) {
		t.Fatal("nested selections replaced or mutated an earlier context")
	}
	if WithProjectMarkers(ctx, []string{first, invalid, ""}) != ctx {
		t.Fatal("unchanged selection unnecessarily copied the context")
	}
	full := WithProjectSources(ctx)
	if WithProjectMarkers(full, []string{second, invalid}) != full || !wantsProjectMarker(full, first) || !wantsProjectMarker(full, second) || wantsProjectMarker(full, invalid) {
		t.Fatal("targeted selection changed the full project-source contract")
	}
}

func TestCPAProjectMarkerSelectionDownloadsOnlyRequestedEvidence(t *testing.T) {
	first := accountMarkerFixture
	second := "tosub2-upload-v1-" + strings.Repeat("b", 64)
	for _, tc := range []struct {
		name    string
		context func(context.Context) context.Context
		first   bool
		second  bool
	}{
		{name: "ordinary", context: func(ctx context.Context) context.Context { return ctx }},
		{name: "empty", context: func(ctx context.Context) context.Context { return WithProjectMarkers(ctx, nil) }},
		{name: "invalid", context: func(ctx context.Context) context.Context {
			return WithProjectMarkers(ctx, []string{"", "not-a-project-marker", bindingPrefix + strings.Repeat("a", 64)})
		}},
		{name: "selected first", first: true, context: func(ctx context.Context) context.Context {
			return WithProjectMarkers(ctx, []string{first})
		}},
		{name: "selected second", second: true, context: func(ctx context.Context) context.Context {
			return WithProjectMarkers(ctx, []string{second})
		}},
		{name: "combined", first: true, second: true, context: func(ctx context.Context) context.Context {
			return WithProjectMarkers(WithProjectMarkers(ctx, []string{first}), []string{second})
		}},
		{name: "full project", first: true, second: true, context: WithProjectSources},
		{name: "full project with selection", first: true, second: true, context: func(ctx context.Context) context.Context {
			return WithProjectMarkers(WithProjectSources(ctx), []string{first})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var uploads [2]Dispatch
			rows := make([]map[string]any, len(uploads))
			for i, marker := range []string{first, second} {
				var err error
				uploads[i], err = (&cpaTarget{}).PrepareAccount(syntheticAccount(i+1), "project-observation", marker)
				if err != nil {
					t.Fatal(err)
				}
				rows[i] = cpaFile(i + 1)
				rows[i]["name"], rows[i]["note"] = uploads[i].RemoteID, marker
			}
			var mu sync.Mutex
			downloads := make(map[string]int)
			adapter := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case credentialsPath:
					if r.Method != http.MethodGet {
						t.Error("read-only observation reached a mutation")
					}
					cpaPage(w, r, rows)
				case credentialsPath + "/download":
					name := r.URL.Query().Get("name")
					mu.Lock()
					downloads[name]++
					mu.Unlock()
					for _, upload := range uploads {
						if upload.RemoteID == name {
							_, _ = w.Write(upload.body)
							return
						}
					}
					t.Error("observation downloaded an unrelated filename")
					w.WriteHeader(http.StatusNotFound)
				case cpaUsagePath:
					forward(w, http.StatusOK, whamBody(readForward(t, r)))
				default:
					t.Errorf("unexpected observation path %s", r.URL.Path)
				}
			})
			observation, err := adapter.Observe(tc.context(t.Context()))
			if err != nil || !observation.Complete || len(observation.Records) != len(uploads) {
				t.Fatal("targeted project observation failed", err)
			}
			mu.Lock()
			defer mu.Unlock()
			for i, requested := range []bool{tc.first, tc.second} {
				upload, row := uploads[i], observation.Records[i]
				wantDownloads := 0
				if requested {
					wantDownloads = 1
					if row.RemoteID != upload.RemoteID || row.ProjectMarker != upload.Binding {
						t.Fatal("requested evidence did not expose its confirmed filename and project marker")
					}
				} else if row.RemoteID != "file-"+hash("cpa-file", upload.RemoteID) || row.ProjectMarker != "" {
					t.Fatal("unselected project record changed its ordinary observation contract")
				}
				if downloads[upload.RemoteID] != wantDownloads || row.State != Normal || row.Binding != "" || row.CleanupProof != "" {
					t.Fatalf("record %d: downloads=%d want=%d state=%q; project evidence changed inventory ownership", i, downloads[upload.RemoteID], wantDownloads, row.State)
				}
			}
		})
	}
}
