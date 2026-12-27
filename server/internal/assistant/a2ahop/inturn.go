package a2ahop

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// inTurnNote is one in-turn entry: a child report, a held card, or a conversation relay (conv); each carries its
// delivery text, and the conv kind claims its durable relay queue entry by id when shown. The defined type is
// unexported but its fields are exported so the root package (which owns the shared book via the Note alias) can
// construct and inspect entries from its remaining card/owner-notice adapters.
type inTurnNote struct {
	Task    string
	Card    string
	Seq     int
	At      time.Time
	Text    string
	Relayed bool // a chain card whose relay is queued too (relayChainCard)
	Conv    *relayMsg
}

// a2aHoldInTurn keeps event i of task t, a child's report to assistant conversation to that cannot be delivered now,
// for that conversation's next tool call. A request (a message) is not a report and is never kept.
func (s *Engine) A2AHoldInTurn(ctx context.Context, t *a2aTask, i int, to, from a2aRef, sess proto.Session) {
	e := t.Events[i]
	if e.Kind == "message" || !sess.Assistant || e.Delivery != a2aQueued || to.Session == "" {
		return
	}
	body, err := s.BudgetA2AReceipt(ctx, t, &e, to, from)
	if err != nil {
		return
	}
	event := e
	event.Text = body
	s.a2aInTurn.Hold(to.Session, DeliveryID(t.ID, e.Seq), time.Now(), inTurnNote{Task: t.ID, Seq: e.Seq,
		Text: Prompt(t, &event, from, string(s.lang(ctx)), "")})
	s.SignalInTurn(ctx, to.Machine, to.Session)
}

// Ordinary messages stay in the durable queue. Verified quotes also
// need a book entry to suppress their separate owner notice.
func (s *Engine) HoldConversationInTurn(ctx context.Context, machine, to string, msg relayMsg) {
	if msg.Tool != "conversation_send" || to == "" || msg.ContentTaint.Active() || relaypriority.QueueTier(msg.Tool, msg.Priority) < 2 {
		return
	}
	if msg.Quote != nil {
		text := s.relayText(msg, s.quoteWords(ctx, msg.Quote))
		s.a2aInTurn.Hold(to, relaypriority.ConvInTurnKey(relayMsgID(to, msg)), msg.At, inTurnNote{At: msg.At, Text: text, Conv: &msg})
	}
	s.SignalInTurn(ctx, machine, to)
}

func (m relayMsg) readyInTurn(now time.Time) bool {
	return m.Tool == "conversation_send" && relaypriority.QueueTier(m.Tool, m.Priority) == 2 && m.Quote == nil && !m.ContentTaint.Active() && !m.Due.After(now) && m.TriedAt.IsZero() &&
		!m.DeliveryQueued && !m.NoWake && !m.DeferredWake && !m.Withdrawn && m.DoubtedAt.IsZero()
}

func (s *Engine) PendingInTurn(id string, except relaypriority.ConvInTurnReservation) bool {
	if s.a2aInTurn.HasMatching(id, nil) {
		return true
	}
	now := time.Now()
	_, waiting := s.queueFind(id, func(m relayMsg) bool {
		return m.readyInTurn(now) && !except.Includes(relayMsgID(id, m))
	})
	return waiting
}

func (s *Engine) SignalInTurn(ctx context.Context, machine, id string) {
	if _, ok := s.physicalDevices().(mcpWaitNotifier); !ok {
		return
	}
	target := id
	if c, err := s.logicalPickConversation(ctx, machine, id); err != nil {
		return
	} else if c != nil {
		a, _ := c.Active()
		machine, target = a.MachineID, a.SessionID
	}
	s.a2aInTurn.Signal(s.physicalDevices(), machine, target, func() bool { return s.PendingInTurn(id, nil) })
}

func (s *Engine) PullInTurn(ctx context.Context, machine string, q assistantwire.InTurnQuery) (assistantwire.InTurnReply, error) {
	id := q.SessionID.String()
	_, guest, err := s.guestOf(ctx, machine, id)
	if err != nil || guest || !s.assistantCaller(ctx, machine, id) || !s.listedAssistant(machine, id) || s.isShadowedAssistant(ctx, machine, id) {
		return assistantwire.InTurnReply{}, errors.New("unverified in-turn session")
	}
	return s.a2aInTurn.Pull(ctx, machine, q, func(pickup context.Context, budget int) (string, bool, func(bool)) {
		block, claim := s.claimInTurn(pickup, nil, id, true, budget, nil)
		finish := func(delivered bool) {
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			if delivered && len(claim.reserved) > 0 {
				s.DeliverInTurn(keep, id, s.takeQueued(id, false, false, func(m relayMsg) bool { return claim.reserved.Includes(relayMsgID(id, m)) }))
			}
			s.FinishWakeInTurn(keep, nil, claim, a2aDelivered, "hook delivery not acknowledged", !delivered)
			if !delivered && block != "" {
				s.SignalInTurn(keep, machine, id)
			}
		}
		// PendingInTurn may call out to the queue before Pull owns finish.
		returned := false
		defer func() {
			if !returned {
				finish(false)
			}
		}()
		more := pickup.Err() == nil && s.PendingInTurn(id, claim.reserved)
		returned = true
		return block, more, finish
	})
}

func (s *Engine) A2AAttachInTurn(ctx context.Context, session string, res proto.ToolResult, machine ...string) proto.ToolResult {
	budget, ok := inturn.InlineBudget(res)
	if !ok {
		return res
	}
	if merged := s.InTurnBlock(ctx, session, true, budget); merged != "" {
		res.Content = append(res.Content, proto.Content{Type: "text", Text: merged})
		if len(machine) > 0 {
			s.SignalInTurn(ctx, machine[0], session)
		}
	}
	return res
}

// Tool results share a single claim. The hook keeps it through the socket
// acknowledgement. MCP can complete it synchronously.
func (s *Engine) InTurnBlock(ctx context.Context, session string, includeConv bool, maxBytes int) string {
	return s.a2aInTurn.Inline(ctx, session, func(pickup context.Context) func(bool) string {
		var batch inlinePickup
		_, claim := s.claimInTurn(pickup, nil, session, includeConv, maxBytes, &batch)
		return func(current bool) string {
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			s.finishInlineReports(keep, session, &batch, current)
			s.FinishWakeInTurn(keep, nil, claim, a2aDelivered, "inline pickup canceled", !current)
			if !current {
				return ""
			}
			if len(claim.reserved) > 0 {
				s.commitInlineRelays(keep, claim, &batch)
			}
			return inturn.Merge(batch.texts)
		}
	})
}

// Inline delivery has no later receipt. Keep the text positions so a failed
// durable write omits only its own entries from the synchronous result.
type inlinePickup struct {
	texts   []string
	relays  map[string]int
	store   a2aStore
	reports []inlineReport
}

type inlineReport struct {
	note  inTurnNote
	index int
}

func (s *Engine) finishInlineReports(ctx context.Context, id string, batch *inlinePickup, current bool) {
	for _, r := range batch.reports {
		n := r.note
		var delivered bool
		var err error
		if current {
			delivered, err = s.ChangeInTurnReport(ctx, batch.store, n, a2aQueued, a2aDelivered, "")
		}
		if err != nil {
			s.logf("A2A %s: keep the report for its delivery: %v", DeliveryID(n.Task, n.Seq), err)
		}
		if !current || err != nil {
			s.a2aInTurn.Restore(id, DeliveryID(n.Task, n.Seq), time.Now(), n)
		}
		if current && !delivered {
			batch.texts[r.index] = ""
		}
	}
}

func (s *Engine) commitInlineRelays(ctx context.Context, claim wakeInTurnClaim, batch *inlinePickup) {
	id := claim.session
	now := time.Now()
	taken := s.takeQueued(id, true, false, func(m relayMsg) bool {
		return claim.reserved.Includes(relayMsgID(id, m)) && (m.readyInTurn(now) ||
			m.Tool == "conversation_send" && m.Quote != nil && m.TriedAt.IsZero() && !m.ContentTaint.Active())
	})
	s.DeliverInTurn(ctx, id, taken)
	for _, m := range taken {
		delete(claim.reserved, relayMsgID(id, m))
	}
	for once := range claim.reserved {
		batch.texts[batch.relays[once]] = ""
	}
	for _, n := range claim.quotes {
		once := relayMsgID(id, *n.Conv)
		if claim.reserved.Includes(once) {
			s.a2aInTurn.Restore(id, relaypriority.ConvInTurnKey(once), n.At, n)
		}
	}
}

type wakeInTurnClaim struct {
	session         string
	reports, quotes []inTurnNote
	cards           []claimedWakeCard
	reserved        relaypriority.ConvInTurnReservation
}
type claimedWakeCard struct {
	inTurnNote
	prevSince, prevInTurn time.Time
	relays                []relayMsg
}

func (c wakeInTurnClaim) Empty() bool { return len(c.reports)+len(c.cards)+len(c.quotes) == 0 }

func (s *Engine) TakeInTurnForWake(ctx context.Context, st a2aStore, session string) (string, wakeInTurnClaim) {
	return s.claimInTurn(ctx, st, session, false, 0, nil)
}

func (s *Engine) DeliverInTurn(ctx context.Context, id string, msgs []relayMsg) {
	if len(msgs) == 0 {
		return
	}
	for _, m := range msgs {
		s.relayDelivered(ctx, id, m)
	}
	s.publish(ctx)
}

// A wake has no inline ceiling and leaves conversation relays untouched.
// A hook uses the wake's reversible report and card transitions, and pins
// relay identities in place until its reply reaches the waiting process.
func (s *Engine) claimInTurn(ctx context.Context, st a2aStore, session string, includeConv bool, maxBytes int, inline *inlinePickup) (string, wakeInTurnClaim) {
	claim := wakeInTurnClaim{session: session}
	if session == "" {
		return "", claim
	}
	now := time.Now()
	var texts []string
	var notes []inTurnNote
	accept := func(n inTurnNote) bool {
		if n.Conv != nil && n.Conv.ContentTaint.Active() {
			return false
		}
		return ctx.Err() == nil && (includeConv || n.Conv == nil)
	}
	if inline == nil && !includeConv {
		notes = s.a2aInTurn.TakeMatching(session, now, accept)
	} else {
		notes = s.a2aInTurn.TakeFitting(session, now, accept, func(n inTurnNote) string { return n.Text }, maxBytes)
	}
	returned := false
	defer func() {
		// TakeFitting removed the full batch. A cancellation or panic may
		// leave a suffix that never reached the reversible transition.
		for _, n := range notes {
			switch {
			case n.Conv != nil:
				s.a2aInTurn.Restore(session, relaypriority.ConvInTurnKey(relayMsgID(session, *n.Conv)), n.At, n)
			case n.Card != "":
				s.a2aInTurn.Restore(session, "card:"+n.Card, now, n)
			default:
				s.a2aInTurn.Restore(session, DeliveryID(n.Task, n.Seq), now, n)
			}
		}
		if !returned {
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			if inline != nil {
				s.finishInlineReports(keep, session, inline, false)
			}
			s.FinishWakeInTurn(keep, st, claim, a2aDelivered, "interrupted pickup", true)
		}
	}()
	if includeConv {
		claim.reserved = relaypriority.ConvInTurnReservation{}
		if inline != nil {
			inline.relays = make(map[string]int)
		}
	}
	for ; len(notes) > 0 && ctx.Err() == nil; notes = notes[1:] {
		n := notes[0]
		switch {
		case n.Conv != nil:
			once := relayMsgID(session, *n.Conv)
			taken := s.takeQueued(session, true, true, func(m relayMsg) bool {
				return m.Tool == "conversation_send" && m.TriedAt.IsZero() && relayMsgID(session, m) == once
			})
			if len(taken) == 0 {
				// Retain a failed claim only while the original is still waiting.
				if _, stillWaiting := s.queueFind(session, func(m relayMsg) bool {
					return m.TriedAt.IsZero() && relayMsgID(session, m) == once
				}); stillWaiting {
					s.a2aInTurn.Restore(session, relaypriority.ConvInTurnKey(once), n.At, n)
				}
				continue
			}
			claim.reserved.Add(once)
			claim.quotes = append(claim.quotes, n)
			if inline != nil {
				inline.relays[once] = len(texts)
			}
		case n.Card != "":
			var dropped []relayMsg
			if n.Relayed {
				dropped = s.takeQueued(session, false, false, func(m relayMsg) bool { return m.CardRouted && m.Card == n.Card && m.At.Equal(n.At) })
				if len(dropped) == 0 {
					continue
				}
			}
			since, prev, ok := s.cardShownInTurnWithPrev(session, n.Card, n.At, true)
			if !ok {
				continue
			}
			claim.cards = append(claim.cards, claimedWakeCard{n, since, prev, dropped})
		default:
			if st == nil {
				st, _ = s.A2AStore()
			}
			if st == nil {
				continue
			}
			if inline != nil {
				inline.store = st
				inline.reports = append(inline.reports, inlineReport{n, len(texts)})
				texts = append(texts, n.Text)
				continue
			}
			// Match rollback to this sending attempt even if the durable
			// event was requeued and picked up again in the meantime.
			n.At = time.Now().UTC()
			ok, err := s.ChangeInTurnReport(ctx, st, n, a2aQueued, a2aSending, "")
			if err != nil {
				s.logf("A2A %s: keep the report for its delivery: %v", DeliveryID(n.Task, n.Seq), err)
				s.a2aInTurn.Restore(session, DeliveryID(n.Task, n.Seq), now, n)
			}
			if !ok {
				continue
			}
			claim.reports = append(claim.reports, n)
		}
		texts = append(texts, n.Text)
	}
	if includeConv && ctx.Err() == nil && s.queuedFor(session) > 0 {
		words := s.quoteWords(ctx, nil)
		prefix := inturn.NewPrefix(texts, maxBytes)
		taken := s.takeQueued(session, true, true, func(m relayMsg) bool {
			return ctx.Err() == nil && !prefix.Blocked() && m.readyInTurn(now) && prefix.Add(s.relayText(m, words))
		})
		if len(taken) > 0 {
			for i, m := range taken {
				id := relayMsgID(session, m)
				claim.reserved.Add(id)
				if inline != nil {
					inline.relays[id] = len(texts) + i
				}
			}
			texts = prefix.Texts()
		}
	}
	var block string
	if inline != nil {
		inline.texts = texts
	} else {
		block = inturn.Merge(texts)
	}
	returned = true
	return block, claim
}

func (s *Engine) FinishWakeInTurn(ctx context.Context, st a2aStore, claim wakeInTurnClaim, receipt, reason string, noDelivery bool) {
	id := claim.session
	if st == nil && len(claim.reports) > 0 {
		st, _ = s.A2AStore()
	}
	for _, n := range claim.reports {
		if st == nil {
			break
		}
		var err error
		if noDelivery {
			var restored bool
			restored, err = s.ChangeInTurnReport(ctx, st, n, a2aSending, a2aQueued, reason)
			if restored {
				s.a2aInTurn.Restore(id, DeliveryID(n.Task, n.Seq), time.Now(), n)
			}
		} else {
			if receipt != a2aUncertain {
				receipt = a2aDelivered
			}
			err = s.A2AReceipt(ctx, st, n.Task, n.Seq, receipt)
		}
		if err != nil {
			s.logf("A2A %s: settle in-turn report: %v", DeliveryID(n.Task, n.Seq), err)
		}
	}
	for _, c := range claim.cards {
		if !noDelivery {
			s.commitCardShownInTurnWake(id, c.Card, c.At)
		} else if s.undoCardShownInTurn(id, c.Card, c.At, c.prevSince, c.prevInTurn) {
			if s.restoreQueued(id, c.relays) {
				s.publish(ctx)
			}
			s.a2aInTurn.Restore(id, "card:"+c.Card, time.Now(), c.inTurnNote)
		}
	}
	if noDelivery {
		for _, n := range claim.quotes {
			s.a2aInTurn.Restore(id, relaypriority.ConvInTurnKey(relayMsgID(id, *n.Conv)), n.At, n)
		}
	}
}

// Compare and save against the same durable event as turn-end delivery.
// A failed send cannot revive a report superseded while it was in flight.
func (s *Engine) ChangeInTurnReport(ctx context.Context, st a2aStore, n inTurnNote, from, to, reason string) (bool, error) {
	for range 5 {
		t, err := DecodeA2A(st.A2AGet(ctx, n.Task))
		if err != nil || t == nil {
			return false, err
		}
		i := EventIndex(t, n.Seq)
		if i < 0 {
			return false, nil
		}
		e := &t.Events[i]
		if e.Kind == "message" || e.Delivery != from || (from == a2aSending && !e.Attempted.Equal(n.At)) {
			return false, nil
		}
		e.Delivery, e.DeliveryReason = to, reason
		switch to {
		case a2aSending:
			e.Attempted = n.At
		case a2aQueued:
			e.Attempted = time.Time{}
			if a2aReportSuperseded(t, i) {
				e.Delivery, e.DeliveryReason = a2aDiscarded, ""
			}
		}
		if err = s.A2ASave(ctx, st, t); errors.Is(err, errA2AConflict) {
			continue
		} else if err != nil {
			return false, err
		}
		if to == a2aDelivered {
			s.A2ARecordDeliveredHop(ctx, t, *e)
			s.A2ASignal()
		}
		return e.Delivery == to, nil
	}
	return false, errA2AConflict
}

func a2aReportSuperseded(t *a2aTask, idx int) bool {
	return relaypriority.Superseded(t.Events, idx)
}
