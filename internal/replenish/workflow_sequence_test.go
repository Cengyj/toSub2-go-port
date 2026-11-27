package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

func TestSeededInventoryWorkflow(t *testing.T) {
	for _, seed := range []int64{1126, 41, 2347, 80531} {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			runSeededInventoryWorkflow(t, seed)
		})
	}
}

func runSeededInventoryWorkflow(t *testing.T, seed int64) {
	random := rand.New(rand.NewSource(seed))
	var writes atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/accounts/import/codex-session" {
			t.Errorf("unexpected target request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
			return
		}
		n := writes.Add(1)
		if r.Header.Get("x-api-key") != syntheticAdminKey {
			w.WriteHeader(401)
			return
		}
		fmt.Fprintf(w, `{"code":0,"data":{"total":1,"created":1,"updated":0,"skipped":0,"failed":0,"items":[{"index":1,"action":"created","account_id":%d}]}}`, n)
	}))
	defer target.Close()

	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	x := setupWithProtector(t, protector)
	root := x.svc.dataRoot
	goodKey := false
	configure := func() {
		key := syntheticAdminKey
		if !goodKey {
			key = key[:len(key)-1] + "c"
		}
		adapter, err := remote.NewSub2API(sub2api.Config{BaseURL: target.URL, APIKey: key}, sub2api.UploadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		x.c.Adapter, x.c.BaseURL = adapter, target.URL
		// The service receives opaque revision identifiers, independently of key material.
		x.c.Revision = fmt.Sprintf("aa%d", writes.Load())
		if goodKey {
			x.c.Revision += "b"
		}
		x.c.Version = Version(x.c.Revision)
	}
	configure()
	// Each seed visits all seven actions. A failure prints the prefix through
	// the first diverging action, so subsequent shuffled actions are irrelevant.
	ids := make([]string, 0)
	original := map[string]string{}
	step, next, wantWrites := 0, 0, int32(0)
	trace := []string{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("seed=%d, prefix=%s", seed, strings.Join(trace, " → "))
		}
	})
	add := func() {
		next++
		token := fmt.Sprintf("seeded-refresh-%d", next)
		account := map[string]any{"type": "codex", "client_id": protocol.DefaultCodexClientID, "email": fmt.Sprintf("sequence-%d@example.invalid", next), "account_id": "workspace", "chatgpt_user_id": fmt.Sprint(next), "access_token": fmt.Sprintf("seeded-access-%d", next), "refresh_token": token, "expired": "2099-01-01T00:00:00Z"}
		raw, _ := json.Marshal(account)
		batch, err := x.repo.Import(t.Context(), newID(), []inventory.File{{Name: "sequence.json", Data: raw}})
		if err != nil || batch.Status != "complete" {
			t.Fatal(batch, err)
		}
		id := batch.Results[0].ID
		ids = append(ids, id)
		original[id] = string(raw)
	}
	add()
	for round := 0; round < 3; round++ {
		for _, n := range random.Perm(7) {
			action := []string{"import", "upload", "configure", "download", "remove", "refresh", "restart"}[n]
			if len(ids) == 0 {
				trace = append(trace, "import")
				add()
			}
			pos := random.Intn(len(ids))
			id := ids[pos]
			item, err := x.repo.Get(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			trace = append(trace, fmt.Sprintf("%s(%s)", action, item.Email))
			switch action {
			case "import":
				add()
			case "upload":
				op := newID()
				selected := selections(item)
				run := x.manual(t, "sub2api", op, selected)
				wantWrites++
				if (run.Accepted == 1) != goodKey || (!goodKey && run.Code != "management_unauthorized") {
					t.Fatal(run.Code, run.Results)
				}
				replayed := x.manual(t, "sub2api", op, selected)
				if !slices.Equal(run.Results, replayed.Results) {
					t.Fatal("replay changed receipt")
				}
			case "configure":
				goodKey = !goodKey
				configure()
			case "download":
				b, err := x.repo.Export(t.Context(), id, item.Generation)
				if err != nil || !sameSourceJSON(b, original[id]) {
					t.Fatal("wrong download", err)
				}
			case "remove":
				result, err := x.repo.Remove(t.Context(), selections(item))
				if err != nil || result[0].Code != "LOCAL_REMOVED" {
					t.Fatal(result, err)
				}
				ids = slices.Delete(ids, pos, pos+1)
			case "refresh":
				if _, err := x.svc.Status("sub2api"); err != nil {
					t.Fatal(err)
				}
			case "restart":
				if err := x.svc.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
				x.repo = inventory.New(root, protector)
				x.svc, err = New(root, x.repo, x.svc.deps)
				if err != nil {
					t.Fatal(err)
				}
				for _, remaining := range ids {
					b, err := x.repo.Download(t.Context(), remaining, false)
					if err != nil || !sameSourceJSON(b, original[remaining]) {
						t.Fatal("restarted inventory returned different source material", err)
					}
				}
			}
			page, err := x.repo.List(t.Context(), inventory.Query{})
			if err != nil || page.Total != len(ids) || writes.Load() != wantWrites {
				t.Fatalf("step %d inventory=%d/%d writes=%d/%d err=%v", step, page.Total, len(ids), writes.Load(), wantWrites, err)
			}
			step++
		}
	}
}

// Protected storage indents JSON when sealing. Compact without decoding token
// values, numbers or extensions to compare the exact JSON content.
func sameSourceJSON(download []byte, original string) bool {
	var compact bytes.Buffer
	return json.Compact(&compact, download) == nil && compact.String() == original
}
