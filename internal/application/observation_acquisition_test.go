package application

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

// A second writer can finish after selection but before the process obtains
// the account lock. Changing only the fixture file timestamp changes exactly
// one input to the existing public observation revision.
func TestObservationAcquisitionRejectsChangedVersionBeforeDispatch(t *testing.T) {
	for _, operation := range []string{"models", "manual", "usage"} {
		t.Run(operation, func(t *testing.T) {
			f, quality := newQualityControllerFixture(t)
			id := f.job.ID
			initial, ok, err := quality.subjects.Lookup(id)
			if err != nil || !ok || !initial.CanQuery {
				t.Fatal("fixture must start eligible", err)
			}
			var locks, releases, calls atomic.Int32
			f.manager.SetAccountOperationLease(func(string) (func() error, error) {
				if locks.Add(1) == 1 {
					stamp := time.Unix(1800000000, 100)
					if err := os.Chtimes(f.path, stamp, stamp); err != nil {
						return nil, err
					}
				}
				return func() error { releases.Add(1); return nil }, nil
			})
			factory := func(string) (protocol.Doer, func(), error) {
				return qualityDoer(func(_ context.Context, r transport.Request) (*transport.Response, error) {
					calls.Add(1)
					if operation == "manual" && locks.Load() == 1 {
						return manualResponse(r, manualDrawing), nil
					}
					return qualityModelResponse(), nil
				}), func() {}, nil
			}
			quality.transportFactory = factory
			switch operation {
			case "models":
				_, err = quality.AccountModelsWithAuthorization(t.Context(), id, initial.Revision)
				var problem *protocol.AccountModelsError
				if !errors.As(err, &problem) || problem.Code != "superseded" {
					t.Error("catalogue accepted a replacement")
				}
			case "manual":
				quality.StartManualProbes(t.Context())
				t.Cleanup(func() { _ = quality.CloseManualProbes(context.Background()) })
				options := &accountquality.RunOptions{Model: "synthetic-opt", ReasoningEffort: "low"}
				_, err = quality.StartManualProbeWithAuthorization(t.Context(), id, "test-revision-bound", modelprobe.PelicanTask, options, initial.Revision)
				if !errors.Is(err, accountquality.ErrSuperseded) {
					t.Error("manual probe accepted a replacement", err)
				}
				if err == nil {
					waitCredentialManual(t, quality)
				}
			case "usage":
				usage := NewAccountInsightController(config.Config{OutputRoot: f.store.Root}, f.manager)
				usage.SetReadOnlyTransportFactory(factory)
				service, createErr := accountinsight.New(t.TempDir(), usage.Provider(nil))
				if createErr != nil {
					t.Fatal(createErr)
				}
				service.Start(t.Context())
				t.Cleanup(func() { _ = service.Close(context.Background()) })
				receipt, startErr := service.RefreshExpected([]string{id}, map[string]string{id: initial.Revision})
				if startErr != nil || len(receipt.Accepted) != 1 {
					t.Fatal("selection was not admitted", startErr)
				}
				limit := time.Now().Add(5 * time.Second)
				for {
					queued, running := service.Activity()
					if queued == 0 && running == 0 {
						break
					}
					if time.Now().After(limit) {
						t.Fatal("query not released")
					}
					time.Sleep(time.Millisecond)
				}
			}
			if locks.Load() != 1 || releases.Load() != 1 || calls.Load() != 0 {
				t.Fatalf("leases=%d released=%d remote calls=%d, want 1/1/0", locks.Load(), releases.Load(), calls.Load())
			}
			current, ok, err := quality.subjects.Lookup(id)
			if err != nil || !ok || !current.CanQuery || current.Revision == initial.Revision {
				t.Fatal("current revision not recoverable", err)
			}
			// The same account and file, explicitly re-selected, can be used.
			if _, err = quality.AccountModelsWithAuthorization(t.Context(), id, current.Revision); err != nil || calls.Load() != 1 || releases.Load() != 2 {
				t.Fatal("fresh choice did not make exactly one call and release its lease", err)
			}
		})
	}
}
