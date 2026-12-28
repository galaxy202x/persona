//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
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

// transientFailedItems represents a channel turn that stopped on a model API error notice, matching the transcript
// shape ReadTurn recognizes as a completed error turn (channel.ReadTurn / channel.Stopped).
func transientFailedItems(errText string) []proto.Item {
	return []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Check status", ClientMsgID: "examplechat-m9"},
		{ID: "e2", Seq: 2, Role: "system", Kind: proto.KindNotice, Text: transcript.APIErrorPrefix + errText},
	}
}

// A channel run stays alive across the pre-triage settle window, the persisted WaitTransient backoff, and the
// post-send handoff before Working, then delivers the recovered answer once auto-continue finishes.
func TestChannelRunKeepaliveAcrossTransientRetryLifecycle(t *testing.T) {
	s, h, sent, r, clock := endedRunHub(t)
	f := h.Hub.(*fakeHub)
	ctx := context.Background()
	t0 := s.chans.clock()

	const failure = "API Error: 502 Bad Gateway"
	h.items = transientFailedItems(failure)
	failedSess := transientChannelSession(t0, failure, proto.TurnErrorTransient)
	f.setSessions("server", failedSess)

	// Pre-triage window (0s..15s): workTurnEnded has not persisted session_work yet.
	if !s.transientRetryPending(ctx, "server", failedSess) {
		t.Fatalf("expected transientRetryPending=true in pre-triage window")
	}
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
	if !s.transientRetryPending(ctx, "server", failedSess) {
		t.Fatalf("expected transientRetryPending=true while WakeAt is scheduled")
	}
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
	if !s.transientRetryPending(ctx, "server", failedSess) {
		t.Fatalf("expected transientRetryPending=true during post-send handoff window")
	}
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
		proto.Item{ID: "c3", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Continue", Source: &proto.MessageSource{Kind: proto.SourceAutoContinue}},
		proto.Item{ID: "a4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Recovered answer"},
		proto.Item{ID: "d5", Seq: 5, Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{}},
	)
	doneSess := proto.Session{SessionID: "s1", MachineID: "server", Assistant: true, Status: proto.StatusDone, UpdatedAt: t0.Add(75 * time.Second)}
	f.setSessions("server", doneSess)
	clock(8 * time.Second)
	if s.transientRetryPending(ctx, "server", doneSess) {
		t.Fatalf("expected transientRetryPending=false after recovery")
	}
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
	ctx := context.Background()
	t0 := s.chans.clock()
	const failure = "API Error: 502 Bad Gateway"
	h.items = transientFailedItems(failure)
	sess := transientChannelSession(t0, failure, proto.TurnErrorTransient)
	f.setSessions("server", sess)

	clock(transientPreTriageCap - time.Second)
	if !s.transientRetryPending(ctx, "server", sess) {
		t.Fatalf("expected transientRetryPending=true before pre-triage cap")
	}
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run == nil || len(*sent) != 0 {
		t.Fatalf("released before pre-triage cap: run=%v sent=%v", run, *sent)
	}

	clock(time.Second)
	if s.transientRetryPending(ctx, "server", sess) {
		t.Fatalf("expected transientRetryPending=false at pre-triage cap")
	}
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run != nil || len(*sent) != 1 || !strings.Contains(sentText(*sent), failure) {
		t.Fatalf("did not release at pre-triage cap: run=%v sent=%v", run, *sent)
	}
}

// If a delivered continuation never turns the session Working, the post-send window ends at the 30s hard cap.
func TestChannelRunTransientPostSendHardCapReleases(t *testing.T) {
	s, h, sent, r, clock := endedRunHub(t)
	f := h.Hub.(*fakeHub)
	ctx := context.Background()
	t0 := s.chans.clock()
	const failure = "API Error: 502 Bad Gateway"
	h.items = transientFailedItems(failure)
	sess := transientChannelSession(t0, failure, proto.TurnErrorTransient)
	f.setSessions("server", sess)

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
	if !s.transientRetryPending(ctx, "server", sess) {
		t.Fatalf("expected transientRetryPending=true before post-send cap")
	}
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run == nil || len(*sent) != 0 {
		t.Fatalf("released before post-send cap: run=%v sent=%v", run, *sent)
	}

	clock(time.Second)
	if s.transientRetryPending(ctx, "server", sess) {
		t.Fatalf("expected transientRetryPending=false at post-send cap")
	}
	s.checkChannelRun(r.ID)
	if run, _ := s.channelRunByID(r.ID); run != nil || len(*sent) != 1 || !strings.Contains(sentText(*sent), failure) {
		t.Fatalf("did not release at post-send cap: run=%v sent=%v", run, *sent)
	}
}

// Exhausted retry budgets, policy stops, cancelled wakes, and disabled transient_retry release immediately on second 1.
func TestChannelRunTransientStopPolicyReleasesImmediately(t *testing.T) {
	for _, tc := range []struct {
		name    string
		errText string
		setup   func(s *Service, t0 time.Time)
	}{
		{
			name:    "pre_triage_retries_exhausted",
			errText: "API Error: 502 Bad Gateway",
			setup: func(s *Service, t0 time.Time) {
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
			},
		},
		{
			name:    "post_triage_policy_stop_max_gt_zero",
			errText: "API Error: 502 Bad Gateway",
			setup: func(s *Service, t0 time.Time) {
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
			},
		},
		{
			name:    "local_network_failure",
			errText: "API Error: Connection refused (ECONNREFUSED)",
		},
		{
			name:    "account_pool_exhausted",
			errText: "API Error: 503 no eligible upstream account",
		},
		{
			name:    "cancelled_wake_without_send",
			errText: "API Error: 502 Bad Gateway",
			setup: func(s *Service, t0 time.Time) {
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
			},
		},
		{
			name:    "transient_retry_disabled",
			errText: "API Error: 502 Bad Gateway",
			setup: func(s *Service, _ time.Time) {
				off := false
				s.work.switches = &TriageSwitches{TransientRetry: &off}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h, sent, r, _ := endedRunHub(t)
			t0 := s.chans.clock()
			h.items = transientFailedItems(tc.errText)
			sess := transientChannelSession(t0, tc.errText, proto.TurnErrorTransient)
			if tc.setup != nil {
				tc.setup(s, t0)
			}
			h.Hub.(*fakeHub).setSessions("server", sess)

			if s.transientRetryPending(context.Background(), "server", sess) {
				t.Fatalf("%s: expected transientRetryPending=false on second 1", tc.name)
			}
			s.checkChannelRun(r.ID)
			if run, _ := s.channelRunByID(r.ID); run != nil || len(*sent) != 1 || !strings.Contains(sentText(*sent), tc.errText) {
				t.Fatalf("%s: did not release immediately: run=%v sent=%v", tc.name, run, *sent)
			}
		})
	}
}
