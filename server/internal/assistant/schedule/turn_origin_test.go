package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type turnOriginTestHost struct {
	Host
	page proto.TurnOriginPage
	err  error
	sent map[string]string
}

func (h *turnOriginTestHost) Call(_ context.Context, _, method string, _ any, out any) error {
	if method != assistantwire.DeviceSessionItems {
		return nil
	}
	if h.err != nil {
		return h.err
	}
	raw, err := json.Marshal(h.page)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (h *turnOriginTestHost) UserOpened(context.Context, string) bool { return true }
func (h *turnOriginTestHost) HumanSentHas(_, id, text string, _ bool, _ string) bool {
	words, ok := h.sent[id]
	return ok && words == text
}
func (h *turnOriginTestHost) HumanSentFirst(_, _, _ string) bool { return false }
func (h *turnOriginTestHost) HandedOver(string) bool             { return false }
func (h *turnOriginTestHost) IsInboxAgent(string) bool           { return false }
func (h *turnOriginTestHost) IsInboxModelCall(context.Context, string, string, string) bool {
	return false
}
func (h *turnOriginTestHost) IsGuest(context.Context, string, string) bool { return false }
func (h *turnOriginTestHost) ActiveExternalWatchWake(string, string, time.Time) (assistantwire.ExternalWatchID, bool) {
	return "", false
}

func makeCappedAssistantTail() []proto.Item {
	items := make([]proto.Item, sharedelegation.HandoffTurnMost)
	for i := range items {
		items[i] = proto.Item{ID: fmt.Sprintf("a-%d#0", i), Seq: 100 + i, Role: "assistant", Kind: proto.KindText, Text: fmt.Sprintf("step %d", i)}
	}
	return items
}

func TestTurnProvenanceAuthoritativeLongTurn(t *testing.T) {
	patrolText := prompts.MessageSourceText("Run nightly check", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Nightly"})
	supervisionText := prompts.RenderSupervise(prompts.Supervise{Entries: []prompts.SuperviseEntry{{ID: "t1", Title: "Check", Kind: "review"}}})
	ownerOpen := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Merge all completed PRs", ClientMsgID: "c-owner"}
	queuedOwner := proto.Item{ID: "q1#0", Seq: 500, Role: "user", Kind: proto.KindText, Text: "Also check CI", ClientMsgID: "c-queued", Queued: true}
	queuedPeer := proto.Item{ID: "p1#0", Seq: 600, Role: "user", Kind: proto.KindText, Text: "From peer", From: "peer-session", Queued: true}
	queuedSupervision := proto.Item{ID: "s1#0", Seq: 700, Role: "user", Kind: proto.KindText, Text: supervisionText, Queued: true}
	patrolOpen := proto.Item{ID: "pat1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: patrolText}
	wakeItem := proto.Item{ID: "w1#0", Seq: 800, Role: "system", Kind: proto.KindNotice, Text: "/loop fired", Wake: true}

	tail := makeCappedAssistantTail()

	cases := []struct {
		name string
		page proto.TurnOriginPage
		err  error
		want TurnProvenance
	}{
		{
			name: "long_owner_turn_over_2000_items_interactive",
			page: proto.TurnOriginPage{
				Items: tail,
				TurnOrigin: &proto.TurnOrigin{
					Complete:  true,
					Opening:   &ownerOpen,
					UserItems: []proto.Item{ownerOpen, queuedOwner},
				},
			},
			want: TurnInteractive,
		},
		{
			name: "long_patrol_turn_over_2000_items_scheduled",
			page: proto.TurnOriginPage{
				Items: tail,
				TurnOrigin: &proto.TurnOrigin{
					Complete:  true,
					Opening:   &patrolOpen,
					UserItems: []proto.Item{patrolOpen},
				},
			},
			want: TurnScheduled,
		},
		{
			name: "long_owner_turn_with_mid_turn_supervision_scheduled",
			page: proto.TurnOriginPage{
				Items: tail,
				TurnOrigin: &proto.TurnOrigin{
					Complete:  true,
					Opening:   &ownerOpen,
					UserItems: []proto.Item{ownerOpen, queuedSupervision},
				},
			},
			want: TurnScheduled,
		},
		{
			name: "long_owner_turn_with_mid_turn_wake_scheduled",
			page: proto.TurnOriginPage{
				Items: tail,
				TurnOrigin: &proto.TurnOrigin{
					Complete:  true,
					Opening:   &ownerOpen,
					UserItems: []proto.Item{ownerOpen, wakeItem},
				},
			},
			want: TurnScheduled,
		},
		{
			name: "long_owner_turn_with_mid_turn_peer_unknown",
			page: proto.TurnOriginPage{
				Items: tail,
				TurnOrigin: &proto.TurnOrigin{
					Complete:  true,
					Opening:   &ownerOpen,
					UserItems: []proto.Item{ownerOpen, queuedPeer},
				},
			},
			want: TurnUnknown,
		},
		{
			name: "old_node_capped_without_turn_origin_unknown",
			page: proto.TurnOriginPage{Items: tail},
			want: TurnUnknown,
		},
		{
			name: "incomplete_turn_origin_unknown",
			page: proto.TurnOriginPage{
				Items:      tail,
				TurnOrigin: &proto.TurnOrigin{Complete: false, Opening: &ownerOpen, UserItems: []proto.Item{ownerOpen}},
			},
			want: TurnUnknown,
		},
		{
			name: "partial_page_with_turn_origin_unknown",
			page: proto.TurnOriginPage{
				Items:   tail,
				Partial: true,
				TurnOrigin: &proto.TurnOrigin{
					Complete:  true,
					Opening:   &ownerOpen,
					UserItems: []proto.Item{ownerOpen},
				},
			},
			want: TurnUnknown,
		},
		{
			name: "fallback_page_with_turn_origin_unknown",
			page: proto.TurnOriginPage{
				Items:    tail,
				Fallback: true,
				TurnOrigin: &proto.TurnOrigin{
					Complete:  true,
					Opening:   &ownerOpen,
					UserItems: []proto.Item{ownerOpen},
				},
			},
			want: TurnUnknown,
		},
		{
			name: "rpc_error_unknown",
			err:  errors.New("node offline"),
			want: TurnUnknown,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			th := &turnOriginTestHost{page: tc.page, err: tc.err}
			c := New(th)
			if got := c.TurnProvenance(t.Context(), "box", "chat-1"); got != tc.want {
				t.Fatalf("TurnProvenance = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVerifiedOwnerTurnWithAuthoritativeLongTurn(t *testing.T) {
	ownerOpen := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Merge all completed PRs", ClientMsgID: "c-owner"}
	queuedOwner := proto.Item{ID: "q1#0", Seq: 500, Role: "user", Kind: proto.KindText, Text: "Also check CI", ClientMsgID: "c-queued", Queued: true}
	queuedPeer := proto.Item{ID: "p1#0", Seq: 600, Role: "user", Kind: proto.KindText, Text: "Peer note", From: "peer-1", Queued: true}
	tail := makeCappedAssistantTail()

	t.Run("long_vouched_owner_turn_passes", func(t *testing.T) {
		h := newOwnerTurnHost(tail...)
		h.sent["c-owner"] = ownerOpen.Text
		h.sent["c-queued"] = queuedOwner.Text
		h.turnOrigin = &proto.TurnOrigin{Complete: true, Opening: &ownerOpen, UserItems: []proto.Item{ownerOpen, queuedOwner}}
		checkOwnerTurn(t, func() *Component { return New(h) }, true, []string{ownerOpen.Text, queuedOwner.Text})
	})

	t.Run("long_turn_with_mid_turn_peer_refused", func(t *testing.T) {
		h := newOwnerTurnHost(tail...)
		h.sent["c-owner"] = ownerOpen.Text
		h.turnOrigin = &proto.TurnOrigin{Complete: true, Opening: &ownerOpen, UserItems: []proto.Item{ownerOpen, queuedPeer}}
		checkOwnerTurn(t, func() *Component { return New(h) }, false, nil)
	})

	t.Run("long_turn_without_turn_origin_refused", func(t *testing.T) {
		h := newOwnerTurnHost(tail...)
		h.sent["c-owner"] = ownerOpen.Text
		checkOwnerTurn(t, func() *Component { return New(h) }, false, nil)
	})

	t.Run("long_turn_incomplete_turn_origin_refused", func(t *testing.T) {
		h := newOwnerTurnHost(tail...)
		h.sent["c-owner"] = ownerOpen.Text
		h.turnOrigin = &proto.TurnOrigin{Complete: false, Opening: &ownerOpen, UserItems: []proto.Item{ownerOpen}}
		checkOwnerTurn(t, func() *Component { return New(h) }, false, nil)
	})
}
