package api

import "testing"

// A returned schedule status shares nothing of a run's block with the store.
func TestAReturnedRunBlockIsACopy(t *testing.T) {
	s := NewStore()
	if _, err := s.UpdateScheduleStatus("ws/t/r", func(st *ScheduleStatus) bool {
		st.History = []RunRecord{{Blocked: &RunBlocked{
			Cause:    &BlockedCause{CallID: "c1"},
			Refusals: []RefusedCall{{CallID: "c1"}},
		}}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetScheduleStatus("ws/t/r")
	got.History[0].Blocked.Cause.CallID = "x"
	got.History[0].Blocked.Refusals[0].CallID = "x"
	again, _ := s.GetScheduleStatus("ws/t/r")
	if id := again.History[0].Blocked.Cause.CallID; id != "c1" {
		t.Errorf("stored cause = %q, want c1", id)
	}
	if id := again.History[0].Blocked.Refusals[0].CallID; id != "c1" {
		t.Errorf("stored refusal = %q, want c1", id)
	}
	again.History[0].Blocked.Cause = nil
	if last, _ := s.GetScheduleStatus("ws/t/r"); last.History[0].Blocked.Cause == nil {
		t.Error("the stored block was changed through a returned one")
	}
}
