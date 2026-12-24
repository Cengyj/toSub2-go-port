package console

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func TestRunCommitHTTPReceipt(t *testing.T) {
	for _, tc := range []struct {
		err           error
		code, outcome string
		uncertain     bool
	}{
		{replenish.ErrWrite, "write_failed", "not_accepted", false},
		{errors.Join(replenish.ErrStorage, privatefile.ErrDurabilityUncertain), "commit_unconfirmed", "", true},
		{replenish.ErrRunIndex, "run_index_unconfirmed", "accepted", true},
	} {
		rec := httptest.NewRecorder()
		inventoryError(rec, tc.err)
		var receipt struct {
			Code, Outcome string
			Uncertain     bool
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil || rec.Code != 503 || receipt.Code != tc.code || receipt.Outcome != tc.outcome || receipt.Uncertain != tc.uncertain {
			t.Fatal(rec.Code, receipt, err)
		}
	}
}
