package summarywriter_test

import (
	"context"
	"fmt"
	"testing"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
)

// A try that fails after another request came (a photo's, the owner's) says nothing about the one after it: that has all
// its tries, and waits for nothing.
func TestAFailureOfAnOlderRequestIsNotCounted(t *testing.T) {
	for name, failure := range map[string]error{"unusable": sw.ErrModelNoObject, "timed out": sw.ErrModelTimeout} {
		for by, ask := range map[string]func(*sw.Service) error{
			"the owner's": func(s *sw.Service) error { return s.ArmRegeneration(context.Background(), testRecID, false) },
			"a photo's":   func(s *sw.Service) error { return s.MaterialChanged(context.Background(), testRecID) },
		} {
			t.Run(name+", "+by, func(t *testing.T) {
				st, calls := newFakeStore(), 0
				seedMeeting(t, st, testRecID, nil)
				var svc *sw.Service
				svc = newTestService(t, st, minutesHookModel{fn: func(context.Context, string, string, string, int) ([]byte, error) {
					if calls++; calls == 1 {
						if err := ask(svc); err != nil {
							t.Error(err)
						}
					}
					return nil, failure
				}}, &fakeNotifier{})
				if _, err := svc.WriteMinutes(t.Context(), 2); err != nil {
					t.Fatal(err)
				}
				m := st.meta(testRecID)
				if m["minutes_state"] != "pending" {
					t.Errorf("state %v, want pending", m["minutes_state"])
				}
				for _, field := range []string{"minutes_fails", "minutes_timeouts", "minutes_fail_rev", "minutes_fail_reason"} {
					if v, ok := m[field]; ok && fmt.Sprint(v) != "0" && v != "" {
						t.Errorf("%s = %v, want nothing counted", field, v)
					}
				}
				if _, err := svc.WriteMinutes(t.Context(), 2); err != nil || calls != 2 {
					t.Errorf("the next round: %d calls in all, %v; want the second at once", calls, err)
				}
			})
		}
	}
}
