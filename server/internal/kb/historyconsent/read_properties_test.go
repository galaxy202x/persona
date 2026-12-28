package historyconsent_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/kb/historyconsent"
	"pgregory.net/rapid"
)

type readParts struct {
	present          bool
	whole            bool
	personal         bool
	mine             bool
	mentions         bool
	context          int
	mentionContext   int
	ignoreBotSenders bool
	days             int
}

func (p readParts) build(rt *rapid.T) historyconsent.Read {
	flag := func(b bool) historyconsent.Flag {
		v, f := outcome.Unpack(historyconsent.ParseFlag(b))
		if f != nil {
			rt.Fatalf("ParseFlag(%v): %v", b, f)
		}
		return v
	}
	cnt := func(n int) historyconsent.Count {
		v, f := outcome.Unpack(historyconsent.ParseCount(n))
		if f != nil {
			rt.Fatalf("ParseCount(%d): %v", n, f)
		}
		return v
	}
	days, f := outcome.Unpack(historyconsent.ParseDays(p.days))
	if f != nil {
		rt.Fatalf("ParseDays(%d): %v", p.days, f)
	}
	r, f := outcome.Unpack(historyconsent.NewReadBuilder().
		Present(flag(p.present)).
		Whole(flag(p.whole)).
		Personal(flag(p.personal)).
		Mine(flag(p.mine)).
		Mentions(flag(p.mentions)).
		Context(cnt(p.context)).
		MentionContext(cnt(p.mentionContext)).
		IgnoreBotSenders(flag(p.ignoreBotSenders)).
		Days(days).
		Build())
	if f != nil {
		rt.Fatalf("ReadBuilder.Build: %v", f)
	}
	return r
}

func drawReadParts(rt *rapid.T, label string) readParts {
	return readParts{
		present:          rapid.Bool().Draw(rt, label+"_present"),
		whole:            rapid.Bool().Draw(rt, label+"_whole"),
		personal:         rapid.Bool().Draw(rt, label+"_personal"),
		mine:             rapid.Bool().Draw(rt, label+"_mine"),
		mentions:         rapid.Bool().Draw(rt, label+"_mentions"),
		context:          rapid.IntRange(0, 120).Draw(rt, label+"_ctx"),
		mentionContext:   rapid.IntRange(0, 120).Draw(rt, label+"_mctx"),
		ignoreBotSenders: rapid.Bool().Draw(rt, label+"_ignore_bots"),
		days:             rapid.IntRange(0, 4000).Draw(rt, label+"_days"),
	}
}

// widenParts monotonically widens base using only domain-valid non-shrinking mutations,
// without consulting or duplicating Read.Wider.
func widenParts(rt *rapid.T, label string, base readParts) readParts {
	out := base
	if !out.present {
		if rapid.Bool().Draw(rt, label+"_activate") {
			out.present = true
		} else {
			return out
		}
	}
	out.days += rapid.IntRange(0, 500).Draw(rt, label+"_add_days")
	if !out.whole && rapid.Bool().Draw(rt, label+"_upgrade_whole") {
		out.whole = true
		return out
	}
	if out.whole {
		// Whole reads cover any personal sub-flags; noise in unused fields may vary freely.
		out.personal = rapid.Bool().Draw(rt, label+"_whole_personal")
		out.mine = rapid.Bool().Draw(rt, label+"_whole_mine")
		out.mentions = rapid.Bool().Draw(rt, label+"_whole_mentions")
		out.ignoreBotSenders = rapid.Bool().Draw(rt, label+"_whole_bots")
		return out
	}
	if !out.mine && rapid.Bool().Draw(rt, label+"_enable_mine") {
		out.mine = true
	}
	if out.mine {
		out.context += rapid.IntRange(0, 80).Draw(rt, label+"_add_ctx")
	}
	if !out.mentions && rapid.Bool().Draw(rt, label+"_enable_mentions") {
		out.mentions = true
		out.ignoreBotSenders = rapid.Bool().Draw(rt, label+"_new_mentions_bots")
	} else if out.mentions {
		out.mentionContext += rapid.IntRange(0, 80).Draw(rt, label+"_add_mctx")
		if out.ignoreBotSenders && rapid.Bool().Draw(rt, label+"_reopen_bots") {
			out.ignoreBotSenders = false
		}
	}
	return out
}

type readVisitorSnapshot struct {
	present          historyconsent.Flag
	whole            historyconsent.Flag
	personal         historyconsent.Flag
	mine             historyconsent.Flag
	mentions         historyconsent.Flag
	context          historyconsent.Count
	mentionContext   historyconsent.Count
	ignoreBotSenders historyconsent.Flag
	days             historyconsent.Days
}

func (s *readVisitorSnapshot) VisitReadPresent(v historyconsent.Flag)         { s.present = v }
func (s *readVisitorSnapshot) VisitReadWhole(v historyconsent.Flag)           { s.whole = v }
func (s *readVisitorSnapshot) VisitReadPersonal(v historyconsent.Flag)        { s.personal = v }
func (s *readVisitorSnapshot) VisitReadMine(v historyconsent.Flag)            { s.mine = v }
func (s *readVisitorSnapshot) VisitReadMentions(v historyconsent.Flag)        { s.mentions = v }
func (s *readVisitorSnapshot) VisitReadContext(v historyconsent.Count)        { s.context = v }
func (s *readVisitorSnapshot) VisitReadMentionContext(v historyconsent.Count) { s.mentionContext = v }
func (s *readVisitorSnapshot) VisitReadIgnoreBotSenders(v historyconsent.Flag) {
	s.ignoreBotSenders = v
}
func (s *readVisitorSnapshot) VisitReadDays(v historyconsent.Days) { s.days = v }

func TestReadPreorderLawsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p1 := drawReadParts(rt, "r1")
		p2 := drawReadParts(rt, "r2")
		r1 := p1.build(rt)
		r2 := p2.build(rt)

		// Accessor consistency.
		if r1.IsRead() != p1.present || r1.IsNone() == p1.present {
			rt.Fatalf("IsRead/IsNone mismatch for present=%v", p1.present)
		}
		if r1.IsWhole() != p1.whole || r1.IsPersonal() != p1.personal || r1.IsMine() != p1.mine || r1.HasMentions() != p1.mentions {
			rt.Fatalf("boolean accessors mismatch for %+v", p1)
		}

		// Reflexivity of Covers / irreflexivity of Wider.
		if r1.Wider(r1) {
			rt.Fatalf("Wider must be irreflexive: %+v", p1)
		}
		if !r1.Covers(r1) {
			rt.Fatalf("Covers must be reflexive: %+v", p1)
		}

		// Duality between Covers and Wider.
		if r1.Covers(r2) == r2.Wider(r1) {
			rt.Fatalf("Covers/Wider duality broken for r1=%+v r2=%+v", p1, p2)
		}

		// Bottom element: any unread Read (even with noisy inactive fields) is covered by every Read
		// and covers only unread Reads.
		unreadParts := drawReadParts(rt, "unread")
		unreadParts.present = false
		unread := unreadParts.build(rt)
		if unread.Wider(r1) || !r1.Covers(unread) {
			rt.Fatalf("unread must never widen any read: unread=%+v r1=%+v", unreadParts, p1)
		}
		if unread.Covers(r1) != r1.IsNone() {
			rt.Fatalf("unread.Covers(r1) = %v, want %v (r1=%+v)", unread.Covers(r1), r1.IsNone(), p1)
		}

		// Constructive transitivity chain: base <= mid <= top must always satisfy Covers transitively.
		midParts := widenParts(rt, "mid", p1)
		topParts := widenParts(rt, "top", midParts)
		mid := midParts.build(rt)
		top := topParts.build(rt)
		if !mid.Covers(r1) {
			rt.Fatalf("monotone widening failed mid.Covers(base): base=%+v mid=%+v", p1, midParts)
		}
		if !top.Covers(mid) {
			rt.Fatalf("monotone widening failed top.Covers(mid): mid=%+v top=%+v", midParts, topParts)
		}
		if !top.Covers(r1) {
			rt.Fatalf("Covers transitivity violated: base=%+v mid=%+v top=%+v", p1, midParts, topParts)
		}
		// Contrapositive: if a widens c, then for any intermediate b either a widens b or b widens c.
		p3 := drawReadParts(rt, "r3")
		r3 := p3.build(rt)
		if r1.Wider(r3) && !r1.Wider(r2) && !r2.Wider(r3) {
			rt.Fatalf("Covers transitivity contrapositive violated: r1=%+v r2=%+v r3=%+v", p1, p2, p3)
		}
	})
}

func TestReadCappedLawsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		parts := drawReadParts(rt, "r")
		r := parts.build(rt)
		b1Raw := rapid.IntRange(0, 5000).Draw(rt, "b1")
		b2Raw := rapid.IntRange(0, 5000).Draw(rt, "b2")
		b1, _ := outcome.Unpack(historyconsent.ParseDays(b1Raw))
		b2, _ := outcome.Unpack(historyconsent.ParseDays(b2Raw))
		zeroDays, _ := outcome.Unpack(historyconsent.ParseDays(0))

		// Zero cap is identity.
		if r.Capped(zeroDays) != r {
			rt.Fatalf("Capped(0) mutated read: %+v", parts)
		}

		c1 := r.Capped(b1)
		c2 := r.Capped(b2)

		// Capping never widens and is idempotent.
		if c1.Wider(r) || !r.Covers(c1) {
			rt.Fatalf("Capped(%d) widened read %+v", b1Raw, parts)
		}
		if c1.Capped(b1) != c1 {
			rt.Fatalf("Capped(%d) is not idempotent for %+v", b1Raw, parts)
		}

		// Commutativity of successive caps.
		if c1.Capped(b2) != c2.Capped(b1) {
			rt.Fatalf("Capped(%d).Capped(%d) != Capped(%d).Capped(%d) for %+v", b1Raw, b2Raw, b2Raw, b1Raw, parts)
		}

		// Monotonicity for positive caps: a smaller positive cap is always covered by a larger cap.
		loRaw := rapid.IntRange(1, 5000).Draw(rt, "cap_lo")
		hiRaw := rapid.IntRange(loRaw, 5000).Draw(rt, "cap_hi")
		loCap, _ := outcome.Unpack(historyconsent.ParseDays(loRaw))
		hiCap, _ := outcome.Unpack(historyconsent.ParseDays(hiRaw))
		if !r.Capped(hiCap).Covers(r.Capped(loCap)) {
			rt.Fatalf("smaller cap not covered by larger cap: lo=%d hi=%d r=%+v", loRaw, hiRaw, parts)
		}

		// Non-horizon fields are untouched by Capped.
		var before, after readVisitorSnapshot
		r.Accept(&before)
		c1.Accept(&after)
		if before.present != after.present || before.whole != after.whole ||
			before.personal != after.personal || before.mine != after.mine ||
			before.mentions != after.mentions || before.context != after.context ||
			before.mentionContext != after.mentionContext || before.ignoreBotSenders != after.ignoreBotSenders {
			rt.Fatalf("Capped altered non-horizon fields: before=%+v after=%+v", before, after)
		}
	})
}

func TestReadDimensionMonotonicityRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := drawReadParts(rt, "base")
		base.present = true
		base.whole = false
		baseRead := base.build(rt)

		delta := rapid.IntRange(1, 200).Draw(rt, "delta")

		// Longer horizon always widens a present read.
		longer := base
		longer.days += delta
		longerRead := longer.build(rt)
		if !longerRead.Wider(baseRead) || baseRead.Wider(longerRead) {
			rt.Fatalf("longer days must strictly widen: base=%+v longer=%+v", base, longer)
		}

		// Upgrading to whole at the same horizon always strictly widens a non-whole read.
		whole := base
		whole.whole = true
		wholeRead := whole.build(rt)
		if !wholeRead.Wider(baseRead) || baseRead.Wider(wholeRead) {
			rt.Fatalf("whole upgrade must strictly widen: base=%+v whole=%+v", base, whole)
		}

		// Once whole, personal sub-fields do not cause widening at the same horizon.
		wholeAlt := whole
		wholeAlt.mine = !whole.mine
		wholeAlt.mentions = !whole.mentions
		wholeAlt.ignoreBotSenders = !whole.ignoreBotSenders
		wholeAlt.context += delta
		wholeAlt.mentionContext += delta
		wholeAltRead := wholeAlt.build(rt)
		if wholeAltRead.Wider(wholeRead) || wholeRead.Wider(wholeAltRead) {
			rt.Fatalf("whole reads with equal days must be mutually equivalent: %+v vs %+v", whole, wholeAlt)
		}

		// Mine context widens strictly iff Mine is enabled.
		moreCtx := base
		moreCtx.context += delta
		moreCtxRead := moreCtx.build(rt)
		if base.mine {
			if !moreCtxRead.Wider(baseRead) || baseRead.Wider(moreCtxRead) {
				rt.Fatalf("increasing mine context must strictly widen when mine=true: %+v", base)
			}
		} else {
			if moreCtxRead.Wider(baseRead) || baseRead.Wider(moreCtxRead) {
				rt.Fatalf("mine context must be inert when mine=false: %+v", base)
			}
		}

		// Mention context and bot-sender filter widen iff Mentions is enabled.
		moreMCtx := base
		moreMCtx.mentionContext += delta
		moreMCtxRead := moreMCtx.build(rt)
		if base.mentions {
			if !moreMCtxRead.Wider(baseRead) || baseRead.Wider(moreMCtxRead) {
				rt.Fatalf("increasing mention context must strictly widen when mentions=true: %+v", base)
			}
		} else {
			if moreMCtxRead.Wider(baseRead) || baseRead.Wider(moreMCtxRead) {
				rt.Fatalf("mention context must be inert when mentions=false: %+v", base)
			}
		}

		filtered := base
		filtered.ignoreBotSenders = true
		open := base
		open.ignoreBotSenders = false
		filteredRead := filtered.build(rt)
		openRead := open.build(rt)
		if filteredRead.Wider(openRead) {
			rt.Fatalf("enabling ignoreBotSenders must never widen: %+v", base)
		}
		if openRead.Wider(filteredRead) != base.mentions {
			rt.Fatalf("disabling ignoreBotSenders widen=%v, want mentions=%v for %+v", openRead.Wider(filteredRead), base.mentions, base)
		}
	})
}
