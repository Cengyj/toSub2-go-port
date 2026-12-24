package inventory

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
)

// Sub2API 2.24.3 ExportData omits the optional type/version headers. These
// fields reproduce its public export contract without using real credentials.
func sub2ExportFixture(accounts ...map[string]any) File {
	return File{Name: "sub2api-export.json", Data: raw(map[string]any{
		"exported_at": "2026-11-25T02:22:00Z", "proxies": []any{}, "accounts": accounts,
		"skipped_shadows": 0, "extension": map[string]any{"precise": json.Number("90071992547409939"), "enabled": false, "empty": []any{}},
	})}
}

func TestSub2LoadFactorSurvivesDispatchAndExistingInventory(t *testing.T) {
	row := account(42)
	row["load_factor"] = 300
	item, code := parseEntry(raw(row), nil)
	if item == nil {
		t.Fatal("valid load factor rejected", code)
	}
	current, err := item.material.Account()
	if err != nil || current["load_factor"] != json.Number("300") {
		t.Fatal("source load factor lost from dispatch material", err)
	}
	// Inventory created by earlier releases only retained the source option
	// in the protected original. Never recover credentials from that copy.
	delete(current, "load_factor")
	current["credentials"].(map[string]any)["access_token"] = "new-synthetic-grant"
	item.material.Current = raw(current)
	current, err = item.material.Account()
	if err != nil || current["load_factor"] != json.Number("300") || current["credentials"].(map[string]any)["access_token"] != "new-synthetic-grant" {
		t.Fatal("legacy load factor read changed the current grant", err)
	}
	for _, invalid := range []any{0, 10001, "123", 3.5} {
		row["load_factor"] = invalid
		if parsed, code := parseEntry(raw(row), nil); parsed != nil || code != "INVALID_FIELD_TYPE" {
			t.Fatal("invalid load factor passed static validation", invalid)
		}
	}
	row["load_factor"] = nil
	if parsed, code := parseEntry(raw(row), nil); parsed == nil {
		t.Fatal("optional null load factor rejected", code)
	}
}

func TestSub2APIExportImportPreservesAccountsAndEnablesReplenishment(t *testing.T) {
	r, _ := setup(t)
	network := new(mockNetwork)
	previous := http.DefaultTransport
	http.DefaultTransport = network
	t.Cleanup(func() { http.DefaultTransport = previous })
	accounts := []map[string]any{account(41), account(42), account(43)}
	for _, a := range accounts {
		c := a["credentials"].(map[string]any)
		c["expires_at"] = json.Number("4070908800")
		c["expires_in"] = 3600
		c["auth_mode"] = "oauth"
		c["session_token"] = ""
		c["workspace_id"] = c["chatgpt_account_id"]
		a["group_ids"] = []any{}
	}
	f := sub2ExportFixture(accounts...)
	b, err := r.Import(t.Context(), "sub2-current-export", []File{f})
	if err != nil || b.Status != "complete" || len(b.Results) != 3 {
		t.Fatalf("new export import: err=%v status=%s results=%d", err, b.Status, len(b.Results))
	}
	seen := map[string]bool{}
	for n, result := range b.Results {
		if result.Status != "saved" || result.Code != "SAVED_AVAILABLE" || seen[result.ID] {
			t.Fatalf("account %d was rejected or merged with another workspace user: %s / %s", n, result.Status, result.Code)
		}
		seen[result.ID] = true
		i, err := r.Get(t.Context(), result.ID)
		if err != nil || i.State != "available" || i.ScopedReferences || !i.ExpiresAt.Equal(time.Unix(4070908800, 0)) {
			t.Fatalf("unexpected static import state at account %d", n)
		}
		m, err := r.Material(t.Context(), i.ID, i.Generation)
		var compactSource bytes.Buffer
		if err != nil || json.Compact(&compactSource, m.Source) != nil || !bytes.Equal(compactSource.Bytes(), raw(accounts[n])) {
			t.Fatalf("source account %d did not survive protected readback", n)
		}
		privateExport, err := m.Export()
		if err != nil {
			t.Fatal("source export failed")
		}
		var exported map[string]json.RawMessage
		if json.Unmarshal(privateExport, &exported) != nil || exported["type"] != nil || exported["version"] != nil ||
			!bytes.Contains(privateExport, []byte("90071992547409939")) || !bytes.Contains(privateExport, []byte(`"skipped_shadows":0`)) ||
			!bytes.Contains(privateExport, []byte(`"enabled":false`)) || !bytes.Contains(privateExport, []byte(`"empty":[]`)) {
			t.Fatal("new export wrapper was rewritten")
		}
		dispatch, err := m.Account()
		if err != nil || dispatch["concurrency"] != json.Number("0") || dispatch["auto_pause_on_expired"] != false {
			t.Fatal("explicit dispatch zero values were changed")
		}
		if dispatch["credentials"].(map[string]any)["session_token"] != nil || dispatch["group_ids"] != nil {
			t.Fatal("source-only fields leaked to dispatch material")
		}
	}
	if claimed, err := r.Claim(t.Context(), "sub2api", instance, 1, 1, "rule-already-enabled"); err != nil || !seen[claimed.ID] {
		t.Fatal("newly imported stock was unavailable for replenishment", err)
	}
	// A lost response is read back or replayed with the original batch ID.
	readback, err := r.Batch(t.Context(), b.ID)
	if err != nil || !bytes.Equal(raw(readback), raw(b)) {
		t.Fatal("batch readback changed confirmed results")
	}
	replayed, err := r.Import(t.Context(), b.ID, []File{f})
	if err != nil || !bytes.Equal(raw(replayed), raw(b)) {
		t.Fatal("same operation replay created different results")
	}
	duplicates, err := r.Import(t.Context(), "sub2-cross-format", []File{wrapped(accounts[0]), {Name: "cpa.json", Data: raw(native(42))}})
	if err != nil || len(duplicates.Results) != 2 || duplicates.Results[0].Status != "duplicate" || duplicates.Results[1].Status != "duplicate" ||
		duplicates.Results[0].ID != b.Results[0].ID || duplicates.Results[1].ID != b.Results[1].ID {
		t.Fatal("cross-format reimport did not retain original identity")
	}
	if network.calls.Load() != 0 {
		t.Fatal("static import made an outbound request")
	}
}

func TestSub2APIExportRejectsUnrecognizedAndAmbiguousWrappers(t *testing.T) {
	for name, edit := range map[string]func(map[string]any){
		"missing export timestamp": func(d map[string]any) { delete(d, "exported_at") },
		"invalid export timestamp": func(d map[string]any) { d["exported_at"] = "yesterday" },
		"nonstring timestamp":      func(d map[string]any) { d["exported_at"] = 123 },
		"missing proxies":          func(d map[string]any) { delete(d, "proxies") },
		"null proxies":             func(d map[string]any) { d["proxies"] = nil },
		"object proxies":           func(d map[string]any) { d["proxies"] = map[string]any{} },
		"type only":                func(d map[string]any) { d["type"] = "sub2api-data" },
		"version only":             func(d map[string]any) { d["version"] = 1 },
		"null type":                func(d map[string]any) { d["type"] = nil },
		"foreign type":             func(d map[string]any) { d["type"] = "foreign"; d["version"] = 1 },
		"future version":           func(d map[string]any) { d["type"] = "sub2api-data"; d["version"] = 2 },
		"wrong accounts type":      func(d map[string]any) { d["accounts"] = map[string]any{} },
	} {
		t.Run(name, func(t *testing.T) {
			d, err := object(sub2ExportFixture(account(51)).Data)
			if err != nil {
				t.Fatal(err)
			}
			edit(d)
			parsed, err := parseFiles([]File{{Data: raw(d)}})
			if err != nil || len(parsed) != 1 || parsed[0].Status != "rejected" || parsed[0].candidate != nil {
				t.Fatal("unsupported envelope accepted")
			}
		})
	}
	for _, replacement := range []string{`"exported_at":"2026-11-25T02:22:00Z","exported_at":`, `"exported_at":"2026-11-25T02:22:00Z","exportedAt":`} {
		input := strings.Replace(string(sub2ExportFixture(account(51)).Data), `"exported_at":`, replacement, 1)
		parsed, err := parseFiles([]File{{Data: json.RawMessage(input)}})
		if err != nil || len(parsed) != 1 || parsed[0].Status != "rejected" {
			t.Fatal("ambiguous export header accepted")
		}
	}
}

func TestSub2APIExportValidatesEachAccount(t *testing.T) {
	r, _ := setup(t)
	badClient := account(62)
	badClient["credentials"].(map[string]any)["client_id"] = protocol.DefaultBPSClientID
	foreign := account(63)
	foreign["platform"] = "anthropic"
	b, err := r.Import(t.Context(), "mixed-sub2-export", []File{sub2ExportFixture(account(61), badClient, foreign, account(64))})
	if err != nil || b.Status != "partial" || len(b.Results) != 4 {
		t.Fatalf("mixed export did not produce per-account results: %v", err)
	}
	for n, want := range []string{"saved", "rejected", "rejected", "saved"} {
		if b.Results[n].Status != want {
			t.Fatalf("account %d: want %s, got %s", n, want, b.Results[n].Status)
		}
	}
	if b.Results[1].Code != "INCOMPATIBLE_OAUTH_CLIENT" || b.Results[2].Code != "UNSUPPORTED_PROVIDER_OR_FORMAT" {
		t.Fatal("rejected account diagnostics lost their reason")
	}
}

// Real-file verification is explicitly opt-in and entirely local. The random
// key lives only in memory; temporary ciphertext is deleted by testing cleanup.
// Failures print fixed result codes, never user identities or OAuth material.
func TestInventoryImportLocalFile(t *testing.T) {
	path := os.Getenv("TOSUB2_INVENTORY_IMPORT_FIXTURE_PATH")
	if path == "" {
		t.Skip("opt-in isolated local file import")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("cannot read local import fixture")
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal("cannot create ephemeral protection key")
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatal("cannot initialize ephemeral protection")
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal("cannot initialize ephemeral protection")
	}
	r := New(t.TempDir(), &localImportProtector{aead: aead})
	network := new(mockNetwork)
	previous := http.DefaultTransport
	http.DefaultTransport = network
	t.Cleanup(func() { http.DefaultTransport = previous })
	b, err := r.Import(t.Context(), "isolated-local-file", []File{{Name: "local-fixture.json", Data: data}})
	if err != nil {
		t.Fatal("local fixture import did not commit")
	}
	if b.Status != "complete" || len(b.Results) == 0 {
		for n, result := range b.Results {
			t.Logf("item %d: %s / %s", n+1, result.Status, result.Code)
		}
		t.Fatal("local fixture has rejected or unconfirmed items")
	}
	for n, result := range b.Results {
		i, err := r.Get(t.Context(), result.ID)
		if err != nil || i.State != "available" {
			t.Fatalf("item %d was not available for replenishment", n+1)
		}
		m, err := r.Material(t.Context(), i.ID, i.Generation)
		if err != nil {
			t.Fatalf("item %d protected readback failed", n+1)
		}
		if _, err := m.Account(); err != nil {
			t.Fatalf("item %d dispatch material unreadable", n+1)
		}
	}
	if network.calls.Load() != 0 {
		t.Fatal("local import attempted network access")
	}
	t.Logf("confirmed %d local available accounts; outbound requests=%d", len(b.Results), network.calls.Load())
}

type localImportProtector struct{ aead cipher.AEAD }

func (p *localImportProtector) SealContext(_ context.Context, _ string, plain, aad []byte) ([]byte, error) {
	nonce := make([]byte, p.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return json.Marshal(p.aead.Seal(nonce, nonce, plain, aad))
}

func (p *localImportProtector) OpenContext(_ context.Context, _ string, encrypted, aad []byte) ([]byte, error) {
	var data []byte
	if err := json.Unmarshal(encrypted, &data); err != nil {
		return nil, errors.New("invalid protected local fixture")
	}
	n := p.aead.NonceSize()
	if len(data) < n {
		return nil, errors.New("invalid protected local fixture")
	}
	return p.aead.Open(nil, data[:n], data[n:], aad)
}
