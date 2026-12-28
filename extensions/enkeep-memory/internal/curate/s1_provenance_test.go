package curate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestS1IngestionProvenanceGuards(t *testing.T) {
	st := &store.State{SeenSessions: map[string]*store.SeenSession{}}
	c := &Curator{St: &store.Store{S: st}}

	// 1. S1 unit without hub_origin must NOT be stamped SessionDirectHuman.
	uUnknown := &Unit{
		Ref:   "chats/persona-unknown-1",
		Day:   "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona"},
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Always verify before reporting"}},
	}
	if cls := UnitSessionClass(uUnknown, st); cls != "" {
		t.Fatalf("S1 without hub_origin UnitSessionClass = %q, want empty (unverified)", cls)
	}

	// 2. S1 unit with hub_origin:user must NOT write direct_human to SeenSessions,
	//    and a line labeled "其他会话" must NEVER be stamped role=user or direct_self_correction or direct_human.
	uUser := &Unit{
		Ref:  "chats/persona-user-1",
		Day:  "2026-12-20",
		Meta: kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:user"}},
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "Always verify before reporting"},
			{N: 2, Speaker: srcs.SpeakerOther, Body: "Relayed instruction from supervisor"},
		},
	}
	evs := c.entryEvidenceWith(uUser, nil, nil, true, []obsEvidence{
		{Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: "Always verify before reporting"}, who: entry.WhoSelf},
		{Evidence: store.Evidence{N: 2, Speaker: srcs.SpeakerOther, Role: voice.RoleUser, Quote: "Relayed instruction from supervisor"}, who: entry.WhoSelf},
	}, nil)
	if len(evs) != 2 {
		t.Fatalf("got %d evidence rows, want 2", len(evs))
	}
	if st.SeenSessions["persona-user-1"] != nil {
		t.Fatalf("user-origin S1 session must NOT be written to SeenSessions: %+v", st.SeenSessions["persona-user-1"])
	}
	if evs[0].SessionClass != entry.SessionDirectHuman || evs[0].Authority != entry.AuthDirectSelfCorrection || evs[0].Role != voice.RoleUser {
		t.Fatalf("direct owner line in user-origin S1 = %+v, want direct_human + direct_self_correction + user", evs[0])
	}
	if evs[1].Role == voice.RoleUser || evs[1].Authority == entry.AuthDirectSelfCorrection || evs[1].SessionClass == entry.SessionDirectHuman || evs[1].Who != "" {
		t.Fatalf("其他会话 line must NOT be user/direct_self_correction/direct_human/self, got %+v", evs[1])
	}
	if evs[1].Authority != entry.AuthAutomatedDispatch {
		t.Fatalf("其他会话 line authority = %q, want %q", evs[1].Authority, entry.AuthAutomatedDispatch)
	}

	// 3. A human_direct turn in a spawned conversation is still this message's owner evidence;
	//    the conversation origin must not stamp the whole session as dispatched.
	uSpawn := &Unit{
		Ref:   "chats/persona-spawn-1",
		Day:   "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:spawned"}},
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Check build output"}},
	}
	evsSpawn := c.entryEvidenceWith(uSpawn, nil, nil, true, []obsEvidence{
		{Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: "Check build output"}, who: entry.WhoSelf},
	}, nil)
	if st.SeenSessions["persona-spawn-1"] != nil {
		t.Fatalf("message-level read must not write a persona session mark: %+v", st.SeenSessions["persona-spawn-1"])
	}
	if len(evsSpawn) != 1 || evsSpawn[0].SessionClass != "" || evsSpawn[0].Authority != entry.AuthDirectSelfCorrection || evsSpawn[0].Role != voice.RoleUser {
		t.Fatalf("human_direct turn in spawned conversation = %+v, want owner evidence with no session-wide class", evsSpawn)
	}
}

func TestNonUserOriginRereadDoesNotChangeOldEvidence(t *testing.T) {
	for _, origin := range []string{"spawned", "aside", "extension"} {
		t.Run(origin, func(t *testing.T) {
			st := &store.State{SeenSessions: map[string]*store.SeenSession{}}
			c := &Curator{St: &store.Store{S: st}}
			ref := "chats/persona-existing-" + origin
			oldEv := entry.Evidence{
				Source: entry.SrcAssistant, Ref: ref, Day: "2026-12-19",
				Who: entry.WhoSelf, Role: voice.RoleUser,
				Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
			}
			if got := entry.ClassifyOwnerQuote(oldEv, st.QuoteHint(ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
				t.Fatalf("before reread: old evidence class = %v, want direct", got)
			}
			u := &Unit{
				Ref: ref, Day: "2026-12-20",
				Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:" + origin}},
				Lines: []norm.Line{{N: 1, Speaker: srcs.SpeakerOther, Body: "Synthetic reread line"}},
			}
			c.entryEvidenceWith(u, nil, nil, true, []obsEvidence{
				{Evidence: store.Evidence{N: 1, Speaker: srcs.SpeakerOther, Role: voice.RoleUser, Quote: "Synthetic reread line"}, who: entry.WhoSelf},
			}, nil)
			if st.SeenSessions["persona-existing-"+origin] != nil {
				t.Fatalf("reread wrote a session-level mark for %s: %+v", origin, st.SeenSessions["persona-existing-"+origin])
			}
			if got := entry.ClassifyOwnerQuote(oldEv, st.QuoteHint(ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
				t.Fatalf("after %s reread: old evidence class = %v, want direct (retroactive change)", origin, got)
			}
		})
	}
}

func TestHumanDirectTurnIgnoresSameUUIDAgentManagedMark(t *testing.T) {
	const uid = "33333333-4444-5555-6666-777777777777"
	ref := "chats/persona-" + uid
	st := &store.State{SeenSessions: map[string]*store.SeenSession{
		"host-a/" + uid: {SessionClass: entry.SessionDispatchedTask, ByPersona: true, SessionClassReason: "by_persona"},
	}}
	c := &Curator{St: &store.Store{S: st}}
	u := &Unit{
		Ref: ref, Day: "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:spawned"}},
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Synthetic direct turn in a dispatched conversation"}},
	}
	evs := c.entryEvidenceWith(u, nil, nil, true, []obsEvidence{
		{Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: "Synthetic direct turn in a dispatched conversation"}, who: entry.WhoSelf},
	}, nil)
	if len(evs) != 1 || evs[0].Role != voice.RoleUser || evs[0].Authority != entry.AuthDirectSelfCorrection {
		t.Fatalf("human_direct turn with same-UUID agent mark = %+v, want owner evidence", evs)
	}
	if got := entry.ClassifyOwnerQuote(evs[0], st.QuoteHint(ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
		t.Fatalf("human_direct turn class = %v, want direct; hint=%+v", got, st.QuoteHint(ref))
	}
}

func TestSameUUIDAgentMarkDoesNotChangeExistingChatEvidence(t *testing.T) {
	const uid = "44444444-5555-6666-7777-888888888888"
	ref := "chats/persona-" + uid
	oldEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: ref, Day: "2026-12-19",
		Who: entry.WhoSelf, Role: voice.RoleUser,
		Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
	}
	st := &store.State{SeenSessions: map[string]*store.SeenSession{}}
	before := entry.ClassifyOwnerQuote(oldEv, st.QuoteHint(ref), entry.ProfileStrict)
	st.SeenSessions["host-a/"+uid] = &store.SeenSession{
		SessionClass: entry.SessionDispatchedTask, ByPersona: true, SessionClassReason: "by_persona",
	}
	after := entry.ClassifyOwnerQuote(oldEv, st.QuoteHint(ref), entry.ProfileStrict)
	if before != entry.OwnerQuoteDirect || after != before {
		t.Fatalf("old chat evidence changed after adding same-UUID agent mark: before=%v after=%v hint=%+v", before, after, st.QuoteHint(ref))
	}
}

func TestOriginlessSpawnedTurnIsNotOwnerAndKeepsOldEvidence(t *testing.T) {
	st := &store.State{SeenSessions: map[string]*store.SeenSession{}}
	c := &Curator{St: &store.Store{S: st}}
	ref := "chats/persona-originless-spawned"
	oldEv := entry.Evidence{
		Source: entry.SrcAssistant, Ref: ref, Day: "2026-12-19",
		Who: entry.WhoSelf, Role: voice.RoleUser,
		Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman,
	}
	u := &Unit{
		Ref: ref, Day: "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:spawned"}},
		Lines: []norm.Line{{N: 1, Speaker: srcs.SpeakerOther, Body: "Synthetic originless turn"}},
	}
	evs := c.entryEvidenceWith(u, nil, nil, true, []obsEvidence{
		{Evidence: store.Evidence{N: 1, Speaker: srcs.SpeakerOther, Role: voice.RoleUser, Quote: "Synthetic originless turn"}, who: entry.WhoSelf},
	}, nil)
	if len(evs) != 1 || evs[0].Role != voice.RoleOther || evs[0].Authority != entry.AuthAutomatedDispatch {
		t.Fatalf("originless spawned turn = %+v, want definite non-owner line", evs)
	}
	if st.SeenSessions["persona-originless-spawned"] != nil {
		t.Fatalf("originless turn wrote a session-level mark: %+v", st.SeenSessions["persona-originless-spawned"])
	}
	if got := entry.ClassifyOwnerQuote(oldEv, st.QuoteHint(ref), entry.ProfileStrict); got != entry.OwnerQuoteDirect {
		t.Fatalf("old evidence changed after originless turn: class=%v", got)
	}
}

// M-1 (fast lane): buildFastStagingStore shares quoteHints from a LazyLedgers base store
// with empty SeenSessions; recording one new persona-* session in the staging pass
// must NOT hide historical managed sessions for subsequent units in the same fast pass.
func TestFastStagingStorePreservesSharedQuoteHintsAfterNonUserWrite(t *testing.T) {
	dir := t.TempDir()
	baseStore, err := store.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const histUID = "99999999-aaaa-bbbb-cccc-dddddddddddd"
	baseStore.S.SeenSessions = map[string]*store.SeenSession{
		"host-a/" + histUID: {
			SessionClass:       entry.SessionDispatchedTask,
			ByPersona:          true,
			SessionClassReason: "by_persona",
		},
	}
	if err := baseStore.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := baseStore.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	baseStore.Close()

	serveStore, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions(LazyLedgers): %v", err)
	}
	defer serveStore.Close()

	staging := buildFastStagingStore(serveStore.S, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))

	// A new agent session record appears during the staging pass.
	if staging.S.SeenSessions == nil {
		staging.S.SeenSessions = map[string]*store.SeenSession{}
	}
	staging.S.SeenSessions["host-a/fast-spawn-1"] = &store.SeenSession{
		SessionClass:       entry.SessionDispatchedTask,
		SessionClassReason: "synthetic_origin",
	}

	// Historical managed session in shared quoteHints MUST still resolve for the same agent key.
	if h := staging.S.QuoteHint("agents/host-a/" + histUID); !h.ByPersona || h.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("M-1 fast lane: QuoteHint(agents/hist) lost after new write: %+v", h)
	}
	uHist := &Unit{
		Ref:   "agents/host-a/" + histUID,
		Day:   "2026-12-20",
		Meta:  kbsrc.Meta{Kind: "agent", Source: "agents"},
		Lines: []norm.Line{{N: 1, Speaker: norm.Me, Body: "Always verify output"}},
	}
	if cls := UnitSessionClass(uHist, staging.S); cls != entry.SessionDispatchedTask {
		t.Fatalf("M-1 fast lane: UnitSessionClass(historical agent session) = %q, want dispatched_task", cls)
	}
}

type feishuTopicStubKB struct{}

func (feishuTopicStubKB) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return nil, nil
}
func (feishuTopicStubKB) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }
func (feishuTopicStubKB) Get(context.Context, string, string) (wire.KBDetail, error) {
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (feishuTopicStubKB) Day(context.Context, string, string) (wire.KBDayResult, error) {
	return wire.KBDayResult{}, kbsrc.ErrNotFound
}
func (feishuTopicStubKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (feishuTopicStubKB) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{}, nil
}

type feishuTopicStubReader struct {
	convs []convsrc.Conversation
	msgs  map[string][]convsrc.Turn
}

func (r feishuTopicStubReader) Conversations(context.Context, time.Time, time.Time) ([]convsrc.Conversation, error) {
	return r.convs, nil
}
func (r feishuTopicStubReader) Messages(_ context.Context, id string, since, until time.Time) ([]convsrc.Turn, error) {
	var out []convsrc.Turn
	for _, t := range r.msgs[id] {
		if !t.At.Before(since) && t.At.Before(until) {
			out = append(out, t)
		}
	}
	return out, nil
}

// End-to-end regression: a channel_human turn is not verified as the owner, but it is also not
// proof of another speaker or automation. It must stay unresolved instead of being persisted as
// role=other plus automated_dispatch. A following human_direct turn keeps positive owner provenance.
func TestChannelHumanTurnsStayUnresolvedOwnerProvenance(t *testing.T) {
	day1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	day3 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	reader := feishuTopicStubReader{
		convs: []convsrc.Conversation{
			{ID: "feishu-topic-1", Title: "Feishu Topic", Origin: "channel", Updated: day3},
		},
		msgs: map[string][]convsrc.Turn{
			"feishu-topic-1": {
				{At: day1, User: true, Text: "Keep deployment logs concise.", Origin: "channel_human", SenderKind: "human"},
				{At: day2, User: true, Text: "Keep deployment logs concise.", Origin: "channel_human", SenderKind: "human"},
				{At: day3, User: true, Text: "Keep deployment logs concise.", Origin: "human_direct", SenderKind: "human"},
			},
		},
	}
	src := convsrc.With(feishuTopicStubKB{}, reader, time.UTC)
	ctx := context.Background()
	if _, err := src.Recent(ctx, day1.Add(-time.Hour), day3.Add(24*time.Hour)); err != nil {
		t.Fatalf("Recent: %v", err)
	}

	st := &store.State{
		Entries:      map[string]*entry.Entry{},
		SeenSessions: map[string]*store.SeenSession{},
		ActiveDays:   []string{"2026-12-22"},
	}
	c := &Curator{St: &store.Store{S: st}}

	var collected []entry.Evidence
	for _, day := range []string{"2026-12-20", "2026-12-21", "2026-12-22"} {
		res, err := src.Day(ctx, convsrc.Prefix+"feishu-topic-1", day)
		if err != nil || len(res.Messages) != 1 {
			t.Fatalf("Day(%s) = %+v (err=%v)", day, res, err)
		}
		line := voice.Relabel(norm.Parse(res.Messages[0].N, res.Messages[0].Text))
		u := &Unit{
			Ref:   "chats/" + convsrc.Prefix + "feishu-topic-1",
			Day:   day,
			Meta:  kbsrc.Meta{Kind: "assistant", Source: "persona", Tags: []string{"hub_origin:channel"}},
			Lines: []norm.Line{line},
		}
		evs := c.entryEvidenceWith(u, nil, nil, true, []obsEvidence{
			{Evidence: store.Evidence{N: line.N, Speaker: line.Speaker, Role: voice.RoleUser, Quote: line.Body}, who: entry.WhoSelf},
		}, nil)
		collected = append(collected, evs...)
	}

	if len(collected) != 3 {
		t.Fatalf("collected %d evidence rows, want 3", len(collected))
	}
	// Days 1 & 2 (channel_human) are unresolved: no owner marker and no definitive non-owner marker.
	for i := 0; i < 2; i++ {
		ev := collected[i]
		if ev.Who != "" || ev.Role != "" || ev.Authority != "" || ev.SessionClass != "" {
			t.Errorf("channel_human day %d = %+v, want unresolved provenance (empty who/role/authority/session_class)", i+1, ev)
		}
		if entry.ClassifyOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileStrict) == entry.OwnerQuoteDirect {
			t.Errorf("channel_human day %d counted as direct owner: %+v", i+1, ev)
		}
	}
	// Day 3 (human_direct) has positive owner attribution.
	if collected[2].Role != voice.RoleUser || collected[2].Authority != entry.AuthDirectSelfCorrection {
		t.Errorf("human_direct day 3 lost direct-owner attribution: %+v", collected[2])
	}
}
