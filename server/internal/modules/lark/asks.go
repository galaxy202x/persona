package lark

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Interaction cards mirror app choices and close when answered anywhere; sensitive content stays off Lark.

func (s core) feishuInteraction(ix proto.Interaction) { s.feishuInteractionWithTrack(ix, true) }
func (s core) feishuInteractionWithTrack(ix proto.Interaction, track bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if s.feishuCardAdmit(ctx, ix, track) {
		_ = s.postInteractionCard(ctx, ix)
	}
}
func (s core) feishuCardWanted(ctx context.Context, ix proto.Interaction) bool {
	return s.feishuCardAdmit(ctx, ix, false)
}
func (s core) feishuCardAdmit(ctx context.Context, ix proto.Interaction, track bool) bool {
	f, ready := s.feishuFeatures(ctx)
	return s.t.scopePending.Admit(ix, f, ready, track,
		func() bool { return s.botDrives(ctx, ix) }, func() bool { return s.h.AskDirect(ctx, ix) },
		func() bool { return s.h.AskPersonaStarted(ctx, ix) }, func() bool { return s.h.AskSensitive(ctx, ix) },
		func() bool { return s.interactionEnded(ix) })
}
func (s core) feishuSessionVerified(machine string, sessionIDs []string) {
	for _, ix := range s.t.scopePending.Take(machine, sessionIDs, s.h.SameMachine) {
		go s.feishuInteractionWithTrack(ix, false)
	}
}

// botCardLook reports an interaction as waiting, finally over, or unknown from the hub queue/history.
func (s core) botCardLook(ctx context.Context, id string) (ix proto.Interaction, waiting, over bool) {
	var got struct {
		OK          bool              `json:"ok"`
		Status      string            `json:"status"`
		Interaction proto.Interaction `json:"interaction"`
	}
	switch err := s.appCallTo(ctx, assistantwire.AppInteractions, InteractionsGet, map[string]any{"interaction_id": id}, &got); {
	case err != nil:
		return proto.Interaction{}, false, false
	case got.OK:
		return got.Interaction, true, false
	case finalStatus(got.Status):
		return proto.Interaction{}, false, true
	}
	return proto.Interaction{}, false, false
}

func finalStatus(status string) bool { return botcard.IsFinalInteractionStatus(status) }

// interactionEnded: the card's exact occurrence ended (interaction.ended came), maybe while it was being sent.
func (s core) interactionEnded(ix proto.Interaction) bool {
	ended, _ := s.h.AskStateFor(ix)
	return ended
}

// askAgentGone trusts a matching pending occurrence over cached session absence: a live agent can
// be known by an alias or ask before its first inventory row, while an unqueued occurrence cannot
// be answered from the card.
func (s core) askAgentGone(ix proto.Interaction) bool {
	if !s.h.AgentGone(ix) {
		return false
	}
	current, pending := s.h.AskPending(ix.ID)
	return !pending || differentBotCardOccurrence(current, ix)
}

// postInteractionCard posts once unless ended or its agent is gone; gone sessions are skipped without resolution.
// It returns botPostTo's send error unchanged so callers can distinguish pre-send refusals.
func (s core) postInteractionCard(ctx context.Context, ix proto.Interaction) error {
	if s.interactionEnded(ix) { // ended while this looked at the bot: not asked (the core's record before the chat, never in it)
		return nil
	}
	if ix.SessionID != "" && s.askAgentGone(ix) {
		// A gone session cannot answer; skip before claiming the card.
		s.logf("bots: card for %s: agent %s/%s is gone; not posted", ix.ID, ix.MachineID, ix.SessionID)
		return nil
	}
	if hook, ok := s.h.Host.(interface{ AskPostHook(proto.Interaction) }); ok {
		hook.AskPostHook(ix)
	}
	claimed := false
	var replaced *botCard
	post := &botCardPost{done: make(chan struct{}), card: botCard{Ix: ix}}
	dc := &s.t.detached
	dc.mu.Lock()
	if d, ok := dc.cards[ix.ID]; !ok || differentBotCardOccurrence(d.card.Ix, ix) {
		s.book(ctx, func(b chatBook) {
			if current, ok := b.Card(ix.ID); ok {
				if !current.Ix.CreatedAt.IsZero() && !ix.CreatedAt.IsZero() && ix.CreatedAt.Before(current.Ix.CreatedAt) {
					return
				}
				if !differentBotCardOccurrence(current.Ix, ix) {
					return
				}
				old := current
				replaced = &old
			}
			// Keep the occurrence on the in-flight claim so stale callbacks cannot clear a replacement.
			b.KeepCard(ix.ID, &botCard{Ix: ix})
			claimed = true
		})
	}
	if claimed {
		if dc.posting == nil {
			dc.posting = map[string]*botCardPost{}
		}
		dc.posting[ix.ID] = post
	}
	dc.mu.Unlock()
	if !claimed {
		return nil
	}
	if replaced != nil {
		if ids := cardMessageIDs(*replaced, ""); len(ids) > 0 {
			s.closeCardMessagesAsync(ids, replaced.Ix, i18n.T(s.botLang(ctx), "assistant-feishu_cards.handled"))
		}
	}
	defer func() {
		dc.mu.Lock()
		if dc.posting[ix.ID] == post {
			delete(dc.posting, ix.ID)
		}
		dc.mu.Unlock()
		close(post.done)
	}()
	reply, to, topic := s.interactionPlace(ctx, ix)
	ctx = s.sendAs(ctx, string(ix.Kind), ix.MachineID, ix.SessionID)
	l := s.botLang(ctx)
	v := s.h.AskView(ctx, ix)
	fallback := ""
	switch ix.Kind {
	case proto.IxQuestion:
		if ix.ToolName == sessionReviewTool && strings.TrimSpace(ix.Summary) != "" {
			fallback = "❓ " + clip(oneLine(ix.Summary), 100)
		} else {
			fallback = "❓ " + clip(firstQuestion(ix), 100)
		}
	case proto.IxPermission:
		fallback = "🔐 " + v.Tool
	case proto.IxPlan:
		fallback = "📋 " + clip(firstLine(ix.Plan), 100)
	case proto.IxScreen:
		fallback = "🖥 " + i18n.T(l, "assistant-feishu_cards.screen_summary")
		if v.Terminal {
			fallback = "🖥 " + ixWhere(v) + " · " + v.TerminalText
		}
	}
	card := interactionCard(l, ix, v)
	if s.interactionEnded(ix) {
		// Answered while its card was being made (a program that answers cards at once): nobody needs to look at it,
		// so nothing is posted and only this occurrence's claim goes (#5430). One that ends during the post is closed after it, below.
		s.dropClaim(ctx, ix.ID, post)
		return nil
	}
	// Topic cards reply under their run anchor; fall back to DM on refusal or missing anchor so no stray group card lands.
	to.NoDetour = to.ChatID != ""
	mid, err := s.botPostTo(ctx, to, reply, card, fallback, "")
	if err != nil && to.ChatID != "" && (chatRefused(err) || botcard.MessageGone(err)) {
		s.logf("bots: card for %s refused in the topic: %v; sending it to the owner", ix.ID, err)
		reply, to = "", feishuTarget{}
		mid, err = s.botPostTo(ctx, to, "", card, fallback, "")
	}
	ended := s.interactionEnded(ix)
	if err != nil {
		s.logf("bots: card for %s: %v", ix.ID, err)
		s.dropClaim(ctx, ix.ID, post)
		return err
	}
	kept, detached := false, false
	dc.mu.Lock()
	s.book(ctx, func(b chatBook) {
		thread := reply
		if tid := s.topicThreadForAnchorLocked(to.ChatID, reply); tid != "" {
			thread = tid
		}
		post.card = botCard{MessageID: mid, Ix: ix, At: b.Now(), Thread: thread, ChatID: to.ChatID}
		if post.detached { // feishuDetach took it while Feishu had not answered: it closes this message, a reconnect reopens it
			detached = true
			return
		}
		current, still := b.Card(ix.ID)
		same := still && !differentBotCardOccurrence(current.Ix, ix)
		if !same || ended { // answered or replaced while this occurrence was being posted
			if same {
				b.KeepCard(ix.ID, nil)
			}
			return
		}
		card := post.card
		b.KeepCard(ix.ID, &card)
		kept = true
	})
	dc.mu.Unlock()
	if detached {
		return nil
	}
	if !kept {
		s.botCardDone(ctx, mid, ix, i18n.T(s.botLang(ctx), "assistant-feishu_cards.handled"))
	} else if topic != nil {
		// The run was asked in a topic and the card went to the DM: the topic is told where it is.
		s.botNoteTo(ctx, topic.to, topic.reply, i18n.T(s.botLang(ctx), "assistant-feishu_cards.sent_to_dm"))
	}
	return nil
}

// dropClaim clears id's in-flight claim unless feishuDetach took it or a same-ID replacement claimed it.
func (s core) dropClaim(ctx context.Context, id string, post *botCardPost) {
	dc := &s.t.detached
	dc.mu.Lock()
	defer dc.mu.Unlock()
	if post.detached {
		return
	}
	s.book(ctx, func(b chatBook) {
		current, still := b.Card(id)
		if still && !differentBotCardOccurrence(current.Ix, post.card.Ix) {
			b.KeepCard(id, nil)
		}
	})
}

// chatRefused reports a hard hub or Feishu refusal where nothing was posted to the chat.
func chatRefused(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == assistantwire.CodeChatDenied {
		return true
	}
	return botcard.ChatRefused(err)
}

// interactionPlace chooses DM vs topic placement; DM wins when both exist or AskDirect applies.
func (s core) interactionPlace(ctx context.Context, ix proto.Interaction) (reply string, to feishuTarget, note *topicNote) {
	r := s.h.AskRoute(ctx, ix)
	private, topic := r.Private, r.Topic
	if private == nil && topic != nil && s.h.AskDirect(ctx, ix) {
		return "", feishuTarget{}, &topicNote{reply: topic.ReplyTo, to: topic.To}
	}
	switch {
	case private != nil && topic != nil:
		return private.ReplyTo, feishuTarget{}, &topicNote{reply: topic.ReplyTo, to: topic.To}
	case private != nil:
		return private.ReplyTo, feishuTarget{}, nil
	case topic != nil:
		return topic.ReplyTo, topic.To, nil
	}
	return "", feishuTarget{}, nil
}

type topicNote struct {
	reply string
	to    feishuTarget
}

// botDrives: the chat drives ix's conversation (its target now, a run on it, or a thread bound to it).
func (s core) botDrives(ctx context.Context, ix proto.Interaction) bool {
	machine, session := ix.MachineID, ix.SessionID
	r := s.h.AskRoute(ctx, ix)
	if r.Driven {
		return true
	}
	bound := false
	s.book(ctx, func(b chatBook) { bound = b.Bound(machine, session, 24*time.Hour) })
	if bound {
		return true
	}
	cur := s.botTargetFor("", "")
	if session == "" {
		return false
	}
	if cur.Kind == targetMain {
		return r.Main
	}
	return cur.MachineID == machine && cur.SessionID == session
}

func (s core) feishuInteractionDone(ix proto.Interaction, how string) {
	s.feishuInteractionEnded(ix, how, false)
}

// feishuInteractionEnded closes a card; inChat suppresses b.ended because the user replied in the conversation.
func (s core) feishuInteractionEnded(ix proto.Interaction, how string, inChat bool) {
	s.t.scopePending.Clear(ix)
	var c botCard
	ok := false
	// A card posted before a restart is in the chat's state, which book reads first.
	s.book(context.Background(), func(b chatBook) {
		c, ok = b.Card(ix.ID)
		if ok && differentBotCardOccurrence(c.Ix, ix) {
			// The terminal event belongs to an earlier same-ID occurrence. Its old
			// message must not remove or close the replacement's ledger entry.
			ok = false
			return
		}
		b.KeepCard(ix.ID, nil)
		if ok && typedAnswerable(c) && !inChat {
			b.NoteEnded(c) // a question a plain message could have answered: an option typed for it late is no new message
		}
	})
	if !ok {
		return
	}
	ids := cardMessageIDs(c, "")
	if len(ids) == 0 {
		return
	}
	if ix.Kind == "" { // the catch-up knows only what was kept of it
		ix = c.Ix
	} else if ix.TaskTitle == "" {
		ix.TaskTitle = c.Ix.TaskTitle
	}
	s.closeCardMessagesAsync(ids, ix, how)
}

// detachedCard holds a card closed on node disconnect until reconnect reopens it after closed shuts.
type detachedCard struct {
	card   botCard
	post   *botCardPost // in-flight post when the node disconnected before Feishu returned a message ID
	until  time.Time    // it may come back till then
	closed chan struct{}
}

// botCardPost tracks a card's in-flight first post in case the node disconnects before Feishu replies (#15323).
type botCardPost struct {
	done     chan struct{}
	card     botCard // set before done is shut; no message ID when the post returned none
	detached bool    // under detachedCards.mu: feishuDetach took the card, and closes it once the post returns
}

// feishuDetach: the cards ids are about to end because their node went away, or for reason. Their Feishu cards say so
// ("Ended" without a reason), and are kept for grace in case the same card comes back (#4583).
func (s core) feishuDetach(ids []string, grace time.Duration, reason string) {
	dc := &s.t.detached
	dc.mu.Lock()
	var closing []detachedCard
	s.book(context.Background(), func(b chatBook) {
		now := b.Now()
		for id, d := range dc.cards {
			if now.After(d.until) {
				delete(dc.cards, id)
			}
		}
		for _, id := range ids {
			c, ok := b.Card(id)
			var post *botCardPost
			if ok && c.MessageID == "" {
				post = dc.posting[id] // posted, its message ID not back yet: closed once it is
			}
			if !ok || (c.MessageID == "" && post == nil) {
				continue
			}
			if post != nil {
				post.detached = true
			}
			b.KeepCard(id, nil) // closed here, not again by feishuInteractionDone
			if dc.cards == nil {
				dc.cards = map[string]detachedCard{}
			}
			d := detachedCard{card: c, post: post, until: now.Add(grace), closed: make(chan struct{})}
			dc.cards[id] = d
			closing = append(closing, d)
		}
	})
	dc.mu.Unlock()
	for _, d := range closing {
		go func() {
			defer close(d.closed)
			card := d.card
			if d.post != nil {
				<-d.post.done
				card = d.post.card
			}
			ids := cardMessageIDs(card, "")
			if len(ids) == 0 { // the post returned no message: there is nothing to close
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			ended := s.h.EndedText(s.botLang(ctx), reason, "assistant-channels.ended")
			for _, mid := range ids {
				s.botCardDone(ctx, mid, card.Ix, ended)
			}
		}()
	}
}

// feishuCardBack: ix is a card back on the apps after its node, or its terminal, was (shown, not announced). Its Feishu
// card, closed when that went away, asks it again, in the same message and without a new one. A card that did not come
// back (answered, moved on, away past grace) stays closed.
func (s core) feishuCardBack(ix proto.Interaction) {
	dc := &s.t.detached
	dc.mu.Lock()
	d, ok := dc.cards[ix.ID]
	if ok && d.post != nil {
		// Its first post was in flight when the node went away: wait for the post and its close, then reopen the
		// message that post made, and only for the card's own session and generation.
		dc.mu.Unlock()
		select {
		case <-d.closed:
		case <-time.After(30 * time.Second):
			return
		}
		current, pending := s.h.AskPending(ix.ID)
		dc.mu.Lock()
		if cur, still := dc.cards[ix.ID]; !still || cur.closed != d.closed { // another reconnect took or replaced it meanwhile
			dc.mu.Unlock()
			return
		}
		d.card = d.post.card
		if pending && d.card.MessageID != "" {
			owner := d.card.Ix
			if owner.MachineID != ix.MachineID || owner.SessionID != ix.SessionID ||
				current.MachineID != ix.MachineID || current.SessionID != ix.SessionID || !current.CreatedAt.Equal(ix.CreatedAt) {
				dc.mu.Unlock()
				return // a notice for another session or an older generation must not take this message
			}
		}
		ok = pending && d.card.MessageID != ""
	} else if ok {
		owner := d.card.Ix
		if owner.MachineID != ix.MachineID || owner.SessionID != ix.SessionID ||
			(!owner.CreatedAt.IsZero() && !ix.CreatedAt.IsZero() && ix.CreatedAt.Before(owner.CreatedAt)) {
			dc.mu.Unlock()
			return // a notice for another session or an older generation must not take this message
		}
	}
	delete(dc.cards, ix.ID)
	back := false
	s.book(context.Background(), func(b chatBook) {
		if _, posted := b.Card(ix.ID); !ok || posted || b.Now().After(d.until) {
			return
		}
		deadlineNudge := d.card.DeadlineNudge
		deadlineNudge.MessageID = ""
		b.KeepCard(ix.ID, &botCard{MessageID: d.card.MessageID, Thread: d.card.Thread, ChatID: d.card.ChatID, Ix: ix, At: b.Now(),
			NudgedAt: d.card.NudgedAt, SkippedAt: d.card.SkippedAt, Tries: d.card.Tries, TriedAt: d.card.TriedAt,
			DeadlineNudge: deadlineNudge})
		back = true
	})
	dc.mu.Unlock()
	if !back {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	clearCard := func() {
		s.book(context.Background(), func(b chatBook) {
			if c, still := b.Card(ix.ID); still && c.MessageID == d.card.MessageID && !differentBotCardOccurrence(c.Ix, ix) {
				b.KeepCard(ix.ID, nil)
			}
		})
	}
	select {
	case <-d.closed:
	case <-ctx.Done():
		clearCard()
		return
	}
	if err := s.botUpdateCard(ctx, d.card.MessageID, interactionCard(s.botLang(ctx), ix, s.h.AskView(ctx, ix))); err != nil {
		s.logf("bots: reopen card %s: %v", ix.ID, err)
		clearCard()
		return
	}
	_, pending := s.h.AskStateFor(ix)
	if pending {
		if current, hasPending := s.h.AskPending(ix.ID); hasPending && differentBotCardOccurrence(current, ix) {
			pending = false
		}
	}
	closeOld := false
	s.book(ctx, func(b chatBook) {
		c, ok := b.Card(ix.ID)
		same := ok && c.MessageID == d.card.MessageID && !differentBotCardOccurrence(c.Ix, ix)
		if !same || !pending {
			closeOld = true
			if same {
				b.KeepCard(ix.ID, nil)
			}
		}
	})
	if closeOld { // answered, ended, or replaced meanwhile: it says so again
		s.botCardDone(ctx, d.card.MessageID, ix, i18n.T(s.botLang(ctx), "assistant-feishu_cards.handled"))
	}
}

func (s core) botCardDone(ctx context.Context, messageID string, ix proto.Interaction, how string) {
	s.botCardDoneIn(ctx, feishuTarget{}, messageID, ix, how)
}

func (s core) botCardDoneIn(ctx context.Context, to feishuTarget, messageID string, ix proto.Interaction, how string) {
	if err := s.botUpdateCard(ctx, messageID, s.answeredCard(ctx, ix, how)); err != nil {
		s.logf("bots: close card %s: %v", ix.ID, err)
		s.botNoteTo(ctx, to, messageID, botcard.ClosedOutcomeNote(s.botLang(ctx), how))
	}
}

// topicThreadForAnchorLocked returns the Feishu thread_id remembered for reply anchor messageID in chatID (b.mu held).
func (s core) topicThreadForAnchorLocked(chatID, messageID string) string {
	if chatID != "" && messageID != "" {
		for k, a := range s.fbot().st.Topics {
			if a != nil && a.MessageID == messageID {
				if tid, ok := strings.CutPrefix(k, chatID+"/"); ok && tid != "" {
					return tid
				}
			}
		}
	}
	return ""
}

// closeEndedBotCards closes the bot's cards whose interaction is over. Not being in pending is not enough: right
// after a restart the manager's table is empty or partial (interactions are restored, screen and Codex cards rebuilt,
// after this runs), so each is closed only once the history says it ended for good (botCardLook). One that may still
// be waiting is looked at again a little later, once (again).
func (s core) closeEndedBotCards(ctx context.Context, pending map[string]proto.Interaction, again bool) {
	if pending != nil {
		s.t.scopePending.Prune(pending)
	}
	type candidate struct {
		card     botCard
		replaced bool
	}
	var maybe []candidate
	s.book(ctx, func(b chatBook) { // cards posted before a restart are in the chat's state
		for id, card := range b.Cards() {
			current, ok := pending[id]
			replaced := ok && !card.Ix.CreatedAt.IsZero() && !current.CreatedAt.IsZero() && card.Ix.CreatedAt.Before(current.CreatedAt)
			if (!ok || replaced) && card.MessageID != "" {
				maybe = append(maybe, candidate{card: card, replaced: replaced})
			}
		}
	})
	var unsure []botCard
	for _, candidate := range maybe {
		card := candidate.card
		if candidate.replaced {
			// A live same-ID replacement proves this older posted occurrence is over;
			// its history can be pending under the replacement's occurrence instead.
			s.feishuInteractionDone(card.Ix, i18n.T(s.botLang(ctx), "assistant-channels.ended"))
			continue
		}
		switch _, waiting, over := s.botCardLook(ctx, card.Ix.ID); {
		case over:
			s.feishuInteractionDone(card.Ix, i18n.T(s.botLang(ctx), "assistant-channels.ended"))
		case !waiting:
			unsure = append(unsure, card)
		}
	}
	if again && len(unsure) > 0 {
		time.AfterFunc(s.timing("card_recheck"), func() {
			cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			s.closeEndedBotCards(cctx, nil, false)
		})
	}
}

// detachedCards are the Feishu cards closed because their node's connection ended (feishuDetach), by interaction id,
// kept for the core's resumeGrace in case the same card comes back (feishuCardBack). The chat's lock is taken inside
// mu, never the other way round.
type detachedCards struct {
	mu    sync.Mutex
	cards map[string]detachedCard
	// posting are the cards' first posts in flight, by interaction id.
	posting map[string]*botCardPost
}

// book runs f on the chat's records under the chat's lock, the state read first.
func (s core) book(ctx context.Context, f func(chatBook)) {
	b := s.fbot()
	b.mu.Lock()
	defer b.mu.Unlock()
	s.loadBotLocked(ctx)
	f(chatBook{s})
}
