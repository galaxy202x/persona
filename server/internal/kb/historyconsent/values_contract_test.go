package historyconsent_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/kb/historyconsent"
)

func expectFail[T any](t *testing.T, label string, o outcome.Of[T, historyconsent.Fail]) {
	t.Helper()
	_, f := outcome.Unpack(o)
	if f == nil {
		t.Fatalf("%s: expected domain failure, got Ok", label)
	}
}

func expectDefect(t *testing.T, label, wantSubstr string, fn func()) {
	t.Helper()
	var caught string
	func() {
		defer defect.Catch(func(d defect.Defect) {
			caught = d.Error()
		})
		fn()
	}()
	if caught == "" {
		t.Fatalf("%s: expected defect.Defect, completed normally", label)
	}
	if wantSubstr != "" && !strings.Contains(caught, wantSubstr) {
		t.Fatalf("%s: defect %q does not contain %q", label, caught, wantSubstr)
	}
}

func TestValueParsersFailClosedAndCasePreservation(t *testing.T) {
	blankInputs := []string{
		"",
		" ",
		"\t",
		"\n",
		"\r\n",
		" \t\r\n ",
		"\u00a0",
		"\u3000",
		"\u2003\u00a0",
	}
	for _, raw := range blankInputs {
		expectFail(t, "ParseSourceID(blank)", historyconsent.ParseSourceID(raw))
		expectFail(t, "ParseChatID(blank)", historyconsent.ParseChatID(raw))
		expectFail(t, "ParseReasonCode(blank)", historyconsent.ParseReasonCode(raw))
		expectFail(t, "ParseReasonKey(blank)", historyconsent.ParseReasonKey(raw))
	}

	// Non-empty identifiers preserve exact casing and surrounding whitespace without folding.
	srcLower := mustOK(t, historyconsent.ParseSourceID("lark"))
	srcUpper := mustOK(t, historyconsent.ParseSourceID("Lark"))
	srcPadded := mustOK(t, historyconsent.ParseSourceID(" lark "))
	if srcLower == srcUpper || srcLower == srcPadded || srcUpper == srcPadded {
		t.Fatalf("SourceID unexpectedly folded case or whitespace: %v %v %v", srcLower, srcUpper, srcPadded)
	}

	chatLower := mustOK(t, historyconsent.ParseChatID("chat-1"))
	chatUpper := mustOK(t, historyconsent.ParseChatID("Chat-1"))
	chatPadded := mustOK(t, historyconsent.ParseChatID(" chat-1 "))
	if chatLower == chatUpper || chatLower == chatPadded || chatUpper == chatPadded {
		t.Fatalf("ChatID unexpectedly folded case or whitespace: %v %v %v", chatLower, chatUpper, chatPadded)
	}

	codeLower := mustOK(t, historyconsent.ParseReasonCode("asked"))
	codeUpper := mustOK(t, historyconsent.ParseReasonCode("ASKED"))
	if codeLower == codeUpper {
		t.Fatalf("ReasonCode unexpectedly folded case: %v %v", codeLower, codeUpper)
	}

	keyLower := mustOK(t, historyconsent.ParseReasonKey("count"))
	keyUpper := mustOK(t, historyconsent.ParseReasonKey("Count"))
	if keyLower == keyUpper {
		t.Fatalf("ReasonKey unexpectedly folded case: %v %v", keyLower, keyUpper)
	}

	// Negative counts and days fail closed; zero and large positives succeed.
	for _, n := range []int{-1, -42, math.MinInt} {
		expectFail(t, "ParseCount(negative)", historyconsent.ParseCount(n))
		expectFail(t, "ParseDays(negative)", historyconsent.ParseDays(n))
	}
	var zeroCount historyconsent.Count
	if c0 := mustOK(t, historyconsent.ParseCount(0)); c0 != zeroCount {
		t.Fatalf("ParseCount(0) = %v, want zero Count", c0)
	}
	if c1 := mustOK(t, historyconsent.ParseCount(1)); c1 == zeroCount {
		t.Fatalf("ParseCount(1) unexpectedly equals zero Count")
	}

	var zeroDays historyconsent.Days
	if d0 := mustOK(t, historyconsent.ParseDays(0)); d0 != zeroDays {
		t.Fatalf("ParseDays(0) = %v, want zero Days", d0)
	}
	if d365 := mustOK(t, historyconsent.ParseDays(365)); d365 == zeroDays {
		t.Fatalf("ParseDays(365) unexpectedly equals zero Days")
	}

	var zeroFlag historyconsent.Flag
	if historyconsent.FlagOff() != zeroFlag || mustOK(t, historyconsent.ParseFlag(false)) != zeroFlag {
		t.Fatal("FlagOff and ParseFlag(false) must equal zero Flag")
	}
	if historyconsent.FlagOn() == historyconsent.FlagOff() || mustOK(t, historyconsent.ParseFlag(true)) != historyconsent.FlagOn() {
		t.Fatal("FlagOn and ParseFlag(true) must agree and differ from FlagOff")
	}

	// Permissive text fields accept empty, whitespace, and unknown words without failing.
	for _, raw := range []string{"", " ", "unlisted", "custom_kind_v99"} {
		_ = mustOK(t, historyconsent.ParseChatName(raw))
		_ = mustOK(t, historyconsent.ParseChatKind(raw))
		_ = mustOK(t, historyconsent.ParseFiling(raw))
		_ = mustOK(t, historyconsent.ParseReasonValue(raw))
		_ = mustOK(t, historyconsent.ParseReasonText(raw))
		_ = mustOK(t, historyconsent.ParseStopBy(raw))
	}
}

type reasonArgSnapshot struct {
	key   historyconsent.ReasonKey
	value historyconsent.ReasonValue
}

func (s *reasonArgSnapshot) VisitReasonArgKey(k historyconsent.ReasonKey)     { s.key = k }
func (s *reasonArgSnapshot) VisitReasonArgValue(v historyconsent.ReasonValue) { s.value = v }

type reasonSnapshot struct {
	code historyconsent.ReasonCode
	args []historyconsent.ReasonArg
	text historyconsent.ReasonText
}

func (s *reasonSnapshot) VisitReasonCode(c historyconsent.ReasonCode) { s.code = c }
func (s *reasonSnapshot) VisitReasonArg(a historyconsent.ReasonArg)   { s.args = append(s.args, a) }
func (s *reasonSnapshot) VisitReasonText(t historyconsent.ReasonText) { s.text = t }

type stopSnapshot struct {
	at     instant.Instant
	code   historyconsent.ReasonCode
	args   []historyconsent.ReasonArg
	text   historyconsent.ReasonText
	by     historyconsent.StopBy
	source historyconsent.SourceID
}

func (s *stopSnapshot) VisitStopAt(at instant.Instant)                  { s.at = at }
func (s *stopSnapshot) VisitStopReasonCode(c historyconsent.ReasonCode) { s.code = c }
func (s *stopSnapshot) VisitStopReasonArg(a historyconsent.ReasonArg)   { s.args = append(s.args, a) }
func (s *stopSnapshot) VisitStopReasonText(t historyconsent.ReasonText) { s.text = t }
func (s *stopSnapshot) VisitStopBy(b historyconsent.StopBy)             { s.by = b }
func (s *stopSnapshot) VisitStopSource(id historyconsent.SourceID)      { s.source = id }

type planChatSnapshot struct {
	id        historyconsent.ChatID
	name      historyconsent.ChatName
	kind      historyconsent.ChatKind
	muted     historyconsent.Flag
	collapsed historyconsent.Flag
	done      historyconsent.Flag
	bot       historyconsent.Flag
	estimate  historyconsent.Count
	filedAs   historyconsent.Filing
}

func (s *planChatSnapshot) VisitPlanChatID(v historyconsent.ChatID)      { s.id = v }
func (s *planChatSnapshot) VisitPlanChatName(v historyconsent.ChatName)  { s.name = v }
func (s *planChatSnapshot) VisitPlanChatKind(v historyconsent.ChatKind)  { s.kind = v }
func (s *planChatSnapshot) VisitPlanChatMuted(v historyconsent.Flag)     { s.muted = v }
func (s *planChatSnapshot) VisitPlanChatCollapsed(v historyconsent.Flag) { s.collapsed = v }
func (s *planChatSnapshot) VisitPlanChatDone(v historyconsent.Flag)      { s.done = v }
func (s *planChatSnapshot) VisitPlanChatBot(v historyconsent.Flag)       { s.bot = v }
func (s *planChatSnapshot) VisitPlanChatEstimate(v historyconsent.Count) { s.estimate = v }
func (s *planChatSnapshot) VisitPlanChatFiledAs(v historyconsent.Filing) { s.filedAs = v }

type noopPlanVisitor struct{}

func (noopPlanVisitor) VisitPlanID(historyconsent.SourceID)   {}
func (noopPlanVisitor) VisitPlanGeneratedAt(instant.Instant)  {}
func (noopPlanVisitor) VisitPlanApprovedAt(instant.Instant)   {}
func (noopPlanVisitor) VisitPlanNotApproved()                 {}
func (noopPlanVisitor) VisitPlanChat(historyconsent.PlanChat) {}
func (noopPlanVisitor) VisitPlanApproval(historyconsent.ChatID, historyconsent.Read) {
}
func (noopPlanVisitor) VisitPlanApprovedUnlisted(historyconsent.Read) {}
func (noopPlanVisitor) VisitPlanNoApprovedUnlisted()                  {}

type noopWideningVisitor struct{}

func (noopWideningVisitor) VisitWideningCount(historyconsent.Count)   {}
func (noopWideningVisitor) VisitWideningUnlisted(historyconsent.Flag) {}

func TestReasonAndStopVisitorsAndZeroDefects(t *testing.T) {
	// RestoreReason fails closed on a zero ReasonCode.
	var zeroCode historyconsent.ReasonCode
	expectFail(t, "RestoreReason(zero code)", historyconsent.RestoreReason(zeroCode, nil, mustOK(t, historyconsent.ParseReasonText("manual"))))

	k1 := mustOK(t, historyconsent.ParseReasonKey("method"))
	v1 := mustOK(t, historyconsent.ParseReasonValue("history_chats"))
	k2 := mustOK(t, historyconsent.ParseReasonKey("count"))
	v2 := mustOK(t, historyconsent.ParseReasonValue("3"))
	arg1 := historyconsent.NewReasonArg(k1, v1)
	arg2 := historyconsent.NewReasonArg(k2, v2)

	var as reasonArgSnapshot
	arg1.Accept(&as)
	if as.key != k1 || as.value != v1 {
		t.Fatalf("ReasonArg visitor mismatch: got (%v, %v), want (%v, %v)", as.key, as.value, k1, v1)
	}

	code := mustOK(t, historyconsent.ParseReasonCode("plan_changed"))
	text := mustOK(t, historyconsent.ParseReasonText("owner paused import"))
	reason := mustOK(t, historyconsent.RestoreReason(code, []historyconsent.ReasonArg{arg1, arg2}, text))

	var rs reasonSnapshot
	reason.Accept(&rs)
	if rs.code != code || rs.text != text || len(rs.args) != 2 || rs.args[0] != arg1 || rs.args[1] != arg2 {
		t.Fatalf("Reason visitor mismatch: %+v", rs)
	}

	// RestoreStop allows zero timestamp, writer, and source (hand-written STOP file).
	var zeroInstant instant.Instant
	var zeroBy historyconsent.StopBy
	var zeroSource historyconsent.SourceID
	handStop := mustOK(t, historyconsent.RestoreStop(zeroInstant, reason, zeroBy, zeroSource))
	var hs stopSnapshot
	handStop.Accept(&hs)
	if hs.at.Known() || hs.code != code || len(hs.args) != 2 || hs.text != text || hs.by != zeroBy || hs.source != zeroSource {
		t.Fatalf("hand-written Stop visitor mismatch: %+v", hs)
	}

	// Populated Stop forwards all fields faithfully.
	at := instant.At(time.Date(2026, 12, 20, 8, 30, 0, 0, time.UTC))
	by := mustOK(t, historyconsent.ParseStopBy("driver"))
	src := mustOK(t, historyconsent.ParseSourceID("chat"))
	fullStop := mustOK(t, historyconsent.RestoreStop(at, reason, by, src))
	var fs stopSnapshot
	fullStop.Accept(&fs)
	if !fs.at.Equal(at) || fs.code != code || len(fs.args) != 2 || fs.args[1] != arg2 || fs.text != text || fs.by != by || fs.source != src {
		t.Fatalf("full Stop visitor mismatch: %+v", fs)
	}

	// RestorePlan fails closed with domain Fail on zero SourceID.
	expectFail(t, "RestorePlan(zero SourceID)", historyconsent.RestorePlan(
		zeroSource,
		historyconsent.NewPlanTimes(zeroInstant, opt.None[instant.Instant]()),
		nil,
		historyconsent.NewPlanConsent(nil, opt.None[historyconsent.Read]()),
	))

	// Zero-value defect contracts across core types.
	var zeroReason historyconsent.Reason
	expectDefect(t, "zero Reason.Accept", "the zero Reason", func() {
		zeroReason.Accept(&reasonSnapshot{})
	})

	var zeroChat historyconsent.PlanChat
	expectDefect(t, "zero PlanChat.Accept", "the zero PlanChat", func() {
		zeroChat.Accept(&planChatSnapshot{})
	})

	var zeroPlan historyconsent.Plan
	expectDefect(t, "zero Plan.ID", "the zero Plan", func() {
		_ = zeroPlan.ID()
	})
	expectDefect(t, "zero Plan.IsApproved", "the zero Plan", func() {
		_ = zeroPlan.IsApproved()
	})
	expectDefect(t, "zero Plan.Accept", "the zero Plan", func() {
		zeroPlan.Accept(noopPlanVisitor{})
	})
	expectDefect(t, "zero Plan.VisitWidening", "the zero Plan", func() {
		var emptyReads historyconsent.CurrentReads
		zeroPlan.VisitWidening(emptyReads, noopWideningVisitor{})
	})
	expectDefect(t, "Decide(zero Plan, revoke)", "the zero Plan", func() {
		_ = historyconsent.Decide(zeroPlan, historyconsent.CommandRevoke())
	})
	expectDefect(t, "Decide(valid Plan, nil cmd)", "the zero Command", func() {
		_ = historyconsent.Decide(historyconsent.NewPlan(src), nil)
	})

	var zeroWidening historyconsent.Widening
	if zeroWidening.Changed() {
		t.Fatal("zero Widening must report Changed() == false")
	}
	var zeroWS struct {
		count    historyconsent.Count
		unlisted historyconsent.Flag
	}
	zeroWidening.Accept(&wideningValueProbe{count: &zeroWS.count, unlisted: &zeroWS.unlisted})
	var zeroWCount historyconsent.Count
	if zeroWS.count != zeroWCount || zeroWS.unlisted != historyconsent.FlagOff() {
		t.Fatalf("zero Widening.Accept mismatch: %+v", zeroWS)
	}

	var zeroDecided historyconsent.Decided
	expectDefect(t, "zero Decided.Accept", "the zero Decided", func() {
		var dst historyconsent.Plan
		zeroDecided.Accept(decidedCapture{plan: &dst})
	})
}

type wideningValueProbe struct {
	count    *historyconsent.Count
	unlisted *historyconsent.Flag
}

func (p *wideningValueProbe) VisitWideningCount(c historyconsent.Count)   { *p.count = c }
func (p *wideningValueProbe) VisitWideningUnlisted(f historyconsent.Flag) { *p.unlisted = f }

func TestPlanChatBuilderImmutabilityAndVisitor(t *testing.T) {
	id := mustOK(t, historyconsent.ParseChatID("g-42"))
	name := mustOK(t, historyconsent.ParseChatName("Engineering"))
	kind := mustOK(t, historyconsent.ParseChatKind("group"))
	est := mustOK(t, historyconsent.ParseCount(256))
	filed := mustOK(t, historyconsent.ParseFiling("archive-alt"))

	base := historyconsent.NewPlanChatBuilder(id).Name(name).Kind(kind).Estimate(est)
	mutedBranch := mustOK(t, base.Muted(historyconsent.FlagOn()).Collapsed(historyconsent.FlagOn()).Build())
	botBranch := mustOK(t, base.Done(historyconsent.FlagOn()).Bot(historyconsent.FlagOn()).FiledAs(filed).Build())

	var sMuted planChatSnapshot
	mutedBranch.Accept(&sMuted)
	if sMuted.id != id || sMuted.name != name || sMuted.kind != kind ||
		sMuted.muted != historyconsent.FlagOn() || sMuted.collapsed != historyconsent.FlagOn() ||
		sMuted.done != historyconsent.FlagOff() || sMuted.bot != historyconsent.FlagOff() ||
		sMuted.estimate != est || sMuted.filedAs != mustOK(t, historyconsent.ParseFiling("")) {
		t.Fatalf("muted branch corrupted by sibling builder: %+v", sMuted)
	}

	var sBot planChatSnapshot
	botBranch.Accept(&sBot)
	if sBot.id != id || sBot.name != name || sBot.kind != kind ||
		sBot.muted != historyconsent.FlagOff() || sBot.collapsed != historyconsent.FlagOff() ||
		sBot.done != historyconsent.FlagOn() || sBot.bot != historyconsent.FlagOn() ||
		sBot.estimate != est || sBot.filedAs != filed {
		t.Fatalf("bot branch corrupted by sibling builder: %+v", sBot)
	}
}
