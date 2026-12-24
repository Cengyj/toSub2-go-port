package inventory

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"testing"

	"tosub2-go-port/internal/protocol"
)

func TestReadRecoveredRotationBindsOriginalDeferredSave(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	entry := account(6398)
	item := importSubscriptionFixture(t, r, "rotation-proof-import", entry)
	claim := take(t, r, "rotation-proof")
	// Fail just the first item publication after the refresh. The next
	// durable publication records the pending local projection.
	pending, err := r.Refresh(ctx, item.ID, claim.OperationID, func(Item) (protocol.TokenSet, error) {
		write := r.writeFile
		r.writeFile = func(ctx context.Context, path string, data []byte) error {
			if path == r.itemPath(item.ID) {
				r.writeFile = write
				return io.ErrShortWrite
			}
			return write(ctx, path, data)
		}
		return rotationMetadataTokens(entry["credentials"].(map[string]any), "pro", nil, false), nil
	})
	if err == nil || pending.State != "refresh_save_pending" {
		t.Fatal("fixture did not reach a pending rotation", pending.State, err)
	}
	reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	read := func(op string) (Event, error) { return reader.ReadRecoveredRotation(ctx, item.ID, op) }
	if _, err := read(claim.OperationID); !errors.Is(err, ErrNotFound) {
		t.Fatal("pending projection treated as committed", err)
	}
	result, err := r.RecoverRotation(ctx, item.ID, claim.OperationID)
	if err != nil || result.Code != "ROTATION_CONFIRMED" {
		t.Fatal("fixture local recovery failed", err)
	}
	if _, err := read(claim.OperationID); !errors.Is(err, ErrNotFound) {
		t.Fatal("confirmed generation released a still-owned claim", err)
	}
	move(t, r, result, Update{State: "available", Code: "rotation_recovered"})
	sync := reader.syncDirectory
	reader.syncDirectory = func(string) error { return io.ErrShortWrite }
	if _, err := read(claim.OperationID); !errors.Is(err, ErrUncertain) {
		t.Fatal("unconfirmed directory accepted", err)
	}
	reader.syncDirectory = sync
	if _, err := read("other-claim"); !errors.Is(err, ErrNotFound) {
		t.Fatal("borrowed another operation's recovery", err)
	}
	newer := take(t, r, "next-claim")
	if got, err := read(claim.OperationID); err != nil || got != result.History[len(result.History)-1] || newer.OperationID == got.OperationID {
		t.Fatal("a later attempt displaced the original proof", err)
	}
	original, err := r.load(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	n := len(result.History) - 1
	for _, name := range []string{"changed-generation", "changed-connection", "changed-policy", "different-operation", "missing-intent", "missing-return", "different-return", "duplicate", "sent"} {
		t.Run(name, func(t *testing.T) {
			rec := original
			history := slices.Clone(original.Item.History)
			switch name {
			case "changed-generation":
				history[n].Generation++
			case "changed-connection":
				history[n].ConfigVersion++
			case "changed-policy":
				history[n].PolicyVersion++
			case "different-operation":
				history[n].OperationID = "other-claim"
			case "missing-intent":
				history = slices.Delete(history, n-2, n-1)
			case "missing-return":
				history = slices.Delete(history, n+1, n+2)
			case "different-return":
				history[n+1].OperationID = "other-claim"
			case "duplicate":
				history = append(history, history[n])
			case "sent":
				sent := history[n]
				sent.State, sent.Code = "dispatching", "upload_intent"
				history = append(history, sent)
			}
			rec.Item.History = history
			if err := r.writeRecord(ctx, r.itemPath(item.ID), rec); err != nil {
				t.Fatal(err)
			}
			if _, err := read(claim.OperationID); err == nil {
				t.Fatal("conflicting rotation proof accepted")
			}
		})
	}
}
