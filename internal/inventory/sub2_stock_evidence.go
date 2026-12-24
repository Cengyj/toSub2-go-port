package inventory

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Only the active ownership projection can nominate an issuer. A historical
// reference or an independent receipt can veto it, never create another one.
type sub2StockEvidence struct {
	item     *Item
	use      Event
	accepted bool
	conflict bool
}

func (s *sub2StockEvidence) check(c Sub2CleanupIdentity) bool {
	if s.conflict {
		return false
	}
	if c.ProjectMarker != "" {
		// The account ledger will verify the project issuer. The stock
		// ledger can veto a contradictory binding for this same remote ID.
		return s.item == nil
	}
	if s.item == nil {
		return c.CheckIssuer("", "", "")
	}
	return s.accepted && c.CheckIssuer("stock", s.item.ID, s.use.OperationID)
}

func (s *sub2StockEvidence) reference(item *Item, event Event) {
	if s.item != item || event.State == "deleted" || event.State == "upload_failed" {
		s.conflict = true
		return
	}
	// A create need not have a remote ID until the acknowledgement.
	if event.RemoteID == "" && (event.State == "dispatching" || event.State == "upload_unknown" || event.State == "quarantined") {
		event.RemoteID = s.use.RemoteID
	}
	if !sameUploadIdentity(s.use, event) {
		s.conflict = true
	}
}

// A negative cleanup response can leave its own receipt without superseding
// the upload. It must be the exact rejection restoring this delivery.
func (s *sub2StockEvidence) restored(ev receipt) bool {
	h := s.item.History
	for n, e := range h {
		if n == 0 || e.State != "deleting" || e.CleanupOperationID != ev.CleanupOperation {
			continue
		}
		if !sameUploadIdentity(s.use, e) || !matchesReceiptEvent(s.item.ID, e, ev) || !validReceiptUpdate(e, ev.Update) {
			return false
		}
		for _, next := range h[n+1:] {
			if next.State == "delete_unknown" && sameIntentIdentity(e, next) {
				continue
			}
			return restoredCleanup(e, h[n-1], next) && next.State == ev.Update.State && next.Code == ev.Update.Code
		}
	}
	return false
}

func (s *sub2StockEvidence) receipt(ev receipt) bool {
	if s.item == nil || s.item.ID != ev.ID || s.use.OperationID != ev.Operation {
		return false
	}
	if ev.CleanupOperation != "" {
		return ev.ConfirmedAt.IsZero() && s.restored(ev)
	}
	if s.accepted || !matchesReceiptEvent(s.item.ID, s.use, ev) || !validReceiptUpdate(s.use, ev.Update) {
		return false
	}
	original, ok := checkpointHealth(s.item.History, s.use, Update{})
	if !ok || ev.Update.State != "accepted" || ev.Update.Code != original.Code || ev.Update.RemoteID != original.RemoteID ||
		!ev.ConfirmedAt.IsZero() && !ev.ConfirmedAt.Equal(original.UploadedAt) {
		return false
	}
	s.accepted = true
	return true
}

// Receipts have no marker index. Inspect their public envelopes in bounded
// batches only for candidates still eligible after every other local check.
// A receipt can be durable even if the corresponding item never changed.
func (r *Repository) verifySub2Stock(ctx context.Context, instance string, rows []*record, stock map[string]*sub2StockEvidence, byMarker map[string]string) error {
	type attempt struct{ item, operation string }
	byAttempt := make(map[attempt]*sub2StockEvidence)
	for _, s := range stock {
		if s.item != nil {
			byAttempt[attempt{s.item.ID, s.use.OperationID}] = s
		}
	}
	// A conflicting outcome for the original operation must not disappear
	// just because that outcome changed the marker it purports to settle.
	lookup := func(owner, operation, marker string) *sub2StockEvidence {
		s := stock[marker]
		if t := byAttempt[attempt{owner, operation}]; t != nil && t != s {
			t.conflict = true
		}
		return s
	}
	byID := make(map[string]*sub2StockEvidence, len(stock))
	for marker, s := range stock {
		byID[byMarker[marker]] = s
	}
	checkRemote := func(target, origin, id string, ev *sub2StockEvidence) *sub2StockEvidence {
		if target != "sub2api" || origin != instance {
			return nil
		}
		current := byID[id]
		if current != nil && current != ev {
			current.conflict = true
		}
		return current
	}
	for _, rec := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		i := &rec.Item
		if i.Binding != "" {
			s := lookup(i.ID, i.OperationID, i.Binding)
			checkRemote(i.Target, i.Instance, i.RemoteID, s)
			if s != nil {
				s.reference(i, i.event(i.RemovedAt, i.State, i.Code))
			}
		}
		for n := range i.History {
			e := &i.History[n]
			if e.Binding == "" { // claims precede assignment of a binding
				continue
			}
			s := lookup(i.ID, e.OperationID, e.Binding)
			checkRemote(e.Target, e.Instance, e.RemoteID, s)
			if s != nil {
				s.reference(i, *e)
			}
		}
	}
	root := filepath.Join(r.root, "receipts")
	var buf []byte
	return visitStockFiles(ctx, root, true, func(owner string) error {
		dir := filepath.Join(root, owner)
		sync := false
		err := visitStockFiles(ctx, dir, false, func(name string) error {
			var ev receipt
			if _, err := r.readBufferedRecord(ctx, filepath.Join(dir, name), &ev, &buf); err != nil {
				return err
			}
			s := lookup(owner, ev.Operation, ev.Binding)
			if t := stock[ev.Update.Binding]; t != nil {
				t.conflict = true // an update cannot replace its intent binding
			}
			remote := checkRemote(ev.Target, ev.Instance, ev.Update.RemoteID, s)
			// A known operation or remote ID localizes a contradiction.
			// With neither, a damaged binding can conceal any issuer.
			if (ev.Binding == "" || !validReference(ev.Binding)) && remote == nil && byAttempt[attempt{owner, ev.Operation}] == nil {
				return ErrUnavailable
			}
			if s == nil || s.conflict {
				return nil
			}
			if owner != ev.ID || name != hashParts(ev.Operation, ev.Update.State, ev.CleanupOperation)+".json" || !s.receipt(ev) {
				s.conflict = true
			} else {
				sync = true
			}
			return nil
		})
		if err == nil && sync && r.syncDirectory(dir) != nil {
			return ErrUncertain
		}
		return err
	})
}

func visitStockFiles(ctx context.Context, dir string, owners bool, visit func(string) error) error {
	present, err := checkPathComponent(dir, true)
	if err != nil || !present {
		if owners && err == nil {
			return nil
		}
		return ErrUnavailable
	}
	f, err := os.Open(dir)
	if err != nil {
		return ErrUnavailable
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(128)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if !owners && strings.HasPrefix(name, ".private-") && strings.HasSuffix(name, ".tmp") {
				continue
			}
			if owners && (!entry.IsDir() || !validID(name)) || !owners && (entry.IsDir() || !strings.HasSuffix(name, ".json")) {
				return ErrUnavailable
			}
			if err := visit(name); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return ErrUnavailable
		}
	}
}
