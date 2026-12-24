package accountquality

import "testing"

func TestActivityIncludesDequeuedProbeWaitingForExecutionGate(t *testing.T) {
	s, f, _ := newFixture(t)
	s.runGate <- struct{}{}
	released := false
	defer func() {
		if !released {
			<-s.runGate
		}
	}()
	if receipt, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil || len(receipt.Accepted) != 1 {
		t.Fatal(receipt, err)
	}
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.pending) == 0 && s.flights["email-a"] != nil && !s.flights["email-a"].running
	})
	queued, active := s.Activity()
	if queued != 1 || active != 0 || f.calls.Load() != 0 {
		t.Fatalf("maintenance could report drained during dequeue/admission: queued=%d active=%d calls=%d", queued, active, f.calls.Load())
	}
	<-s.runGate
	released = true
	idle(t, s)
	queued, active = s.Activity()
	if queued != 0 || active != 0 || f.released.Load() != 1 {
		t.Fatal("completed probe did not release activity and lease together")
	}
}
