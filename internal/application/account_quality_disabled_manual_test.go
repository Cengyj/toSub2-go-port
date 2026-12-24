package application

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

func TestManualPelicanWhenAutomaticChecksOff(t *testing.T) {
	for _, method := range []string{jobs.AuthorizationMethodChatGPT, jobs.AuthorizationMethodBPS} {
		t.Run(method, func(t *testing.T) {
			f, c := newQualityControllerFixture(t, method)
			c.StartManualProbes(t.Context())
			t.Cleanup(func() { _ = c.CloseManualProbes(context.Background()) })
			id := f.job.ID
			var calls atomic.Int32
			c.transportFactory = func(string) (protocol.Doer, func(), error) {
				return qualityDoer(func(_ context.Context, r transport.Request) (*transport.Response, error) {
					calls.Add(1)
					return manualResponse(r, manualDrawing), nil
				}), func() {}, nil
			}
			const request = "pelican-disabled-01"
			before, err := c.Service.Settings()
			if err != nil || before.Enabled || before.Model != "" {
				t.Fatal("unexpected defaults", err)
			}
			var invalid *modelprobe.Error
			if _, err := c.StartManualProbe(t.Context(), id, request, modelprobe.PelicanTask); !errors.As(err, &invalid) || invalid.Code != "invalid_options" || calls.Load() != 0 || c.Activity() != 0 {
				t.Fatal("empty model was not rejected before admission", err)
			}
			selected := &accountquality.RunOptions{Model: "synthetic-selected", ReasoningEffort: "low"}
			if _, err := c.StartManualProbeWithAuthorization(t.Context(), id, request, modelprobe.PelicanTask, selected, "stale"); !errors.Is(err, accountquality.ErrSuperseded) || calls.Load() != 0 {
				t.Fatal("wrong authorization was accepted", err)
			}
			started, err := c.StartManualProbeWithOptions(t.Context(), id, request, modelprobe.PelicanTask, selected)
			if err != nil || started.Model != selected.Model || started.State != "running" {
				t.Fatal("one-off selection did not start", err)
			}
			waitCredentialManual(t, c)
			record, err := c.StartManualProbeWithOptions(t.Context(), id, request, modelprobe.PelicanTask, selected)
			if err != nil || record.State != "success" || record.SVG != manualDrawing || record.NextAllowedAt == nil || calls.Load() != 1 {
				t.Fatal("missing or repeated drawing", record.State, calls.Load(), err)
			}
			var cooldown *accountquality.GateError
			if _, err := c.StartManualProbeWithOptions(t.Context(), id, "pelican-disabled-02", modelprobe.PelicanTask, selected); !errors.As(err, &cooldown) || cooldown.Code != "cooldown" || calls.Load() != 1 {
				t.Fatal("cooldown not retained", err)
			}
			rows, _, err := c.SnapshotsChecked([]string{id})
			if err != nil || !rows[id].CanCheck || rows[id].LastResult != nil || rows[id].NextAllowedAt != nil || len(rows[id].ProbeHistory) != 1 || rows[id].ProbeHistory[0].Kind != "pelican" {
				t.Fatal("visual sample changed candy eligibility or lost history", err)
			}
			if got, err := c.Service.Settings(); err != nil || got != before || c.Status().Enabled {
				t.Fatal("manual request changed automatic policy", err)
			}
		})
	}
}

func TestCredentialQualityManualWhenAutomaticChecksOff(t *testing.T) {
	f := newCredentialQualityFixture(t)
	enableQualityFixture(t, f.c, func(s *accountquality.Settings) { s.Enabled = false })
	item := f.importGrant(t, "sub2api", "disabled-workspace", "synthetic-disabled", "disabled-credential", time.Now().Add(time.Hour))
	id, revision := CredentialSubjectID(item.ID), inventory.QueryRevision(item)
	if _, err := f.c.Service.Refresh(t.Context(), []string{id}, false); !errors.Is(err, accountquality.ErrSuperseded) {
		t.Fatal("credential score did not require revision", err)
	}
	score := f.score(t, item)
	if score.LastAttempt.Status != "success" || score.LastResult.Model != "synthetic-model" || score.Stale {
		t.Fatal("manual credential score missing")
	}
	f.respond(func(_ context.Context, request transport.Request) (*transport.Response, error) {
		return manualResponse(request, manualAnimation), nil
	})
	const request = "credential-disabled-01"
	if _, err := f.c.StartManualProbe(t.Context(), id, request, modelprobe.PelicanTask); !errors.Is(err, accountquality.ErrSuperseded) {
		t.Fatal("credential drawing did not require revision", err)
	}
	if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, request, modelprobe.PelicanTask, nil, revision); err != nil {
		t.Fatal(err)
	}
	waitCredentialManual(t, f.c)
	row, err := f.c.ManualProbeChecked(id)
	if err != nil || row.State != "success" || row.HTML != manualAnimation || row.AuthorizationRevision != revision || f.calls.Load() != 2 || f.c.Status().Enabled || len(f.manager.List()) != 0 {
		t.Fatal("wrong credential sample, policy, or request count", row.State, f.calls.Load(), err)
	}
	enableQualityFixture(t, f.c, func(s *accountquality.Settings) { s.Enabled, s.Model = false, "" })
	replay, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, request, modelprobe.PelicanTask, nil, revision)
	if err != nil || replay.Model != "synthetic-model" || replay.State != "success" || f.calls.Load() != 2 {
		t.Fatal("clearing the default hid or repeated the original sample", err)
	}
	var invalid *modelprobe.Error
	if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "credential-disabled-02", modelprobe.PelicanTask, nil, revision); !errors.As(err, &invalid) || invalid.Code != "invalid_options" || f.calls.Load() != 2 {
		t.Fatal("cleared model reused for another request", err)
	}
}
