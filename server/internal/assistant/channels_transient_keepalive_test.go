//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func transientChannelSession(now time.Time, errText, kind string) proto.Session {
	return proto.Session{
		SessionID:     "s1",
		MachineID:     "server",
		Assistant:     true,
		Status:        proto.StatusDone,
		TurnError:     errText,
		TurnErrorKind: kind,
		UpdatedAt:     now,
	}
}

// A channel run stays alive across the pre-triage settle window, the persisted WaitTransient backoff, and the
// post-send handoff before Working, then delivers the recovered answer once auto-continue finishes.
func TestChannelRunKeepaliveAcrossTransientRetryLifecycle(t *testing.T) {
	s, h, sent, r, clock := endedRunHub(t)
	f := h.Hub.(*fakeHub)
	t0 := s.chans.clock()
	h.items = []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Check status", ClientMsgID: "examplechat-m9"},
	}

	const failure = "API Error: 502 Bad Gateway"
	f.setSessions("server", transientChannelSession(t0, failure, proto.TurnErrorTransient))

	// Pre-triage window (0s..15s): workTurnEnded has not persisted session_work yet.
	s.checkChannelRun(r.ID)
	clock(14 * time.Second)
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run == nil || len(*sent) != 0 {
		t.Fatalf("pre-triage window dropped run: run=%v sent=%v", run, *sent)
	}

	// Scheduled-wake window: WaitTransient persisted with a 60s backoff (longer than the 45s pre-triage cap).
	wakeAt := t0.Add(60 * time.Second)
	k := [2]string{"server", "s1"}
	s.work.mu.Lock()
	s.work.init()
	s.work.entries[k] = &db.SessionWork{
		MachineID: "server",
		SessionID: "s1",
		TurnAt:    t0,
		UpdatedAt: t0.Add(15 * time.Second),
		WakeAt:    &wakeAt,
		Work: proto.WorkState{
			Phase:  proto.WorkBlocked,
			On:     proto.WaitTransient,
			TurnAt: t0,
			At:     t0.Add(15 * time.Second),
			WakeAt: wakeAt,
			Wait:   failure,
			Max:    defaultTransientMaxRetries,
		},
	}
	s.work.mu.Unlock()

	clock(36 * time.Second) // t0 + 50s
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run == nil || len(*sent) != 0 {
		t.Fatalf("scheduled wake dropped run: run=%v sent=%v", run, *sent)
	}

	// Post-send window: DeliverWake cleared WakeAt and Max=0, while the node has not reported Working yet.
	sentAt := t0.Add(60 * time.Second)
	s.work.mu.Lock()
	s.work.entries[k] = &db.SessionWork{
		MachineID: "server",
		SessionID: "s1",
		TurnAt:    t0,
		UpdatedAt: sentAt,
		Retries:   1,
		Work: proto.WorkState{
			Phase:  proto.WorkBlocked,
			On:     proto.WaitTransient,
			TurnAt: t0,
			At:     t0.Add(15 * time.Second),
			Wait:   failure,
		},
	}
	s.work.sent[k] = sentAt
	s.work.mu.Unlock()

	clock(15 * time.Second) // t0 + 65s (5s after send)
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run == nil || len(*sent) != 0 {
		t.Fatalf("post-send window dropped run: run=%v sent=%v", run, *sent)
	}

	// Auto-continue starts working, then completes with the recovered answer.
	f.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Assistant: true, Status: proto.StatusWorking, UpdatedAt: t0.Add(66 * time.Second)})
	clock(2 * time.Second)
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run == nil || len(*sent) != 0 {
		t.Fatalf("working retry dropped run: run=%v sent=%v", run, *sent)
	}

	h.items = append(h.items,
		proto.Item{ID: "c2", Seq: 2, Role: "user", Kind: proto.KindText, Text: "Continue", Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}},
		proto.Item{ID: "a3", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Recovered answer"},
		proto.Item{ID: "d4", Seq: 4, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{}},
	)
	f.setSessions("server", proto.Session{SessionID: "s1", MachineID: "server", Assistant: true, Status: proto.StatusDone, UpdatedAt: t0.Add(75 * time.Second)})
	clock(8 * time.Second)
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run != nil {
		t.Fatalf("run stayed alive after recovered answer")
	}
	if got := sentText(*sent); !strings.Contains(got, "Recovered answer") {
		t.Fatalf("delivered text = %q, want Recovered answer", got)
	}
}

// If workTurnEnded never persists a WaitTransient row, the pre-triage window ends at the 45s hard cap.
func TestChannelRunTransientPreTriageHardCapReleases(t *testing.T) {
	s, h, sent, r, clock := endedRunHub(t)
	f := h.Hub.(*fakeHub)
	t0 := s.chans.clock()
	h.items = []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Check status", ClientMsgID: "examplechat-m9"},
	}
	f.setSessions("server", transientChannelSession(t0, "API Error: 502 Bad Gateway", proto.TurnErrorTransient))

	clock(transientPreTriageCap - time.Second)
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run == nil || len(*sent) != 0 {
		t.Fatalf("released before pre-triage cap: run=%v sent=%v", run, *sent)
	}

	clock(time.Second)
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run != nil || len(*sent) == 0 {
		t.Fatalf("did not release at pre-triage cap: run=%v sent=%v", run, *sent)
	}
}

// If a delivered continuation never turns the session Working, the post-send window ends at the 30s hard cap.
func TestChannelRunTransientPostSendHardCapReleases(t *testing.T) {
	s, h, sent, r, clock := endedRunHub(t)
	f := h.Hub.(*fakeHub)
	t0 := s.chans.clock()
	h.items = []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Check status", ClientMsgID: "examplechat-m9"},
	}
	const failure = "API Error: 502 Bad Gateway"
	f.setSessions("server", transientChannelSession(t0, failure, proto.TurnErrorTransient))

	sentAt := t0.Add(20 * time.Second)
	k := [2]string{"server", "s1"}
	s.work.mu.Lock()
	s.work.init()
	s.work.entries[k] = &db.SessionWork{
		MachineID: "server",
		SessionID: "s1",
		TurnAt:    t0,
		UpdatedAt: sentAt,
		Retries:   1,
		Work: proto.WorkState{
			Phase:  proto.WorkBlocked,
			On:     proto.WaitTransient,
			TurnAt: t0,
			At:     t0.Add(15 * time.Second),
			Wait:   failure,
		},
	}
	s.work.sent[k] = sentAt
	s.work.mu.Unlock()

	clock(20*time.Second + transientPostSendCap - time.Second)
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run == nil || len(*sent) != 0 {
		t.Fatalf("released before post-send cap: run=%v sent=%v", run, *sent)
	}

	clock(time.Second)
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run != nil || len(*sent) == 0 {
		t.Fatalf("did not release at post-send cap: run=%v sent=%v", run, *sent)
	}
}

// Exhausted retry budgets, policy stops, cancelled wakes, and disabled transient_retry release immediately on second 1.
func TestChannelRunTransientStopPolicyReleasesImmediately(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(s *Service, f *fakeHub, t0 time.Time)
	}{
		{
			name: "pre_triage_retries_exhausted",
			setup: func(s *Service, f *fakeHub, t0 time.Time) {
				prevTurn := t0.Add(-time.Minute)
				s.work.mu.Lock()
				s.work.init()
				s.work.entries[[2]string{"server", "s1"}] = &db.SessionWork{
					MachineID: "server",
					SessionID: "s1",
					TurnAt:    prevTurn,
					Retries:   defaultTransientMaxRetries,
					Work: proto.WorkState{
						Phase:  proto.WorkBlocked,
						On:     proto.WaitTransient,
						TurnAt: prevTurn,
						Wait:   "API Error: 502 Bad Gateway",
					},
				}
				s.work.mu.Unlock()
				f.setSessions("server", transientChannelSession(t0, "API Error: 502 Bad Gateway", proto.TurnErrorTransient))
			},
		},
		{
			name: "post_triage_policy_stop_max_gt_zero",
			setup: func(s *Service, f *fakeHub, t0 time.Time) {
				k := [2]string{"server", "s1"}
				s.work.mu.Lock()
				s.work.init()
				s.work.entries[k] = &db.SessionWork{
					MachineID: "server",
					SessionID: "s1",
					TurnAt:    t0,
					UpdatedAt: t0,
					Retries:   defaultTransientMaxRetries,
					Work: proto.WorkState{
						Phase:    proto.WorkBlocked,
						On:       proto.WaitTransient,
						TurnAt:   t0,
						At:       t0,
						Attempts: defaultTransientMaxRetries,
						Max:      defaultTransientMaxRetries,
						Wait:     "API Error: 502 Bad Gateway",
					},
				}
				// Even a recent sent timestamp must not hold a policy-stopped entry (Max > 0 is mutually exclusive).
				s.work.sent[k] = t0
				s.work.mu.Unlock()
				f.setSessions("server", transientChannelSession(t0, "API Error: 502 Bad Gateway", proto.TurnErrorTransient))
			},
		},
		{
			name: "local_network_failure",
			setup: func(_ *Service, f *fakeHub, t0 time.Time) {
				f.setSessions("server", transientChannelSession(t0, "API Error: Connection refused (ECONNREFUSED)", proto.TurnErrorTransient))
			},
		},
		{
			name: "account_pool_exhausted",
			setup: func(_ *Service, f *fakeHub, t0 time.Time) {
				f.setSessions("server", transientChannelSession(t0, "API Error: 503 no eligible upstream account", proto.TurnErrorTransient))
			},
		},
		{
			name: "cancelled_wake_without_send",
			setup: func(s *Service, f *fakeHub, t0 time.Time) {
				k := [2]string{"server", "s1"}
				s.work.mu.Lock()
				s.work.init()
				s.work.entries[k] = &db.SessionWork{
					MachineID: "server",
					SessionID: "s1",
					TurnAt:    t0,
					UpdatedAt: t0,
					Work: proto.WorkState{
						Phase:  proto.WorkBlocked,
						On:     proto.WaitTransient,
						TurnAt: t0,
						At:     t0,
						Wait:   "API Error: 502 Bad Gateway",
					},
				}
				s.work.sent[k] = t0.Add(-10 * time.Second) // from an earlier turn, not this one
				s.work.mu.Unlock()
				f.setSessions("server", transientChannelSession(t0, "API Error: 502 Bad Gateway", proto.TurnErrorTransient))
			},
		},
		{
			name: "transient_retry_disabled",
			setup: func(s *Service, f *fakeHub, t0 time.Time) {
				off := false
				s.work.switches = &TriageSwitches{TransientRetry: &off}
				f.setSessions("server", transientChannelSession(t0, "API Error: 502 Bad Gateway", proto.TurnErrorTransient))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h, sent, r, _ := endedRunHub(t)
			t0 := s.chans.clock()
			h.items = []proto.Item{
				{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Check status", ClientMsgID: "examplechat-m9"},
			}
			tc.setup(s, h.Hub.(*fakeHub), t0)

			s.checkChannelRun(r.ID)
			if run, _ := s.channelRunByID(r.ID); run != nil || len(*sent) == 0 {
				t.Fatalf("%s: did not release immediately: run=%v sent=%v", tc.name, run, *sent)
			}
		})
	}
}
