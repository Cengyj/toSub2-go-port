package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
)

func cleanupIdentity(n int) Sub2CleanupIdentity {
	c := account(n)["credentials"].(map[string]any)
	return Sub2CleanupIdentity{RemoteID: strconv.Itoa(n), Email: c["email"].(string), ClientID: protocol.DefaultCodexClientID,
		UserID: c["chatgpt_user_id"].(string), Workspace: c["chatgpt_account_id"].(string)}
}

func expectAbsentSub2(t *testing.T, r *Repository, candidates []Sub2CleanupIdentity, ids ...string) {
	t.Helper()
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	got, err := r.AbsentSub2Credentials(t.Context(), instance, candidates)
	if err != nil || !maps.Equal(want, got) {
		t.Fatalf("absent=%v want=%v err=%v", got, want, err)
	}
}

func expectCredentialStates(t *testing.T, r *Repository, rows []Sub2CleanupIdentity, want map[string]Sub2CredentialState) {
	t.Helper()
	states, err := r.Sub2CredentialAbsence(t.Context(), instance, rows)
	if err != nil || !maps.Equal(states, want) {
		t.Errorf("credential states = %v, want %v, err = %v", states, want, err)
	}
	if states["not-checked"] != Sub2CredentialUnconfirmed {
		t.Error("missing result authorized absence")
	}
	var absent []string
	for id, state := range want {
		if state == Sub2CredentialAbsent {
			absent = append(absent, id)
		}
	}
	expectAbsentSub2(t, r, rows, absent...)
}

func TestSub2CredentialAbsenceReportsLocalEvidence(t *testing.T) {
	r, p := setup(t)
	reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	i := importItem(t, r, 1)
	a, b, c, d := cleanupIdentity(1), cleanupIdentity(2), cleanupIdentity(3), cleanupIdentity(4)
	b.Email, b.Workspace = " "+strings.ToUpper(a.Email)+" ", "elsewhere"
	c.UserID = a.UserID
	rows := []Sub2CleanupIdentity{a, b, c, d}
	check := func(state Sub2CredentialState) {
		t.Helper()
		expectCredentialStates(t, reader, rows, map[string]Sub2CredentialState{"1": state, "2": state, "3": state, "4": Sub2CredentialAbsent})
	}
	opens := p.openCalls.Load()
	check(Sub2CredentialPresent)
	remove := r.removeFile
	r.removeFile = func(context.Context, string) error { return io.ErrClosedPipe }
	if got := removeItem(t, r, i); got.Code != ErrUnavailable.Error() {
		t.Fatal("failed to interrupt removal", got.Code)
	}
	r.removeFile = remove
	check(Sub2CredentialPending)
	pending, err := r.Get(t.Context(), i.ID)
	if err != nil || removeItem(t, r, pending).Code != "LOCAL_REMOVED" {
		t.Fatal("failed to resume removal", err)
	}
	check(Sub2CredentialAbsent)
	if p.openCalls.Load() != opens {
		t.Error("credential reason opened private material")
	}
	reader.syncDirectory = func(string) error { return io.ErrClosedPipe }
	if got, err := reader.Sub2CredentialAbsence(t.Context(), instance, rows); !errors.Is(err, ErrUncertain) || len(got) != 0 || got["1"] != Sub2CredentialUnconfirmed {
		t.Error("uncertain commit returned usable verdicts", got, err)
	}
}

func TestSub2CredentialAbsenceReportsIdentityAndMarkerConflicts(t *testing.T) {
	r, _ := setup(t)
	a, b, c, d, e := cleanupIdentity(1), cleanupIdentity(2), cleanupIdentity(3), cleanupIdentity(4), cleanupIdentity(5)
	b.UserID, c.ClientID = "", ""
	d.Binding = "tosub2-stock-" + strings.Repeat("a", 64)
	rows := []Sub2CleanupIdentity{a, b, c, d, e}
	expectCredentialStates(t, r, rows, map[string]Sub2CredentialState{
		"1": Sub2CredentialAbsent, "2": Sub2CredentialInvalid, "3": Sub2CredentialInvalid, "4": Sub2CredentialConflict, "5": Sub2CredentialAbsent,
	})
	e.Binding = d.Binding
	expectCredentialStates(t, r, []Sub2CleanupIdentity{d, e, a, a}, map[string]Sub2CredentialState{
		"1": Sub2CredentialInvalid, "4": Sub2CredentialConflict, "5": Sub2CredentialConflict,
	})
	d.Observed = &Sub2MarkerOwners{}
	d.Observed.Add(d.Binding, "9")
	expectCredentialStates(t, r, []Sub2CleanupIdentity{d}, map[string]Sub2CredentialState{"4": Sub2CredentialConflict})
	if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, d); release != nil || !errors.Is(err, ErrInvalid) {
		t.Fatal("observed marker conflict passed admission", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := r.Sub2CredentialAbsence(ctx, instance, rows); !errors.Is(err, context.Canceled) || len(got) != 0 {
		t.Error("canceled read returned usable verdicts", got, err)
	}
}

func TestSub2CredentialAbsenceReportsDeliveryState(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  Sub2CredentialState
	}{
		{"upload_unknown", Sub2CredentialPending},
		{"delete_unknown", Sub2CredentialPending},
		{"quarantined", Sub2CredentialConflict},
		{"accepted", Sub2CredentialAbsent},
	} {
		t.Run(tc.state, func(t *testing.T) {
			r, _, a := cleanupTombstone(t, tc.state)
			b := cleanupIdentity(2)
			for _, marker := range []string{a.Binding, ""} {
				a.Binding = marker
				expectCredentialStates(t, r, []Sub2CleanupIdentity{a, b}, map[string]Sub2CredentialState{"1": tc.want, "2": Sub2CredentialAbsent})
				release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a)
				if release != nil {
					release()
				}
				if (release != nil && err == nil) != (tc.want == Sub2CredentialAbsent) {
					t.Errorf("last check diverged from expected outcome, err = %v", err)
				}
			}
			if tc.state == "accepted" {
				b.RemoteID = a.RemoteID
				expectCredentialStates(t, r, []Sub2CleanupIdentity{b}, map[string]Sub2CredentialState{"1": Sub2CredentialConflict})
			}
		})
	}
	t.Run("legacy", func(t *testing.T) {
		r, _ := setup(t)
		if err := startUnknownLegacyUpload(t.Context(), r, account(1)); err != nil {
			t.Fatal(err)
		}
		expectCredentialStates(t, r, []Sub2CleanupIdentity{cleanupIdentity(1), cleanupIdentity(2)}, map[string]Sub2CredentialState{
			"1": Sub2CredentialPending, "2": Sub2CredentialAbsent,
		})
	})
}

func TestSub2CleanupAbsenceUsesCurrentCredentials(t *testing.T) {
	r, protector := setup(t)
	other := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	a, b, c, d := cleanupIdentity(1), cleanupIdentity(2), cleanupIdentity(3), cleanupIdentity(4)
	b.Email, b.Workspace = " "+strings.ToUpper(a.Email)+" ", "distinct-workspace"
	c.UserID = a.UserID
	all := []Sub2CleanupIdentity{a, b, c, d}
	if raw, err := json.Marshal(a); err != nil || string(raw) != "{}" {
		t.Fatal("private diagnostic fields entered JSON")
	}
	expectAbsentSub2(t, other, all, "1", "2", "3", "4")
	item := importItem(t, r, 1)
	expectAbsentSub2(t, other, all, "4")
	if _, err := r.Activate(t.Context(), []Selection{{ID: item.ID, Revision: item.Revision}}, false); err != nil {
		t.Fatal(err)
	}
	item, err := r.Get(t.Context(), item.ID)
	if err != nil || item.State != "paused" {
		t.Fatal("fixture did not pause", err)
	}
	if err := os.Remove(r.materialPath(item.ID, item.Generation)); err != nil {
		t.Fatal(err)
	}
	opens := protector.openCalls.Load()
	expectAbsentSub2(t, other, all, "4")
	if protector.openCalls.Load() != opens {
		t.Fatal("absence scan opened grant material")
	}
	if got := removeItem(t, r, item); got.Code != "LOCAL_REMOVED" {
		t.Fatal(got.Code)
	}
	expectAbsentSub2(t, other, all, "1", "2", "3", "4")
	syncDir := other.syncDirectory
	other.syncDirectory = func(string) error { return io.ErrClosedPipe }
	if got, err := other.AbsentSub2Credentials(t.Context(), instance, all); err == nil || got["1"] {
		t.Fatal("uncommitted removal counted as absence", got, err)
	}
	other.syncDirectory = syncDir
	protector.failSealAt.Store(protector.sealCalls.Load() + 1)
	batch, err := r.Import(t.Context(), "redo", []File{wrapped(account(1))})
	if err != nil || batch.Results[0].Status != "save_pending" {
		t.Fatal("fixture did not reserve", err)
	}
	expectAbsentSub2(t, other, all, "4")
}

func TestSub2CleanupAbsenceFencesOnlyRelatedImports(t *testing.T) {
	for _, kind := range []string{"same email different workspace", "same user different email", "identical"} {
		t.Run(kind, func(t *testing.T) {
			r, p := setup(t)
			other := New(filepath.Dir(filepath.Dir(r.root)), p)
			c := cleanupIdentity(1)
			switch kind {
			case "same email different workspace":
				c.Email, c.Workspace, c.UserID = strings.ToUpper(c.Email), "second", "second"
			case "same user different email":
				c.Email = "another@example.invalid"
			}
			release, err := r.HoldAbsentSub2Credential(t.Context(), instance, c)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			files := []File{wrapped(account(1), account(2))}
			batch, err := other.Import(t.Context(), "racing", files)
			if err != nil || len(batch.Results) != 2 || batch.Results[0].Code != "CONCURRENT_OPERATION" || batch.Results[1].Status != "saved" {
				t.Fatal("lease did not block only the related item", err, batch.Results)
			}
			release()
			batch, err = other.Import(t.Context(), "racing", files)
			if err != nil || batch.Status != "complete" || batch.Results[0].Status != "saved" {
				t.Fatal("release did not unblock original import", err)
			}
			if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, c); err == nil || release != nil {
				t.Fatal("old absence authorized work after import")
			}
		})
	}
}

func TestSub2CleanupAbsenceDuringImport(t *testing.T) {
	r, p := setup(t)
	other := New(filepath.Dir(filepath.Dir(r.root)), p)
	a, b := cleanupIdentity(1), cleanupIdentity(3)
	started, resume := make(chan struct{}), make(chan struct{})
	write := r.writeFile
	first := true
	r.writeFile = func(ctx context.Context, path string, data []byte) error {
		if first && path == r.itemPath(a.itemID()) {
			first = false
			close(started)
			<-resume
		}
		return write(ctx, path, data)
	}
	done := make(chan error, 1)
	go func() {
		out, err := r.Import(t.Context(), "initial", []File{wrapped(account(1))})
		if err == nil && (len(out.Results) != 1 || out.Results[0].Status != "saved") {
			err = errors.New("initial reservation failed")
		}
		done <- err
	}()
	defer func() {
		close(resume)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("import never reached its first inventory reservation")
	}
	a.Workspace, a.UserID = "second", "another"
	if release, err := other.HoldAbsentSub2Credential(t.Context(), instance, a); release != nil || !errors.Is(err, ErrConflict) {
		t.Fatal("missed simultaneous same-mailbox import", err)
	}
	release, err := other.HoldAbsentSub2Credential(t.Context(), instance, b)
	if err != nil {
		t.Fatal("blocked unrelated identity", err)
	}
	defer release()
	second := account(2)
	creds := second["credentials"].(map[string]any)
	delete(creds, "id_token")
	creds["access_token"], creds["email"], creds["chatgpt_account_id"] = "fixture-second", a.Email, "second"
	out, err := other.Import(t.Context(), "second", []File{wrapped(second)})
	if err != nil || len(out.Results) != 1 || out.Results[0].Status != "saved" {
		t.Fatal("independent import sharing the mailbox was blocked", err, out.Results)
	}
}

func TestSub2CleanupAbsenceRequiresFinishedRemoval(t *testing.T) {
	r, p := setup(t)
	a := cleanupIdentity(1)
	i := importItem(t, r, 1)
	r.removeFile = func(context.Context, string) error { return io.ErrClosedPipe }
	if got := removeItem(t, r, i); got.Code != ErrUnavailable.Error() {
		t.Fatal("failure injection did not interrupt removal", got.Code)
	}
	other := New(filepath.Dir(filepath.Dir(r.root)), p)
	expectAbsentSub2(t, other, []Sub2CleanupIdentity{a})
	pending, err := other.Get(t.Context(), i.ID)
	if err != nil || removeItem(t, other, pending).Code != "LOCAL_REMOVED" {
		t.Fatal("could not resume local removal", err)
	}
	expectAbsentSub2(t, other, []Sub2CleanupIdentity{a}, "1")
	release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	out, err := other.Import(t.Context(), "restore", []File{wrapped(account(1))})
	if err != nil || len(out.Results) != 1 || out.Results[0].Code != "CONCURRENT_OPERATION" {
		t.Fatal("restored during live absence lease", err, out.Results)
	}
	release()
	out, err = other.Import(t.Context(), "restore", []File{wrapped(account(1))})
	if err != nil || len(out.Results) != 1 || out.Results[0].Status != "saved" {
		t.Fatal("restore did not resume", err, out.Results)
	}
	expectAbsentSub2(t, r, []Sub2CleanupIdentity{a})
}

func TestSub2CleanupAbsenceRejectsContradictions(t *testing.T) {
	for _, fault := range []string{"changed owner", "missing record", "conflicting alias", "contradictory tombstone", "unconfirmed legacy"} {
		t.Run(fault, func(t *testing.T) {
			r, _ := setup(t)
			a := cleanupIdentity(1)
			if fault == "unconfirmed legacy" {
				finish, err := r.StartLegacyUpload(t.Context(), account(1))
				if err != nil || finish(LegacyUploadSaved) != nil {
					t.Fatal("fixture legacy confirmation", err)
				}
				r.syncDirectory = func(string) error { return io.ErrClosedPipe }
			} else {
				i := importItem(t, r, 1)
				if fault != "changed owner" && removeItem(t, r, i).Code != "LOCAL_REMOVED" {
					t.Fatal("fixture removal failed")
				}
				rec, err := r.load(t.Context(), i.ID)
				if err != nil {
					t.Fatal(err)
				}
				switch fault {
				case "changed owner":
					a = cleanupIdentity(2)
					rec.Item.UserID = a.UserID
					err = r.writeRecord(t.Context(), r.itemPath(i.ID), rec)
				case "missing record":
					err = os.Remove(r.itemPath(i.ID))
				case "conflicting alias":
					key := hashParts("email", a.ClientID, a.Workspace, a.Email)
					err = r.writeRecord(t.Context(), r.aliasPath(key), alias{Schema: 1, ID: cleanupIdentity(2).itemID()})
				case "contradictory tombstone":
					rec.Item.History[len(rec.Item.History)-2].RemoteID = "9"
					err = r.writeRecord(t.Context(), r.itemPath(i.ID), rec)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if got, _ := r.AbsentSub2Credentials(t.Context(), instance, []Sub2CleanupIdentity{a}); got[a.RemoteID] {
				t.Error("contradictory evidence reported absence")
			}
			if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a); release != nil || err == nil {
				t.Error("contradictory evidence allowed final use")
			}
		})
	}
}

func TestSub2CleanupAbsenceChecksLegacyUnderIdentityLease(t *testing.T) {
	for _, outcome := range []LegacyUploadOutcome{LegacyUploadSaved, LegacyUploadRejected, LegacyUploadUnknown} {
		r, _ := setup(t)
		a, b := cleanupIdentity(1), cleanupIdentity(2)
		candidates := []Sub2CleanupIdentity{a, b}
		finish, err := r.StartLegacyUpload(t.Context(), account(1))
		if err != nil {
			t.Fatal(err)
		}
		if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a); release != nil || err == nil {
			t.Fatal("active legacy transfer ignored")
		}
		if err := finish(outcome); err != nil {
			t.Fatal(err)
		}
		if outcome == LegacyUploadUnknown {
			expectAbsentSub2(t, r, candidates, "2")
			continue
		}
		expectAbsentSub2(t, r, candidates, "1", "2")
		release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a)
		if err != nil {
			t.Fatal(err)
		}
		if f, err := r.StartLegacyUpload(t.Context(), account(1)); err == nil || f != nil {
			t.Fatal("legacy transfer acquired absence lease")
		}
		release()
	}
}

func TestSub2CleanupAbsenceRejectsUnavailableEvidence(t *testing.T) {
	r, _ := setup(t)
	a, b := cleanupIdentity(1), cleanupIdentity(2)
	b.UserID = ""
	expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b}, "1")
	expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, a})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := r.AbsentSub2Credentials(ctx, instance, []Sub2CleanupIdentity{a}); !errors.Is(err, context.Canceled) || len(got) > 0 {
		t.Fatal("canceled scan", got, err)
	}
	if release, err := r.HoldAbsentSub2Credential(ctx, instance, a); !errors.Is(err, context.Canceled) || release != nil {
		t.Fatal("canceled hold", err)
	}
	item := importItem(t, r, 2)
	if err := os.WriteFile(r.itemPath(item.ID), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := r.AbsentSub2Credentials(t.Context(), instance, []Sub2CleanupIdentity{a}); err == nil || len(got) > 0 {
		t.Fatal("damaged inventory authorized absence")
	}
	if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a); err == nil || release != nil {
		t.Fatal("damaged item authorized cleanup")
	}
}

func TestSub2CleanupAbsenceRequiresUniqueMarker(t *testing.T) {
	r, _ := setup(t)
	a, b, c := cleanupIdentity(1), cleanupIdentity(2), cleanupIdentity(3)
	a.Binding = "tosub2-stock-" + strings.Repeat("a", 64)
	expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, c}, "3")
	b.Binding = a.Binding
	expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b, c}, "3")
	a.Binding = "tosub2-stock-not-canonical"
	if _, ok := a.Normalized(); ok {
		t.Fatal("invalid stock marker accepted")
	}
}

func expectStockState(t *testing.T, r *Repository, candidate Sub2CleanupIdentity, want Sub2CredentialState) {
	t.Helper()
	peer := cleanupIdentity(90)
	got, err := r.Sub2CredentialAbsence(t.Context(), instance, []Sub2CleanupIdentity{candidate, peer})
	if err != nil || got[candidate.RemoteID] != want || got[peer.RemoteID] != Sub2CredentialAbsent {
		t.Fatalf("stock=%v want=%v unrelated=%v err=%v", got[candidate.RemoteID], want, got[peer.RemoteID], err)
	}
}

func TestSub2StockIssuerExternalRequiresExplicitPlanAndFreshOwner(t *testing.T) {
	r, p := setup(t)
	a := cleanupIdentity(1)
	a.Binding = "tosub2-stock-" + strings.Repeat("a", 64)
	for _, proof := range []*Sub2MarkerProof{nil, NewSub2MarkerProof(false)} {
		a.MarkerProof = proof
		expectStockState(t, r, a, Sub2CredentialConflict)
	}
	a.MarkerProof = NewSub2MarkerProof(true)
	if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a); err == nil || release != nil {
		t.Fatal("final check seeded a new observation")
	}
	a.Observed = &Sub2MarkerOwners{}
	a.Observed.Add(a.Binding, a.RemoteID)
	expectStockState(t, r, a, Sub2CredentialConflict)
	a.Observed = nil
	expectStockState(t, r, a, Sub2CredentialAbsent)
	if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a); err == nil || release != nil {
		t.Fatal("initial observation authorized final use")
	}
	a.Observed = &Sub2MarkerOwners{}
	expectStockState(t, r, a, Sub2CredentialConflict)
	a.Observed.Add(a.Binding, a.RemoteID)
	expectStockState(t, r, a, Sub2CredentialAbsent)
	release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a)
	if err != nil {
		t.Fatal(err)
	}
	release()
	a.Observed.Add(a.Binding, "83")
	expectStockState(t, r, a, Sub2CredentialConflict)
	if p.openCalls.Load() != 0 {
		t.Fatal("proof opened private material")
	}
}

func TestSub2StockIssuerChecksOriginalReceipt(t *testing.T) {
	r, rec, a := cleanupTombstone(t, "accepted")
	i := rec.Item
	path := r.receiptPath(i, "accepted")
	var saved receipt
	if _, err := r.readRecord(t.Context(), path, &saved); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []string{"missing", "generation", "operation", "remote", "instance", "reply", "binding", "digest", "extra", "rejected", "rebound rejection", "changed event", "intact"} {
		t.Run(fault, func(t *testing.T) {
			c := a
			c.MarkerProof = NewSub2MarkerProof(true)
			changed := saved
			switch fault {
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "generation":
				changed.MaterialVersion++
			case "operation":
				changed.Operation = "other"
			case "remote":
				changed.Update.RemoteID = "21"
			case "instance":
				changed.Instance = "https://different.example.invalid"
			case "reply":
				changed.Update.Code = "remote_accepted"
			case "binding":
				changed.Binding = "tosub2-stock-" + strings.Repeat("b", 64)
			case "digest":
				changed.Digest = hashParts("other")
			case "changed event":
				broken := rec
				broken.Item = copyItem(rec.Item)
				contradiction := broken.Item.History[len(broken.Item.History)-3]
				contradiction.Binding = "tosub2-stock-" + strings.Repeat("b", 64)
				broken.Item.History = slices.Insert(broken.Item.History, len(broken.Item.History)-2, contradiction)
				if err := r.writeRecord(t.Context(), r.itemPath(i.ID), broken); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := r.writeRecord(t.Context(), r.itemPath(i.ID), rec); err != nil {
						t.Error(err)
					}
				}()
			case "extra", "rejected", "rebound rejection":
				other := saved
				if fault == "extra" {
					other.Operation = "other"
				} else {
					other.Update = Update{State: "available", Code: "upload_rejected"}
					other.ConfirmedAt = time.Time{}
					if fault == "rebound rejection" {
						other.Binding = "tosub2-stock-" + strings.Repeat("c", 64)
					}
				}
				extra := r.receiptPath(Item{ID: i.ID, OperationID: other.Operation}, other.Update.State)
				if err := r.writeRecord(t.Context(), extra, other); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(extra)
			}
			if fault != "missing" {
				if err := r.writeRecord(t.Context(), path, changed); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "intact" {
				expectStockState(t, r, c, Sub2CredentialAbsent)
				c.Observed = &Sub2MarkerOwners{}
				c.Observed.Add(c.Binding, c.RemoteID)
				expectStockState(t, r, c, Sub2CredentialAbsent)
				return
			}
			expectStockState(t, r, c, Sub2CredentialConflict)
		})
	}
}

func TestSub2StockIssuerPinsOriginalSource(t *testing.T) {
	r, rec, a := cleanupTombstone(t, "accepted")
	other, _ := setup(t)
	for _, tc := range []struct {
		name     string
		from, to *Repository
	}{
		{"local to external", r, other},
		{"external to local", other, r},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := a
			c.MarkerProof = NewSub2MarkerProof(true)
			expectStockState(t, tc.from, c, Sub2CredentialAbsent)
			c.Observed = &Sub2MarkerOwners{}
			c.Observed.Add(c.Binding, c.RemoteID)
			expectStockState(t, tc.to, c, Sub2CredentialConflict)
			expectStockState(t, tc.from, c, Sub2CredentialAbsent)
		})
	}
	// A receipt outlives the public item and still names the stock marker.
	var receiptOnly receipt
	if _, err := r.readRecord(t.Context(), r.receiptPath(rec.Item, "accepted"), &receiptOnly); err != nil {
		t.Fatal(err)
	}
	if err := other.writeRecord(t.Context(), other.receiptPath(rec.Item, "accepted"), receiptOnly); err != nil {
		t.Fatal(err)
	}
	a.MarkerProof = NewSub2MarkerProof(true)
	expectStockState(t, other, a, Sub2CredentialConflict)
	peer := cleanupIdentity(2)
	peer.Binding, peer.MarkerProof = "tosub2-stock-"+strings.Repeat("b", 64), NewSub2MarkerProof(true)
	expectStockState(t, other, peer, Sub2CredentialAbsent)
}

func TestSub2StockIssuerNeverForgetsRawReferences(t *testing.T) {
	r, _ := setup(t)
	original := importItem(t, r, 1)
	if removeItem(t, r, original).Code != "LOCAL_REMOVED" {
		t.Fatal("fixture removal failed")
	}
	base, err := r.load(t.Context(), original.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := cleanupIdentity(2)
	c.Binding = "tosub2-stock-" + strings.Repeat("b", 64)
	for _, kind := range []string{"projection", "deleted", "upload_failed", "quarantined", "wrong owner", "missing operation", "other target", "other instance", "damaged state", "unrelated"} {
		t.Run(kind, func(t *testing.T) {
			rec := base
			rec.Item = copyItem(base.Item)
			event := Event{State: "accepted", Code: "remote_accepted", Target: "sub2api", Instance: instance,
				Binding: c.Binding, OperationID: "old-transfer", RemoteID: "88", Generation: 1}
			switch kind {
			case "projection":
				rec.Item.Binding = c.Binding
			case "deleted", "upload_failed", "quarantined":
				event.State = kind
			case "missing operation":
				event.OperationID = ""
			case "other target":
				event.Target = "cpa"
			case "other instance":
				event.Instance = "https://another.example.invalid"
			case "damaged state":
				event.State = ""
			case "unrelated":
				event.Instance, event.RemoteID = "https://another.example.invalid", c.RemoteID
				event.Binding = "tosub2-stock-" + strings.Repeat("c", 64)
			}
			if kind != "projection" {
				rec.Item.History = slices.Insert(rec.Item.History, 1, event)
			}
			if err := r.writeRecord(t.Context(), r.itemPath(original.ID), rec); err != nil {
				t.Fatal(err)
			}
			c.MarkerProof = NewSub2MarkerProof(true)
			want := Sub2CredentialConflict
			if kind == "unrelated" {
				want = Sub2CredentialAbsent
			}
			expectStockState(t, r, c, want)
		})
	}
}

func TestSub2StockIssuerReceiptOnlyControls(t *testing.T) {
	original, rec, a := cleanupTombstone(t, "accepted")
	var saved receipt
	if _, err := original.readRecord(t.Context(), original.receiptPath(rec.Item, "accepted"), &saved); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind string
		want Sub2CredentialState
	}{
		{"same ID different marker", Sub2CredentialConflict},
		{"same ID project marker", Sub2CredentialConflict},
		{"project marker unrelated ID", Sub2CredentialAbsent},
		{"project marker other instance", Sub2CredentialAbsent},
		{"same ID different instance", Sub2CredentialAbsent},
		{"same marker other target", Sub2CredentialConflict},
		{"other marker unrelated ID", Sub2CredentialAbsent},
		{"invalid metadata", Sub2CredentialUnconfirmed},
		{"missing binding", Sub2CredentialUnconfirmed},
		{"permissions", Sub2CredentialUnconfirmed},
		{"orphaned update", Sub2CredentialConflict},
		{"symlink", Sub2CredentialUnconfirmed},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			r, _ := setup(t)
			c := a
			c.MarkerProof = NewSub2MarkerProof(true)
			ev := saved
			ev.Binding = "tosub2-stock-" + strings.Repeat("b", 64)
			if strings.Contains(tc.kind, "project marker") {
				c.Binding, c.ProjectMarker = "", "tosub2-upload-v1-"+strings.Repeat("c", 64)
			}
			path := r.receiptPath(rec.Item, "accepted")
			switch tc.kind {
			case "same ID different instance", "project marker other instance":
				ev.Instance = "https://other.example.invalid"
			case "same marker other target":
				ev.Target, ev.Binding = "cpa", c.Binding
			case "other marker unrelated ID", "project marker unrelated ID":
				ev.Update.RemoteID = "72"
			case "orphaned update":
				ev.Update.RemoteID, ev.Update.Binding = "72", c.Binding
			case "missing binding":
				ev.Update.RemoteID, ev.Binding = "72", ""
			}
			if err := r.writeRecord(t.Context(), path, ev); err != nil {
				t.Fatal(err)
			}
			switch tc.kind {
			case "invalid metadata":
				if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "permissions":
				if runtime.GOOS == "windows" {
					t.Skip("private file mode is POSIX-specific")
				}
				if err := os.Chmod(path, 0400); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(original.receiptPath(rec.Item, "accepted"), path); err != nil {
					t.Skip("symlinks unavailable")
				}
			}
			if tc.want == Sub2CredentialUnconfirmed {
				peer := cleanupIdentity(90)
				got, err := r.Sub2CredentialAbsence(t.Context(), instance, []Sub2CleanupIdentity{c, peer})
				if !errors.Is(err, ErrUnavailable) || len(got) != 0 {
					t.Fatalf("unreadable receipt returned usable results %v, err=%v", got, err)
				}
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{peer}, "90")
				return
			}
			expectStockState(t, r, c, tc.want)
		})
	}
}

func TestSub2StockIssuerFailsClosedOnStorageErrors(t *testing.T) {
	r, rec, c := cleanupTombstone(t, "accepted")
	c.MarkerProof = NewSub2MarkerProof(true)
	peer := cleanupIdentity(2)
	peer.Binding, peer.MarkerProof = "tosub2-stock-"+strings.Repeat("b", 64), NewSub2MarkerProof(true)
	rows := []Sub2CleanupIdentity{c, peer}
	path := r.receiptPath(rec.Item, "accepted")
	syncDir := r.syncDirectory
	r.syncDirectory = func(dir string) error {
		if dir == filepath.Dir(path) {
			return io.ErrClosedPipe
		}
		return syncDir(dir)
	}
	if got, err := r.Sub2CredentialAbsence(t.Context(), instance, rows); !errors.Is(err, ErrUncertain) || len(got) != 0 {
		t.Fatalf("unconfirmed directory produced usable results %v, err=%v", got, err)
	}
	r.syncDirectory = syncDir
	var ev receipt
	if _, err := r.readRecord(t.Context(), path, &ev); err != nil {
		t.Fatal(err)
	}
	ev.MaterialVersion++
	if err := r.writeRecord(t.Context(), path, ev); err != nil {
		t.Fatal(err)
	}
	got, err := r.Sub2CredentialAbsence(t.Context(), instance, rows)
	if err != nil || got[c.RemoteID] != Sub2CredentialConflict || got[peer.RemoteID] != Sub2CredentialAbsent {
		t.Fatal("attributable conflict blocked a different marker", got, err)
	}
}

func TestSub2StockIssuerChecksProjectOnlyAndCleanupRestoration(t *testing.T) {
	r, _ := setup(t)
	i, c := cleanupIntentFixture(t, r)
	i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: c.RemoteID})
	i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "cleanup", CleanupConfigVersion: 1, CleanupPolicyVersion: 1})
	i = move(t, r, i, Update{State: "delete_unknown", Code: "response_lost"})
	restored, err := r.RecoverCleanupRejection(t.Context(), i, "rejected", "delete_rejected")
	if err != nil || removeItem(t, r, restored).Code != "LOCAL_REMOVED" {
		t.Fatal("failed to restore rejected cleanup", err)
	}
	c.MarkerProof = NewSub2MarkerProof(false)
	expectStockState(t, r, c, Sub2CredentialAbsent)
	c.Observed = &Sub2MarkerOwners{}
	c.Observed.Add(c.Binding, c.RemoteID)
	expectStockState(t, r, c, Sub2CredentialAbsent)
	other := i
	other.CleanupOperationID = "unrelated"
	var ack receipt
	if _, err := r.readRecord(t.Context(), r.receiptPath(i, "accepted"), &ack); err != nil {
		t.Fatal(err)
	}
	ack.CleanupOperation = other.CleanupOperationID
	if err := r.writeRecord(t.Context(), r.receiptPath(other, "accepted"), ack); err != nil {
		t.Fatal(err)
	}
	expectStockState(t, r, c, Sub2CredentialConflict)
}

func cleanupIntentFixture(t *testing.T, r *Repository) (Item, Sub2CleanupIdentity) {
	t.Helper()
	a := cleanupIdentity(1)
	a.Binding = "tosub2-stock-" + strings.Repeat("a", 64)
	old := importItem(t, r, 1)
	i, err := r.ClaimSelected(t.Context(), "sub2api", instance, 1, 1, "sub2owner", Selection{ID: old.ID, Revision: old.Revision})
	if err != nil {
		t.Fatal(err)
	}
	return move(t, r, i, Update{State: "dispatching", Code: "upload_intent", Binding: a.Binding, Digest: hashParts("fixture")}), a
}

func cleanupTombstone(t *testing.T, state string) (*Repository, record, Sub2CleanupIdentity) {
	t.Helper()
	r, _ := setup(t)
	i, a := cleanupIntentFixture(t, r)
	if state == "quarantined" {
		i = move(t, r, i, Update{State: "quarantined", Code: "identity_conflict"})
	} else {
		i = move(t, r, i, Update{State: "upload_unknown", Code: "response_lost"})
		if state != "upload_unknown" {
			i = move(t, r, i, Update{State: "accepted", Code: "remote_binding_confirmed", RemoteID: "1"})
			switch state {
			case "verified", "quota_pending":
				i = move(t, r, i, Update{State: state, Code: "remote_" + state})
			case "delete_unknown":
				i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "cleanup", CleanupConfigVersion: 1, CleanupPolicyVersion: 1})
				i = move(t, r, i, Update{State: "delete_unknown", Code: "response_lost"})
			}
		}
	}
	if i.State != state || removeItem(t, r, i).Code != "LOCAL_REMOVED" {
		t.Fatal("invalid fixture state", i.State)
	}
	rec, err := r.load(t.Context(), i.ID)
	if err != nil {
		t.Fatal(err)
	}
	return r, rec, a
}

func TestSub2CleanupAbsenceRequiresExactDispatch(t *testing.T) {
	for _, state := range []string{"accepted", "quota_pending", "verified"} {
		t.Run(state, func(t *testing.T) {
			r, rec, a := cleanupTombstone(t, state)
			rows := []Sub2CleanupIdentity{a, cleanupIdentity(2)}
			expectAbsentSub2(t, r, rows, "1", "2")
			n := slices.IndexFunc(rec.Item.History, func(e Event) bool { return e.State == "dispatching" })
			if n < 1 || n+2 >= len(rec.Item.History) || rec.Item.History[n+2].Code != "remote_binding_confirmed" {
				t.Fatal("missing fixture intent or reply")
			}
			for _, fault := range []string{"missing claim", "missing dispatch", "duplicate dispatch", "late dispatch", "wrong operation",
				"wrong target", "wrong instance", "wrong generation", "wrong remote", "wrong binding", "wrong digest", "wrong policy",
				"wrong configuration", "wrong intent", "mismatched unknown", "wrong response", "missing acceptance"} {
				t.Run(fault, func(t *testing.T) {
					broken := rec
					h := slices.Clone(rec.Item.History)
					switch fault {
					case "missing claim":
						h = slices.Delete(h, n-1, n)
					case "missing dispatch":
						h = slices.Delete(h, n, n+1)
					case "duplicate dispatch":
						h = slices.Insert(h, n, h[n])
					case "late dispatch":
						h[n], h[n+2] = h[n+2], h[n]
					case "wrong operation":
						h[n].OperationID = "different"
					case "wrong target":
						h[n].Target = "cpa"
					case "wrong instance":
						h[n].Instance = "https://other.example.invalid"
					case "wrong generation":
						h[n].Generation++
					case "wrong remote":
						h[n].RemoteID = "9"
					case "wrong binding":
						h[n].Binding = "tosub2-stock-" + strings.Repeat("b", 64)
					case "wrong digest":
						h[n].Digest = hashParts("another")
					case "wrong policy":
						h[n].PolicyVersion++
					case "wrong configuration":
						h[n].ConfigVersion++
					case "wrong intent":
						h[n].Code = "other"
					case "mismatched unknown":
						h[n+1].Generation++
					case "wrong response":
						h[n+2].Code = "delete_rejected"
					case "missing acceptance":
						h = slices.Delete(h, n+2, n+3)
					}
					broken.Item.History = h
					if err := r.writeRecord(t.Context(), r.itemPath(rec.Item.ID), broken); err != nil {
						t.Fatal(err)
					}
					expectAbsentSub2(t, r, rows, "2")
				})
			}
			if err := r.writeRecord(t.Context(), r.itemPath(rec.Item.ID), rec); err != nil {
				t.Fatal(err)
			}
			expectAbsentSub2(t, r, rows, "1", "2")
		})
	}
}

func TestSub2CleanupAbsenceChecksHistoricalDispatch(t *testing.T) {
	r, rec, a := cleanupTombstone(t, "accepted")
	batch, err := r.Import(t.Context(), "next", []File{replacementFile(1, "next")})
	if err != nil || batch.Status != "complete" {
		t.Fatal("replacement failed", err)
	}
	i, err := r.Get(t.Context(), rec.Item.ID)
	if err != nil || i.OperationID != "" || removeItem(t, r, i).Code != "LOCAL_REMOVED" {
		t.Fatal("replacement removal failed", err)
	}
	rec, err = r.load(t.Context(), i.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := slices.IndexFunc(rec.Item.History, func(e Event) bool { return e.State == "dispatching" })
	if n < 1 {
		t.Fatal("missing old intent")
	}
	for _, fault := range []string{"missing", "duplicate", "legacy", "intact"} {
		t.Run(fault, func(t *testing.T) {
			current := rec
			h := slices.Clone(rec.Item.History)
			switch fault {
			case "missing":
				h = slices.Delete(h, n, n+1)
			case "duplicate":
				other := h[n]
				other.Instance = "https://other.example.invalid"
				h = slices.Insert(h, n+3, other)
			case "legacy":
				h[n].Code = "intent"
			}
			current.Item.History = h
			if err := r.writeRecord(t.Context(), r.itemPath(i.ID), current); err != nil {
				t.Fatal(err)
			}
			if fault == "legacy" || fault == "intact" {
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{a}, "1")
			} else {
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{a})
			}
		})
	}
}

func TestSub2CleanupAbsenceRejectsTruncatedProjection(t *testing.T) {
	for _, state := range []string{"dispatching", "upload_unknown", "deleting", "delete_unknown", "quarantined", "accepted", "verified", "quota_pending"} {
		t.Run(state, func(t *testing.T) {
			from := state
			switch state {
			case "dispatching":
				from = "upload_unknown"
			case "deleting":
				from = "delete_unknown"
			}
			r, rec, a := cleanupTombstone(t, from)
			a.Binding = ""
			rec.Item.History = rec.Item.History[len(rec.Item.History)-2:]
			// A live dispatch cannot legitimately be removed. An interrupted
			// or contradictory projection must also fence the affected row.
			rec.Item.State, rec.Item.History[0].State, rec.Item.History[1].State = state, state, state
			if err := r.writeRecord(t.Context(), r.itemPath(rec.Item.ID), rec); err != nil {
				t.Fatal(err)
			}
			reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
			b, c, d := cleanupIdentity(2), cleanupIdentity(3), cleanupIdentity(4)
			c.Email, d.UserID = a.Email, a.UserID
			expectAbsentSub2(t, reader, []Sub2CleanupIdentity{a, b, c, d}, "2")
			if rec.Item.RemoteID != "" {
				b.RemoteID = a.RemoteID
				expectAbsentSub2(t, reader, []Sub2CleanupIdentity{b})
			}
			if release, err := reader.HoldAbsentSub2Credential(t.Context(), instance, a); err == nil || release != nil {
				t.Fatal("truncated journal allowed final use")
			}
			if got, err := reader.AbsentSub2Credentials(t.Context(), "https://other.example.invalid", []Sub2CleanupIdentity{a}); err != nil || !got["1"] {
				t.Fatal("unrelated target blocked", err)
			}
		})
	}
}

func TestSub2CleanupAbsenceChecksRemovedOwnership(t *testing.T) {
	for _, outcome := range []string{"upload_unknown", "delete_unknown", "accepted", "deleted", "rejected", "delete_rejected",
		"historical unknown", "quarantined conflict", "quarantined rejection", "missing delete intent"} {
		t.Run(outcome, func(t *testing.T) {
			r, p := setup(t)
			i, a := cleanupIntentFixture(t, r)
			b, c, d := cleanupIdentity(2), cleanupIdentity(3), cleanupIdentity(4)
			switch outcome {
			case "upload_unknown", "historical unknown":
				i = move(t, r, i, Update{State: "upload_unknown", Code: "response_lost"})
			case "rejected":
				i = move(t, r, i, Update{State: "available", Code: "upload_rejected"})
			case "quarantined conflict":
				i = move(t, r, i, Update{State: "quarantined", Code: "identity_conflict"})
			case "quarantined rejection":
				i = move(t, r, i, Update{State: "quarantined", Code: "upload_rejected"})
			default:
				i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "1"})
				if outcome != "accepted" {
					i = move(t, r, i, Update{State: "deleting", Code: "delete_intent", CleanupOperationID: "cleanup", CleanupConfigVersion: 1, CleanupPolicyVersion: 1})
					if outcome == "deleted" {
						i = move(t, r, i, Update{State: "deleted", Code: "cleanup_accepted"})
					} else if outcome == "delete_rejected" {
						i = move(t, r, i, Update{State: "accepted", Code: "delete_rejected"})
					} else {
						i = move(t, r, i, Update{State: "delete_unknown", Code: "response_lost"})
					}
				}
			}
			if removeItem(t, r, i).Code != "LOCAL_REMOVED" {
				t.Fatal("removal failed")
			}
			if outcome == "missing delete intent" {
				rec, err := r.load(t.Context(), i.ID)
				if err != nil {
					t.Fatal(err)
				}
				for n, event := range rec.Item.History {
					if event.State == "deleting" {
						rec.Item.History = append(rec.Item.History[:n], rec.Item.History[n+1:]...)
						break
					}
				}
				if err := r.writeRecord(t.Context(), r.itemPath(i.ID), rec); err != nil {
					t.Fatal(err)
				}
			}
			if outcome == "historical unknown" {
				batch, err := r.Import(t.Context(), "new", []File{replacementFile(1, "next")})
				if err != nil || batch.Status != "complete" {
					t.Fatal("replacement failed", err)
				}
				n, err := r.Get(t.Context(), i.ID)
				if err != nil || removeItem(t, r, n).Code != "LOCAL_REMOVED" {
					t.Fatal("replacement removal failed", err)
				}
			}
			r = New(filepath.Dir(filepath.Dir(r.root)), p)
			c.Email = a.Email
			d.UserID = a.UserID
			if outcome == "deleted" || outcome == "rejected" || strings.HasPrefix(outcome, "quarantined") {
				// An unmarked live row can be independent of this history.
				// A rejected or deleted upload cannot explain its live marker.
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{a})
				a.Binding = ""
			}
			switch outcome {
			case "upload_unknown", "historical unknown", "delete_unknown", "quarantined conflict", "missing delete intent":
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b, c, d}, "2")
				unmarked := a
				unmarked.Binding = ""
				if got, err := r.AbsentSub2Credentials(t.Context(), "https://other.example.invalid", []Sub2CleanupIdentity{unmarked}); err != nil || !got["1"] {
					t.Fatal("other target inherited pending operation", err, got)
				}
			default:
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b, c, d}, "1", "2", "3", "4")
			}
			if outcome == "accepted" || outcome == "upload_unknown" || outcome == "historical unknown" || outcome == "delete_unknown" {
				b.Binding = a.Binding
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{b})
			}
			if outcome == "accepted" || outcome == "delete_unknown" {
				b.RemoteID, b.Binding = "1", ""
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{b})
			}
		})
	}
}

func TestSub2CleanupAbsenceOrphanedLocalMaterial(t *testing.T) {
	for _, area := range []string{"materials", "refreshes", "empty tombstone", "material behind tombstone"} {
		t.Run(area, func(t *testing.T) {
			r, protector := setup(t)
			item := importItem(t, r, 1)
			a, b := cleanupIdentity(1), cleanupIdentity(2)
			a.Email = "renamed@example.test"
			if area != "materials" && removeItem(t, r, item).Code != "LOCAL_REMOVED" {
				t.Fatal("failed to remove fixture")
			}
			if area == "refreshes" || area == "materials" {
				if err := os.Remove(r.itemPath(item.ID)); err != nil {
					t.Fatal(err)
				}
			}
			if area == "refreshes" || area == "material behind tombstone" {
				path := r.materialPath(item.ID, 1)
				if area == "refreshes" {
					path = filepath.Join(r.root, "refreshes", item.ID, "orphan.json")
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			opens := protector.openCalls.Load()
			if area == "empty tombstone" {
				expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b}, "1", "2")
			} else {
				if area == "material behind tombstone" {
					// A readable tombstone still identifies the affected mailbox.
					expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b}, "2")
				} else if got, err := r.AbsentSub2Credentials(t.Context(), instance, []Sub2CleanupIdentity{a, b}); !errors.Is(err, ErrUnavailable) || len(got) != 0 {
					t.Fatal("unowned material cannot rule out either mailbox", got, err)
				}
				if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, a); release != nil || err == nil {
					t.Fatal("orphaned material permitted delete")
				}
			}
			if protector.openCalls.Load() != opens {
				t.Fatal("opened private material")
			}
		})
	}
}

func TestSub2CleanupAbsenceChecksStockMarkerAcrossGroups(t *testing.T) {
	r, _ := setup(t)
	i, a := cleanupIntentFixture(t, r)
	i = move(t, r, i, Update{State: "accepted", Code: "remote_accepted", RemoteID: "1"})
	if removeItem(t, r, i).Code != "LOCAL_REMOVED" {
		t.Fatal("removal failed")
	}
	b := cleanupIdentity(2)
	a.Observed = &Sub2MarkerOwners{}
	a.Observed.Add(a.Binding, "1")
	expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b}, "1", "2")
	a.Observed.Add(a.Binding, "83")
	expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b}, "2")
	a.Observed = &Sub2MarkerOwners{}
	a.Observed.Add(a.Binding, "83")
	a.Binding = ""
	expectAbsentSub2(t, r, []Sub2CleanupIdentity{a, b}, "2")
}

func TestSub2CleanupAbsenceUnindexedOwnerAcrossWorkspaces(t *testing.T) {
	for _, area := range []string{"materials", "refreshes"} {
		t.Run(area, func(t *testing.T) {
			r, protector := setup(t)
			item := importItem(t, r, 1)
			local, other := cleanupIdentity(1), cleanupIdentity(2)
			local.Workspace = "other-workspace"
			path := r.itemPath(item.ID)
			original := filepath.Join(t.TempDir(), "saved-item.json")
			if area == "refreshes" {
				if err := os.Rename(filepath.Join(r.root, "materials"), filepath.Join(r.root, area)); err != nil {
					t.Fatal(err)
				}
			}
			opens := protector.openCalls.Load()
			expectAbsentSub2(t, r, []Sub2CleanupIdentity{local, other}, "2")
			if err := os.Rename(path, original); err != nil {
				t.Fatal(err)
			}
			got, err := r.AbsentSub2Credentials(t.Context(), instance, []Sub2CleanupIdentity{local, other})
			if len(got) != 0 || !errors.Is(err, ErrUnavailable) {
				t.Errorf("cannot attribute an orphan by mailbox across workspaces: got %v err %v", got, err)
			}
			if release, err := r.HoldAbsentSub2Credential(t.Context(), instance, local); release != nil || !errors.Is(err, ErrUnavailable) {
				if release != nil {
					release()
				}
				t.Errorf("unindexed credential authorized cleanup: %v", err)
			}
			if err := os.Rename(original, path); err != nil {
				t.Fatal(err)
			}
			expectAbsentSub2(t, r, []Sub2CleanupIdentity{local, other}, "2")
			release, err := r.HoldAbsentSub2Credential(t.Context(), instance, other)
			if err != nil {
				t.Fatal("restored index did not unblock unrelated absence", err)
			}
			release()
			if protector.openCalls.Load() != opens {
				t.Fatal("ownership check opened private material")
			}
		})
	}
}
