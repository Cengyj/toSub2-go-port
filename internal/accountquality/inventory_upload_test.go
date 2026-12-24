package accountquality

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"tosub2-go-port/internal/modelprobe"
)

func TestInventoryProbe402FollowsFailurePolicy(t *testing.T) {
	s, _, _ := newFixture(t)
	for _, blockFailed := range []bool{false, true} {
		t.Run(fmt.Sprintf("block_failed_%t", blockFailed), func(t *testing.T) {
			enable(t, s, func(p *Settings) { p.BlockFailed = blockFailed })
			for _, tc := range []struct {
				name          string
				probeErr      error
				payment       bool
				alwaysBlocked bool
			}{
				{name: "upstream 402", probeErr: fmt.Errorf("private upstream detail: %w", &modelprobe.Error{Code: "http_error", HTTPStatus: http.StatusPaymentRequired}), payment: true},
				{name: "forbidden", probeErr: &modelprobe.Error{Code: "forbidden", HTTPStatus: http.StatusForbidden}},
				{name: "different HTTP failure", probeErr: &modelprobe.Error{Code: "http_error", HTTPStatus: http.StatusServiceUnavailable}},
				{name: "unknown HTTP status", probeErr: &modelprobe.Error{Code: "http_error"}},
				{name: "no response", probeErr: &modelprobe.Error{Code: "network_error"}},
				{name: "untyped error containing 402", probeErr: errors.New("synthetic HTTP 402"), alwaysBlocked: true},
				{name: "disconnect after headers", probeErr: &modelprobe.Error{Code: "network_error", HTTPStatus: http.StatusPaymentRequired}},
				{name: "expired probe deadline", probeErr: errors.Join(context.DeadlineExceeded, &modelprobe.Error{Code: "http_error", HTTPStatus: http.StatusPaymentRequired})},
				{name: "cancelled probe", probeErr: errors.Join(context.Canceled, &modelprobe.Error{Code: "http_error", HTTPStatus: http.StatusPaymentRequired}), alwaysBlocked: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					calls := 0
					probe := upload("inventory-grant", func(context.Context, modelprobe.Options) (modelprobe.Result, error) {
						calls++
						return modelprobe.Result{}, tc.probeErr
					})
					var events []string
					guard, err := s.CheckInventoryUpload(t.Context(), probe, func(code string) error {
						events = append(events, code)
						return nil
					})
					blocked := blockFailed || tc.alwaysBlocked
					paymentDenied := tc.payment && blockFailed
					wantEvent := "quality_probe_failed_allowed"
					if blocked {
						wantEvent = "quality_probe_blocked"
					}
					if calls != 1 || !slices.Equal(events, []string{"quality_probe_started", wantEvent}) {
						t.Fatalf("probe calls %d, journal %v", calls, events)
					}
					if (err != nil) != blocked || errors.Is(err, ErrInventoryProbePaymentRequired) != paymentDenied {
						t.Fatalf("blocked %t, payment refusal %t, got %v", blocked, paymentDenied, err)
					}
					if paymentDenied && (!errors.Is(err, ErrUploadBlocked) || !strings.Contains(err.Error(), "402") || strings.Contains(err.Error(), "private")) {
						t.Fatalf("incorrect public billing failure %v", err)
					}
					if !blocked && (guard == nil || guard() != nil) {
						t.Fatal("permitted failure lost the admission guard")
					}
				})
			}
		})
	}
}

func TestInventoryUpload402RequiresCurrentAdmissionAndJournal(t *testing.T) {
	journalErr := errors.New("synthetic journal failure")
	for _, tc := range []struct {
		name string
		want error
	}{
		{name: "journal failed", want: journalErr},
		{name: "account changed", want: ErrSuperseded},
		{name: "policy changed", want: ErrSuperseded},
		{name: "caller cancelled", want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := newFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			current := true
			var events []string
			probes := 0
			probe := UploadProbe{Identity: "inventory-grant", Validate: func() error {
				if !current {
					return ErrSuperseded
				}
				return nil
			}, Run: func(context.Context, modelprobe.Options) (modelprobe.Result, error) {
				probes++
				return modelprobe.Result{}, &modelprobe.Error{Code: "http_error", HTTPStatus: http.StatusPaymentRequired}
			}}
			_, err := s.CheckInventoryUpload(ctx, probe, func(code string) error {
				events = append(events, code)
				if code == "quality_probe_blocked" {
					switch tc.name {
					case "journal failed":
						return journalErr
					case "account changed":
						current = false
					case "policy changed":
						enable(t, s, func(p *Settings) { p.BlockFailed = false })
					case "caller cancelled":
						cancel()
					}
				}
				return nil
			})
			if probes != 1 || !slices.Equal(events, []string{"quality_probe_started", "quality_probe_blocked"}) || !errors.Is(err, tc.want) || errors.Is(err, ErrInventoryProbePaymentRequired) {
				t.Fatalf("journal %v, probe calls %d, failure %v", events, probes, err)
			}
		})
	}
}

func TestInventoryProbeDenialRechecksPolicyAfterJournal(t *testing.T) {
	s, _, _ := newFixture(t)
	probe := upload("inventory-grant", func(context.Context, modelprobe.Options) (modelprobe.Result, error) {
		return modelprobe.Result{}, &modelprobe.Error{Code: "http_error", HTTPStatus: http.StatusUnauthorized}
	})
	var events []string
	_, err := s.CheckInventoryUpload(t.Context(), probe, func(code string) error {
		events = append(events, code)
		if code == "quality_probe_blocked" {
			enable(t, s, func(p *Settings) { p.BlockFailed = false })
		}
		return nil
	})
	if !errors.Is(err, ErrSuperseded) || !slices.Equal(events, []string{"quality_probe_started", "quality_probe_blocked"}) {
		t.Fatal("policy change was hidden by an individual probe denial", events, err)
	}
}
