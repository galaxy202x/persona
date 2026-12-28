package historyconsent_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/kb/historyconsent"
	"pgregory.net/rapid"
)

type planSnapshot struct {
	id          historyconsent.SourceID
	generatedAt instant.Instant
	approved    bool
	approvedAt  instant.Instant
	chats       []planChatSnapshot
	approvals   map[historyconsent.ChatID]historyconsent.Read
	approvalSeq []historyconsent.ChatID
	hasUnlisted bool
	unlisted    historyconsent.Read
}

func snapshotPlan(p historyconsent.Plan) planSnapshot {
	s := planSnapshot{approvals: map[historyconsent.ChatID]historyconsent.Read{}}
	p.Accept(&s)
	return s
}

func (s *planSnapshot) VisitPlanID(id historyconsent.SourceID)  { s.id = id }
func (s *planSnapshot) VisitPlanGeneratedAt(at instant.Instant) { s.generatedAt = at }
func (s *planSnapshot) VisitPlanApprovedAt(at instant.Instant)  { s.approved = true; s.approvedAt = at }
func (s *planSnapshot) VisitPlanNotApproved()                   { s.approved = false }
func (s *planSnapshot) VisitPlanApprovedUnlisted(r historyconsent.Read) {
	s.hasUnlisted = true
	s.unlisted = r
}
func (s *planSnapshot) VisitPlanNoApprovedUnlisted() { s.hasUnlisted = false }
func (s *planSnapshot) VisitPlanChat(c historyconsent.PlanChat) {
	var cs planChatSnapshot
	c.Accept(&cs)
	s.chats = append(s.chats, cs)
}
func (s *planSnapshot) VisitPlanApproval(id historyconsent.ChatID, r historyconsent.Read) {
	s.approvals[id] = r
	s.approvalSeq = append(s.approvalSeq, id)
}

type wideningSnapshot struct {
	count    historyconsent.Count
	unlisted historyconsent.Flag
}

func (w *wideningSnapshot) VisitWideningCount(c historyconsent.Count)   { w.count = c }
func (w *wideningSnapshot) VisitWideningUnlisted(f historyconsent.Flag) { w.unlisted = f }

func measureWidening(p historyconsent.Plan, now historyconsent.CurrentReads) wideningSnapshot {
	var ws wideningSnapshot
	p.VisitWidening(now, &ws)
	return ws
}

type eventKind int

const (
	eventNone eventKind = iota
	eventRegenerated
	eventApproved
	eventRevoked
)

type decisionRecord struct {
	plan   historyconsent.Plan
	events []eventKind
	at     instant.Instant
}

func (d *decisionRecord) VisitDecidedPlan(p historyconsent.Plan) { d.plan = p }
func (d *decisionRecord) VisitEvent(e historyconsent.Event)      { e.Accept(d) }
func (d *decisionRecord) VisitRegenerated(at instant.Instant) {
	d.events = append(d.events, eventRegenerated)
	d.at = at
}
func (d *decisionRecord) VisitApproved(at instant.Instant) {
	d.events = append(d.events, eventApproved)
	d.at = at
}
func (d *decisionRecord) VisitRevoked() {
	d.events = append(d.events, eventRevoked)
}

func decideMust(rt *rapid.T, p historyconsent.Plan, cmd historyconsent.Command) decisionRecord {
	dec, f := outcome.Unpack(historyconsent.Decide(p, cmd))
	if f != nil {
		rt.Fatalf("Decide failed: %v", f)
	}
	var rec decisionRecord
	dec.Accept(&rec)
	return rec
}

func rapidChatID(rt *rapid.T, raw string) historyconsent.ChatID {
	v, f := outcome.Unpack(historyconsent.ParseChatID(raw))
	if f != nil {
		rt.Fatalf("ParseChatID(%q): %v", raw, f)
	}
	return v
}

func rapidPlanChat(rt *rapid.T, rawID, name, kind string, muted, bot bool, est int, filing string) historyconsent.PlanChat {
	id := rapidChatID(rt, rawID)
	n, _ := outcome.Unpack(historyconsent.ParseChatName(name))
	k, _ := outcome.Unpack(historyconsent.ParseChatKind(kind))
	m, _ := outcome.Unpack(historyconsent.ParseFlag(muted))
	b, _ := outcome.Unpack(historyconsent.ParseFlag(bot))
	c, _ := outcome.Unpack(historyconsent.ParseCount(est))
	fl, _ := outcome.Unpack(historyconsent.ParseFiling(filing))
	pc, f := outcome.Unpack(historyconsent.NewPlanChatBuilder(id).Name(n).Kind(k).Muted(m).Bot(b).Estimate(c).FiledAs(fl).Build())
	if f != nil {
		rt.Fatalf("PlanChatBuilder.Build(%q): %v", rawID, f)
	}
	return pc
}

func shuffleCopy[T any](rt *rapid.T, label string, in []T) []T {
	out := slices.Clone(in)
	for i := len(out) - 1; i > 0; i-- {
		j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("%s_%d", label, i))
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func TestWideningPermutationAndNoiseInvarianceRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		src, _ := outcome.Unpack(historyconsent.ParseSourceID("src-main"))
		nChats := rapid.IntRange(1, 7).Draw(rt, "n_chats")
		chats := make([]historyconsent.PlanChat, 0, nChats)
		chatIDs := make([]historyconsent.ChatID, 0, nChats)
		approvals := make([]historyconsent.Approval, 0, nChats)
		currentItems := make([]historyconsent.ChatRead, 0, nChats)

		for i := 0; i < nChats; i++ {
			rawID := fmt.Sprintf("chat-%d", i)
			id := rapidChatID(rt, rawID)
			chatIDs = append(chatIDs, id)
			chats = append(chats, rapidPlanChat(rt, rawID, fmt.Sprintf("Room %d", i), "group", false, false, i*10, ""))
			if rapid.Bool().Draw(rt, fmt.Sprintf("has_app_%d", i)) {
				ar := drawReadParts(rt, fmt.Sprintf("app_%d", i)).build(rt)
				approvals = append(approvals, historyconsent.NewApproval(id, ar))
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("has_cur_%d", i)) {
				cr := drawReadParts(rt, fmt.Sprintf("cur_%d", i)).build(rt)
				currentItems = append(currentItems, historyconsent.NewChatRead(id, cr))
			}
		}

		unlistedCur := drawReadParts(rt, "unlisted_cur").build(rt)
		var unlistedApp opt.Option[historyconsent.Read]
		if rapid.Bool().Draw(rt, "has_unlisted_app") {
			unlistedApp = opt.Some(drawReadParts(rt, "unlisted_app").build(rt))
		} else {
			unlistedApp = opt.None[historyconsent.Read]()
		}

		tGen := instant.At(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
		tApp := instant.At(time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))

		plan, f := outcome.Unpack(historyconsent.RestorePlan(
			src,
			historyconsent.NewPlanTimes(tGen, opt.Some(tApp)),
			chats,
			historyconsent.NewPlanConsent(approvals, unlistedApp),
		))
		if f != nil {
			rt.Fatalf("RestorePlan: %v", f)
		}

		baseReads := historyconsent.NewCurrentReads(currentItems, unlistedCur)
		baseWidening := measureWidening(plan, baseReads)

		// 1. Shuffling CurrentReads.items preserves exact Widening output.
		shuffledReads := historyconsent.NewCurrentReads(shuffleCopy(rt, "perm_reads", currentItems), unlistedCur)
		if got := measureWidening(plan, shuffledReads); got != baseWidening {
			rt.Fatalf("shuffling CurrentReads changed Widening: got %+v, want %+v", got, baseWidening)
		}

		// 2. Adding unrelated chats (including case-only variants and cross-source ids with whole reads)
		// never affects Widening or recorded approvals.
		noiseCount := rapid.IntRange(1, 5).Draw(rt, "noise_count")
		noisyItems := slices.Clone(currentItems)
		for i := 0; i < noiseCount; i++ {
			var noiseID string
			if i == 0 {
				noiseID = "CHAT-0" // case variant of chat-0 must stay isolated
			} else {
				noiseID = fmt.Sprintf("other-session-%d", i)
			}
			wideNoise := readParts{present: true, whole: true, days: 9999}.build(rt)
			noisyItems = append(noisyItems, historyconsent.NewChatRead(rapidChatID(rt, noiseID), wideNoise))
		}
		noisyReads := historyconsent.NewCurrentReads(shuffleCopy(rt, "perm_noisy", noisyItems), unlistedCur)
		if got := measureWidening(plan, noisyReads); got != baseWidening {
			rt.Fatalf("unrelated chat reads changed Widening: got %+v, want %+v", got, baseWidening)
		}

		// 3. Shuffling Plan.chats and Plan.approvals preserves exact Widening output.
		permPlan, f := outcome.Unpack(historyconsent.RestorePlan(
			src,
			historyconsent.NewPlanTimes(tGen, opt.Some(tApp)),
			shuffleCopy(rt, "perm_chats", chats),
			historyconsent.NewPlanConsent(shuffleCopy(rt, "perm_apps", approvals), unlistedApp),
		))
		if f != nil {
			rt.Fatalf("RestorePlan(permuted): %v", f)
		}
		if got := measureWidening(permPlan, baseReads); got != baseWidening {
			rt.Fatalf("shuffling plan chats/approvals changed Widening: got %+v, want %+v", got, baseWidening)
		}

		// 4. Missing unlisted approval fails closed whenever current unlisted reads anything.
		if unlistedApp.IsNone() {
			wantUnlisted := historyconsent.FlagOff()
			if unlistedCur.IsRead() {
				wantUnlisted = historyconsent.FlagOn()
			}
			if baseWidening.unlisted != wantUnlisted {
				rt.Fatalf("missing unlisted approval must fail closed: got %v, want %v", baseWidening.unlisted, wantUnlisted)
			}
		}

		// 5. Self-consistency after Approve: approving noisyReads records ONLY listed present chats
		// and yields zero widening against both baseReads and noisyReads.
		approved := decideMust(rt, plan, historyconsent.NewApproveCommand(noisyReads, tApp))
		if len(approved.events) != 1 || approved.events[0] != eventApproved {
			rt.Fatalf("expected single approved event, got %v", approved.events)
		}
		appSnap := snapshotPlan(approved.plan)
		for cid := range appSnap.approvals {
			if !slices.Contains(chatIDs, cid) {
				rt.Fatalf("Approve leaked unrelated chat %v into plan approvals", cid)
			}
		}
		zeroCount, _ := outcome.Unpack(historyconsent.ParseCount(0))
		for _, probe := range []historyconsent.CurrentReads{baseReads, noisyReads} {
			w := measureWidening(approved.plan, probe)
			if w.count != zeroCount || w.unlisted != historyconsent.FlagOff() {
				rt.Fatalf("freshly approved plan unexpectedly widened on its own reads: %+v", w)
			}
		}

		// 6. Cross-scope isolation: widening only unlisted flips unlisted without touching listed count.
		widerUnlisted := readParts{present: true, whole: true, days: 99999}.build(rt)
		unlistedOnlyProbe := historyconsent.NewCurrentReads(currentItems, widerUnlisted)
		wUnlisted := measureWidening(approved.plan, unlistedOnlyProbe)
		if wUnlisted.count != zeroCount || wUnlisted.unlisted != historyconsent.FlagOn() {
			rt.Fatalf("unlisted-only widening leaked into count or missed unlisted: %+v", wUnlisted)
		}

		// Widening a single listed chat increments count to 1 and keeps unlisted off.
		targetIdx := rapid.IntRange(0, nChats-1).Draw(rt, "widen_idx")
		targetID := chatIDs[targetIdx]
		hugeRead := readParts{present: true, whole: true, days: 99999}.build(rt)
		updatedItems := make([]historyconsent.ChatRead, 0, nChats)
		replaced := false
		for _, cid := range chatIDs {
			if cid == targetID {
				updatedItems = append(updatedItems, historyconsent.NewChatRead(cid, hugeRead))
				replaced = true
				continue
			}
			if r, ok := appSnap.approvals[cid]; ok {
				updatedItems = append(updatedItems, historyconsent.NewChatRead(cid, r))
			}
		}
		if !replaced {
			rt.Fatal("target chat was not replaced")
		}
		oneCount, _ := outcome.Unpack(historyconsent.ParseCount(1))
		wSingle := measureWidening(approved.plan, historyconsent.NewCurrentReads(updatedItems, unlistedCur))
		if wSingle.count != oneCount || wSingle.unlisted != historyconsent.FlagOff() {
			rt.Fatalf("single-chat widening expected count=1 unlisted=false, got %+v", wSingle)
		}
	})
}

func TestPlanApproveRevokeIdempotencyAndRegenerateRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		src, _ := outcome.Unpack(historyconsent.ParseSourceID("chat-src"))
		t0 := instant.At(time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC))
		t1 := instant.At(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC))
		t2 := instant.At(time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC))

		baseN := rapid.IntRange(1, 5).Draw(rt, "base_n")
		initial := make([]historyconsent.PlanChat, 0, baseN)
		for i := 0; i < baseN; i++ {
			initial = append(initial, rapidPlanChat(rt, fmt.Sprintf("c-%d", i), fmt.Sprintf("Initial %d", i), "dm", false, false, i, ""))
		}

		p0 := historyconsent.NewPlan(src)
		reg1 := decideMust(rt, p0, historyconsent.NewRegenerateCommand(initial, t0))
		if len(reg1.events) != 1 || reg1.events[0] != eventRegenerated || !reg1.at.Equal(t0) {
			rt.Fatalf("regenerate event mismatch: %+v", reg1)
		}
		if reg1.plan.IsApproved() {
			rt.Fatal("regenerated fresh plan must remain unapproved")
		}

		// Approve initial chats.
		var readsSlice []historyconsent.ChatRead
		for i := 0; i < baseN; i++ {
			r := drawReadParts(rt, fmt.Sprintf("init_read_%d", i)).build(rt)
			readsSlice = append(readsSlice, historyconsent.NewChatRead(rapidChatID(rt, fmt.Sprintf("c-%d", i)), r))
		}
		unlisted := drawReadParts(rt, "init_unlisted").build(rt)
		reads := historyconsent.NewCurrentReads(readsSlice, unlisted)

		beforeApproveSnap := snapshotPlan(reg1.plan)
		app1 := decideMust(rt, reg1.plan, historyconsent.NewApproveCommand(reads, t1))
		// Immutability check: reg1.plan must stay unapproved.
		if afterSnap := snapshotPlan(reg1.plan); afterSnap.approved != beforeApproveSnap.approved || len(afterSnap.chats) != len(beforeApproveSnap.chats) {
			rt.Fatal("Approve mutated input Plan")
		}
		if !app1.plan.IsApproved() {
			rt.Fatal("Approve did not mark Plan approved")
		}

		// Re-approving identical reads at t2 keeps the exact approval map and updates approvedAt.
		app2 := decideMust(rt, app1.plan, historyconsent.NewApproveCommand(reads, t2))
		s1 := snapshotPlan(app1.plan)
		s2 := snapshotPlan(app2.plan)
		if !s2.approvedAt.Equal(t2) || !s2.hasUnlisted || s2.unlisted != s1.unlisted || len(s2.approvals) != len(s1.approvals) {
			rt.Fatalf("re-approve drifted approvals: s1=%+v s2=%+v", s1, s2)
		}
		for cid, r := range s1.approvals {
			if s2.approvals[cid] != r {
				rt.Fatalf("re-approve altered approval for %v", cid)
			}
		}

		// Overlay with: an updated existing chat (duplicated twice to test last-write-wins dedup),
		// a zero ChatID entry (must be skipped), and a brand-new chat.
		var zeroChatID historyconsent.ChatID
		zeroEntry, _ := outcome.Unpack(historyconsent.NewPlanChatBuilder(zeroChatID).Build())
		updFirst := rapidPlanChat(rt, "c-0", "Stale Name", "group", true, false, 1, "")
		updLast := rapidPlanChat(rt, "c-0", "Latest Name", "group", false, true, 77, "alt")
		brandNew := rapidPlanChat(rt, "c-new", "New Room", "group", false, false, 5, "")
		overlay := []historyconsent.PlanChat{zeroEntry, updFirst, brandNew, updLast}

		beforeOverlaySnap := snapshotPlan(app2.plan)
		reg2 := decideMust(rt, app2.plan, historyconsent.NewRegenerateCommand(overlay, t2))
		// Input Plan must be immutable.
		if len(snapshotPlan(app2.plan).chats) != len(beforeOverlaySnap.chats) {
			rt.Fatal("Regenerate mutated input Plan's chats")
		}

		reg2Snap := snapshotPlan(reg2.plan)
		// Original chats retained + 1 new chat appended, no duplicate IDs, zero ID skipped.
		if len(reg2Snap.chats) != baseN+1 {
			rt.Fatalf("expected %d chats after overlay, got %d", baseN+1, len(reg2Snap.chats))
		}
		wantLatestName, _ := outcome.Unpack(historyconsent.ParseChatName("Latest Name"))
		wantEst77, _ := outcome.Unpack(historyconsent.ParseCount(77))
		wantAlt, _ := outcome.Unpack(historyconsent.ParseFiling("alt"))
		if reg2Snap.chats[0].id != rapidChatID(rt, "c-0") ||
			reg2Snap.chats[0].name != wantLatestName ||
			reg2Snap.chats[0].bot != historyconsent.FlagOn() ||
			reg2Snap.chats[0].estimate != wantEst77 ||
			reg2Snap.chats[0].filedAs != wantAlt {
			rt.Fatalf("overlay update did not preserve position or last-write-wins facts: %+v", reg2Snap.chats[0])
		}
		if reg2Snap.chats[baseN].id != rapidChatID(rt, "c-new") {
			rt.Fatalf("new chat not appended at suffix: %+v", reg2Snap.chats[baseN])
		}

		// Fail-closed: newly appended chat reading anything widens an already-approved plan.
		newReads := append(slices.Clone(readsSlice),
			historyconsent.NewChatRead(rapidChatID(rt, "c-new"), readParts{present: true, personal: true, mine: true, days: 7}.build(rt)))
		oneCount, _ := outcome.Unpack(historyconsent.ParseCount(1))
		if w := measureWidening(reg2.plan, historyconsent.NewCurrentReads(newReads, unlisted)); w.count != oneCount {
			rt.Fatalf("unapproved appended chat must widen by 1, got %+v", w)
		}

		// Revoke clears approval while preserving source, generatedAt, and all listed chats,
		// and is strictly idempotent.
		rev1 := decideMust(rt, reg2.plan, historyconsent.CommandRevoke())
		if len(rev1.events) != 1 || rev1.events[0] != eventRevoked {
			rt.Fatalf("revoke event mismatch: %+v", rev1)
		}
		rev1Snap := snapshotPlan(rev1.plan)
		if rev1.plan.IsApproved() || rev1Snap.approved || rev1Snap.hasUnlisted || len(rev1Snap.approvals) != 0 {
			rt.Fatalf("revoke left residual approval state: %+v", rev1Snap)
		}
		if rev1Snap.id != src || !rev1Snap.generatedAt.Equal(t2) || !slices.Equal(rev1Snap.chats, reg2Snap.chats) {
			rt.Fatalf("revoke altered plan identity, timestamp, or listed chats")
		}
		// Unapproved plan never reports widening.
		zeroCount, _ := outcome.Unpack(historyconsent.ParseCount(0))
		if w := measureWidening(rev1.plan, historyconsent.NewCurrentReads(newReads, readParts{present: true, whole: true, days: 9999}.build(rt))); w.count != zeroCount || w.unlisted != historyconsent.FlagOff() {
			rt.Fatalf("revoked plan must not report widening, got %+v", w)
		}

		// Second revoke is idempotent.
		rev2 := decideMust(rt, rev1.plan, historyconsent.CommandRevoke())
		rev2Snap := snapshotPlan(rev2.plan)
		if rev2Snap.approved != rev1Snap.approved || rev2Snap.hasUnlisted != rev1Snap.hasUnlisted ||
			len(rev2Snap.approvals) != 0 || !slices.Equal(rev2Snap.chats, rev1Snap.chats) {
			rt.Fatalf("second revoke is not idempotent: %+v vs %+v", rev1Snap, rev2Snap)
		}
	})
}

func TestDiscoveryCommandFailClosedBoundariesRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		src, _ := outcome.Unpack(historyconsent.ParseSourceID("chat-disc"))
		tGen := instant.At(time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC))
		tApp := instant.At(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC))

		// Prefix chats: p0 is approved, p1 was explicitly excluded (no approval).
		prefix := []historyconsent.PlanChat{
			rapidPlanChat(rt, "p0", "Approved", "group", false, false, 10, ""),
			rapidPlanChat(rt, "p1", "PreviouslyExcluded", "group", false, false, 10, ""),
		}
		// Suffix chats added by a refresh: s0..s(k-1).
		suffixN := rapid.IntRange(1, 5).Draw(rt, "suffix_n")
		allChats := slices.Clone(prefix)
		suffixIDs := make([]historyconsent.ChatID, 0, suffixN)
		for i := 0; i < suffixN; i++ {
			rawID := fmt.Sprintf("s-%d", i)
			suffixIDs = append(suffixIDs, rapidChatID(rt, rawID))
			allChats = append(allChats, rapidPlanChat(rt, rawID, fmt.Sprintf("Discovered %d", i), "unlisted", false, false, 3, ""))
		}

		// Explicitly sample across all four discovery authorization regimes so every regime
		// executes reliably without vacuous skipping.
		regime := rapid.SampledFrom([]string{
			"unapproved",
			"approved_no_unlisted",
			"approved_ineligible_unlisted",
			"approved_eligible_personal",
		}).Draw(rt, "regime")

		unlistedScopeParts := drawReadParts(rt, "unlisted_scope")
		var approvedFlag bool
		var hasUnlistedOpt bool
		switch regime {
		case "unapproved":
			approvedFlag = false
			hasUnlistedOpt = rapid.Bool().Draw(rt, "unapp_has_u")
		case "approved_no_unlisted":
			approvedFlag = true
			hasUnlistedOpt = false
		case "approved_ineligible_unlisted":
			approvedFlag = true
			hasUnlistedOpt = true
			ineligibleKind := rapid.SampledFrom([]string{"unread", "whole", "non_personal"}).Draw(rt, "ineligible_kind")
			switch ineligibleKind {
			case "unread":
				unlistedScopeParts.present = false
			case "whole":
				unlistedScopeParts.present = true
				unlistedScopeParts.whole = true
			case "non_personal":
				unlistedScopeParts.present = true
				unlistedScopeParts.whole = false
				unlistedScopeParts.personal = false
			}
		case "approved_eligible_personal":
			approvedFlag = true
			hasUnlistedOpt = true
			unlistedScopeParts.present = true
			unlistedScopeParts.whole = false
			unlistedScopeParts.personal = true
			if !unlistedScopeParts.mine && !unlistedScopeParts.mentions {
				unlistedScopeParts.mine = true
			}
		}
		unlistedScope := unlistedScopeParts.build(rt)

		var approvedAtOpt opt.Option[instant.Instant]
		if approvedFlag {
			approvedAtOpt = opt.Some(tApp)
		} else {
			approvedAtOpt = opt.None[instant.Instant]()
		}
		var unlistedOpt opt.Option[historyconsent.Read]
		if hasUnlistedOpt {
			unlistedOpt = opt.Some(unlistedScope)
		} else {
			unlistedOpt = opt.None[historyconsent.Read]()
		}

		p0AppRead := readParts{present: true, personal: true, mine: true, context: 10, days: 90}.build(rt)
		plan, f := outcome.Unpack(historyconsent.RestorePlan(
			src,
			historyconsent.NewPlanTimes(tGen, approvedAtOpt),
			allChats,
			historyconsent.NewPlanConsent(
				[]historyconsent.Approval{historyconsent.NewApproval(rapidChatID(rt, "p0"), p0AppRead)},
				unlistedOpt,
			),
		))
		if f != nil {
			rt.Fatalf("RestorePlan: %v", f)
		}

		// Build defaults covering excluded prefix p1 AND each suffix chat with diverse shapes.
		defaultItems := []historyconsent.ChatRead{
			// p1 must NEVER inherit even though its default is tiny and personal.
			historyconsent.NewChatRead(rapidChatID(rt, "p1"), readParts{present: true, personal: true, mine: true, days: 1}.build(rt)),
		}
		suffixNeeds := make(map[historyconsent.ChatID]historyconsent.Read, suffixN)
		for i, sid := range suffixIDs {
			needParts := drawReadParts(rt, fmt.Sprintf("suffix_need_%d", i))
			if rapid.Bool().Draw(rt, fmt.Sprintf("force_eligible_%d", i)) {
				// Bias half of suffix chats toward personal non-whole covered reads so eligibility
				// branches are exercised on virtually every run.
				needParts = unlistedScopeParts
				needParts.present = true
				needParts.whole = false
				needParts.personal = true
				if needParts.days > 0 {
					needParts.days = rapid.IntRange(0, needParts.days).Draw(rt, fmt.Sprintf("cov_days_%d", i))
				}
				if needParts.context > 0 {
					needParts.context = rapid.IntRange(0, needParts.context).Draw(rt, fmt.Sprintf("cov_ctx_%d", i))
				}
				if needParts.mentionContext > 0 {
					needParts.mentionContext = rapid.IntRange(0, needParts.mentionContext).Draw(rt, fmt.Sprintf("cov_mctx_%d", i))
				}
			}
			need := needParts.build(rt)
			suffixNeeds[sid] = need
			defaultItems = append(defaultItems, historyconsent.NewChatRead(sid, need))
		}
		var noRead historyconsent.Read
		defaults := historyconsent.NewCurrentReads(defaultItems, noRead)

		prior, _ := outcome.Unpack(historyconsent.ParseCount(len(prefix)))
		dec := decideMust(rt, plan, historyconsent.NewDiscoveryCommand(prior, defaults))
		if len(dec.events) != 1 || dec.events[0] != eventRegenerated || !dec.at.Equal(tGen) {
			rt.Fatalf("discovery event mismatch: %+v", dec)
		}

		beforeSnap := snapshotPlan(plan)
		afterSnap := snapshotPlan(dec.plan)
		// Input plan must stay unmodified.
		if len(beforeSnap.approvals) != 1 {
			rt.Fatalf("discovery mutated input plan approvals: %+v", beforeSnap.approvals)
		}
		// Previously excluded prefix chat p1 MUST NEVER inherit discovery approval.
		if _, leaked := afterSnap.approvals[rapidChatID(rt, "p1")]; leaked {
			rt.Fatal("previously excluded prefix chat p1 inherited discovery approval")
		}

		scopeAllowsDiscovery := approvedFlag && hasUnlistedOpt &&
			unlistedScope.IsRead() && unlistedScope.IsPersonal() && !unlistedScope.IsWhole()

		for _, sid := range suffixIDs {
			need := suffixNeeds[sid]
			gotRead, inherited := afterSnap.approvals[sid]
			wantInherited := scopeAllowsDiscovery &&
				need.IsRead() && need.IsPersonal() && !need.IsWhole() && unlistedScope.Covers(need)
			if inherited != wantInherited {
				rt.Fatalf("suffix chat %v inherited=%v, want %v (scopeAllows=%v scope=%+v need=%+v)",
					sid, inherited, wantInherited, scopeAllowsDiscovery, unlistedScopeParts, need)
			}
			if inherited && gotRead != need {
				rt.Fatalf("suffix chat %v inherited wrong Read", sid)
			}
		}

		// End-to-end widening contract after Discovery without re-encoding widening rules:
		// a plan approved with an eligible personal unlisted scope must not widen on the
		// suffix chats that inherited approval, whereas a whole-chat default on a suffix
		// chat must always fail closed and widen.
		if regime == "approved_eligible_personal" {
			narrowSuffixItems := make([]historyconsent.ChatRead, 0, suffixN)
			probeItems := []historyconsent.ChatRead{historyconsent.NewChatRead(rapidChatID(rt, "p0"), p0AppRead)}
			for _, sid := range suffixIDs {
				narrow := unlistedScopeParts
				narrow.present = true
				narrow.whole = false
				narrow.personal = true
				nr := narrow.build(rt)
				narrowSuffixItems = append(narrowSuffixItems, historyconsent.NewChatRead(sid, nr))
				probeItems = append(probeItems, historyconsent.NewChatRead(sid, nr))
			}
			coveredDec := decideMust(rt, plan, historyconsent.NewDiscoveryCommand(prior, historyconsent.NewCurrentReads(narrowSuffixItems, noRead)))
			zeroCount, _ := outcome.Unpack(historyconsent.ParseCount(0))
			if w := measureWidening(coveredDec.plan, historyconsent.NewCurrentReads(probeItems, unlistedScope)); w.count != zeroCount || w.unlisted != historyconsent.FlagOff() {
				rt.Fatalf("covered suffix discovery unexpectedly widened: %+v", w)
			}

			// A suffix chat requesting whole-chat read must never inherit even under eligible personal scope.
			wholeNeed := readParts{present: true, whole: true, days: unlistedScopeParts.days}.build(rt)
			wholeSuffix := []historyconsent.ChatRead{historyconsent.NewChatRead(suffixIDs[0], wholeNeed)}
			wholeDec := decideMust(rt, plan, historyconsent.NewDiscoveryCommand(prior, historyconsent.NewCurrentReads(wholeSuffix, noRead)))
			oneCount, _ := outcome.Unpack(historyconsent.ParseCount(1))
			wholeProbe := []historyconsent.ChatRead{
				historyconsent.NewChatRead(rapidChatID(rt, "p0"), p0AppRead),
				historyconsent.NewChatRead(suffixIDs[0], wholeNeed),
			}
			if w := measureWidening(wholeDec.plan, historyconsent.NewCurrentReads(wholeProbe, unlistedScope)); w.count != oneCount {
				rt.Fatalf("whole-chat suffix default must fail closed and widen by 1, got %+v", w)
			}
		}

		// Calling Discovery with prior >= len(chats) is strictly a no-op.
		pastEnd, _ := outcome.Unpack(historyconsent.ParseCount(len(allChats) + 2))
		noopDec := decideMust(rt, plan, historyconsent.NewDiscoveryCommand(pastEnd, defaults))
		if len(snapshotPlan(noopDec.plan).approvals) != len(beforeSnap.approvals) {
			rt.Fatal("discovery with prior >= len(chats) altered approvals")
		}
	})
}
