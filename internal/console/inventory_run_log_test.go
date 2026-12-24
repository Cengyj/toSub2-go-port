package console

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"tosub2-go-port/internal/replenish"
)

func TestInventoryRunLogSeparatesCandidateSkipsAndSavedResults(t *testing.T) {
	var output bytes.Buffer
	s := &Server{logger: slog.New(slog.NewJSONHandler(&output, nil))}
	candidates := 2
	s.logInventoryRun(replenish.Run{
		OperationID: "synthetic-policy-run", Target: "cpa", Action: "execute", Code: "saved_waiting_quota_reading",
		Dispatched: 1, Accepted: 1, LocalCandidates: &candidates,
		CandidateSkips: []replenish.UploadResult{{ID: "synthetic-skipped-a", Outcome: "not_sent", Code: "remote_exists"}},
		PolicySnapshot: &replenish.RunPolicy{PreUploadReview: replenish.PreUploadReview{Enabled: true, Count: 2, IntervalSeconds: 10}},
	})
	var record struct {
		Dispatched      int `json:"dispatched"`
		Accepted        int `json:"accepted"`
		LocalCandidates int `json:"local_candidates"`
		CandidateSkips  []struct {
			ID, Outcome, Code string
		} `json:"candidate_skips"`
		Policy struct {
			PreUploadReview struct {
				Enabled         bool `json:"enabled"`
				Count           int  `json:"count"`
				IntervalSeconds int  `json:"interval_seconds"`
			} `json:"pre_upload_review"`
		} `json:"policy"`
	}
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record.Dispatched != 1 || record.Accepted != 1 || record.LocalCandidates != 2 || len(record.CandidateSkips) != 1 ||
		record.CandidateSkips[0].ID != "synthetic-skipped-a" || record.CandidateSkips[0].Code != "remote_exists" || record.CandidateSkips[0].Outcome != "not_sent" ||
		!record.Policy.PreUploadReview.Enabled || record.Policy.PreUploadReview.Count != 2 || record.Policy.PreUploadReview.IntervalSeconds != 10 {
		t.Fatalf("log lost candidate eligibility or per-upload review: %s", output.Bytes())
	}
}
