package console

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestMonitorUncertainApplyBlocksAutomaticObservationUntilConfirmed(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	var requests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
			t.Error("unexpected observation request")
		}
		writeScopedList(w)
	}))
	defer remote.Close()
	activateScheduledSub2(t, s, remote.URL)
	replaceSub2ConnectionWithoutConfirmation(t, s)
	if s.poolMonitorGate.Load().Enabled || !s.monitorUncertain {
		t.Fatal("unconfirmed service replacement left the automatic gate open")
	}
	_ = s.poolPipeline.Tick(t.Context())
	if requests.Load() != 0 || s.poolPipeline.Status().CycleID != "" {
		t.Fatal("unconfirmed connection started an observation")
	}
	w := applySavedSub2Fixture(t, s)
	if w.Code != http.StatusOK || s.monitorUncertain || !s.poolMonitorGate.Load().Enabled {
		t.Fatal("explicit application did not resolve the uncertain replacement", w.Code)
	}
	if err := s.poolPipeline.Tick(t.Context()); err != nil || requests.Load() != 1 {
		t.Fatal("confirmed connection did not start exactly one observation", requests.Load(), err)
	}
}
