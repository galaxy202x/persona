package historyconsentadapt_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/kb/historyconsent"
	"github.com/nwverse/persona/server/internal/kb/historyconsent/historyconsentadapt"
)

func TestRestoreAndLoadPlanFailClosedValidation(t *testing.T) {
	data := t.TempDir()

	// Missing plan returns None, nil for both LoadRecord and LoadPlan.
	if recOpt, err := historyconsentadapt.LoadRecord(data, "absent"); err != nil || !recOpt.IsNone() {
		t.Fatalf("LoadRecord(absent) = (%v, %v), want (None, nil)", recOpt, err)
	}
	if planOpt, err := historyconsentadapt.LoadPlan(data, "absent"); err != nil || !planOpt.IsNone() {
		t.Fatalf("LoadPlan(absent) = (%v, %v), want (None, nil)", planOpt, err)
	}

	histDir := filepath.Join(data, "history")
	if err := os.MkdirAll(histDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Corrupt JSON fails closed with an error naming the file.
	corruptPath := filepath.Join(histDir, "plan-corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if recOpt, err := historyconsentadapt.LoadRecord(data, "corrupt"); err == nil || !recOpt.IsNone() || !strings.Contains(err.Error(), "plan-corrupt.json") {
		t.Fatalf("LoadRecord(corrupt) = (%v, %v), want error naming plan-corrupt.json", recOpt, err)
	}
	if planOpt, err := historyconsentadapt.LoadPlan(data, "corrupt"); err == nil || !planOpt.IsNone() {
		t.Fatalf("LoadPlan(corrupt) = (%v, %v), want error", planOpt, err)
	}

	// Unreadable plan path (directory in place of file) fails closed.
	dirPlanPath := filepath.Join(histDir, "plan-isdir.json")
	if err := os.Mkdir(dirPlanPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if planOpt, err := historyconsentadapt.LoadPlan(data, "isdir"); err == nil || !planOpt.IsNone() {
		t.Fatalf("LoadPlan(isdir) = (%v, %v), want error", planOpt, err)
	}

	// Invalid stored domain fields fail closed with clear failure codes via both RestorePlan and LoadPlan.
	invalidJSONCases := []struct {
		name     string
		source   string
		payload  string
		wantCode string
	}{
		{
			name:     "empty source",
			source:   "bad-empty-src",
			payload:  `{"source":"","chats":[]}`,
			wantCode: "historyconsent.source.empty/source",
		},
		{
			name:     "whitespace source",
			source:   "bad-ws-src",
			payload:  `{"source":" \t\n\u00a0 ","chats":[]}`,
			wantCode: "historyconsent.source.empty/source",
		},
		{
			name:     "empty chat id",
			source:   "bad-empty-chat",
			payload:  `{"source":"bad-empty-chat","chats":[{"id":"","name":"x","kind":"dm","estimate":0}]}`,
			wantCode: "historyconsent.chat.empty/chat",
		},
		{
			name:     "whitespace chat id",
			source:   "bad-ws-chat",
			payload:  `{"source":"bad-ws-chat","chats":[{"id":"  \t ","name":"x","kind":"dm","estimate":0}]}`,
			wantCode: "historyconsent.chat.empty/chat",
		},
		{
			name:     "negative chat estimate",
			source:   "bad-neg-est",
			payload:  `{"source":"bad-neg-est","chats":[{"id":"c1","name":"x","kind":"dm","estimate":-5}]}`,
			wantCode: "historyconsent.count.negative/count",
		},
		{
			name:     "blank approval map key",
			source:   "bad-ws-appkey",
			payload:  `{"source":"bad-ws-appkey","chats":[],"approved":{"   ":{"read":true,"whole":true,"days":30}}}`,
			wantCode: "historyconsent.chat.empty/chat",
		},
	}

	for _, tc := range invalidJSONCases {
		t.Run(tc.name, func(t *testing.T) {
			var rec historyconsentadapt.Record
			if err := json.Unmarshal([]byte(tc.payload), &rec); err != nil {
				t.Fatalf("unmarshal fixture: %v", err)
			}
			if _, err := historyconsentadapt.RestorePlan(rec); err == nil || !strings.Contains(err.Error(), tc.wantCode) {
				t.Fatalf("RestorePlan err = %v, want substring %q", err, tc.wantCode)
			}
			p := filepath.Join(histDir, "plan-"+tc.source+".json")
			if err := os.WriteFile(p, []byte(tc.payload), 0o600); err != nil {
				t.Fatal(err)
			}
			if planOpt, err := historyconsentadapt.LoadPlan(data, tc.source); err == nil || !planOpt.IsNone() || !strings.Contains(err.Error(), tc.wantCode) {
				t.Fatalf("LoadPlan err = (%v, %v), want substring %q", planOpt, err, tc.wantCode)
			}
		})
	}
}

func TestSafeIDPathIsolationPermissionsAndMultiSource(t *testing.T) {
	data := t.TempDir()
	at := instant.At(time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))

	// Use source IDs that remain distinct even on case-insensitive filesystems (e.g. macOS APFS).
	sources := []string{
		"alpha",
		"beta",
		"../../etc/passwd",
		strings.Repeat("\u4e2d", 60), // 180 bytes of 3-byte UTF-8 runes; must truncate to valid UTF-8 <= 120 bytes
	}
	for i, src := range sources {
		p := historyconsent.NewPlan(historyconsentadapt.SourceID(src))
		dec, f := outcome.Unpack(historyconsent.Decide(p, historyconsentadapt.RegenerateCommand([]connectorwire.HistoryChat{
			{ID: "chat-" + string(rune('a'+i)), Name: src, Kind: "group", Estimate: i + 1},
		}, at)))
		if f != nil {
			t.Fatalf("decide(%q): %v", src, f)
		}
		var capPlan planCapture
		dec.Accept(&capPlan)
		if err := historyconsentadapt.SavePlan(data, capPlan.plan); err != nil {
			t.Fatalf("SavePlan(%q): %v", src, err)
		}
	}

	histDir := filepath.Join(data, "history")
	dirInfo, err := os.Stat(histDir)
	if err != nil {
		t.Fatal(err)
	}
	if mode := dirInfo.Mode().Perm(); mode != 0o700 {
		t.Fatalf("history dir mode = %o, want 0700", mode)
	}

	entries, err := os.ReadDir(histDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(sources) {
		t.Fatalf("expected %d isolated plan files, got %d", len(sources), len(entries))
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".tmp") || !strings.HasPrefix(name, "plan-") || !strings.HasSuffix(name, ".json") {
			t.Fatalf("unexpected file in history dir: %q", name)
		}
		if !utf8.ValidString(name) {
			t.Fatalf("plan filename is not valid UTF-8: %q", name)
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0o600 {
			t.Fatalf("plan file %q mode = %o, want 0600", name, mode)
		}
	}

	// Verify each source restores its own exact SourceID without cross-source contamination.
	for _, src := range sources {
		planOpt, err := historyconsentadapt.LoadPlan(data, src)
		if err != nil || planOpt.IsNone() {
			t.Fatalf("LoadPlan(%q) = (%v, %v)", src, planOpt, err)
		}
		var got historyconsent.Plan
		planOpt.Match(func(p historyconsent.Plan) { got = p }, func() {})
		if got.ID().Wire() != src {
			t.Fatalf("LoadPlan(%q) returned source %q", src, got.ID().Wire())
		}
	}

	// Verify exact mixed-case SourceID preservation in an isolated single-source directory so
	// case-insensitive filesystems never map two sources onto the same plan file.
	caseDir := t.TempDir()
	const mixedSource = "Alpha-Mixed"
	mixedPlan := historyconsent.NewPlan(historyconsentadapt.SourceID(mixedSource))
	if err := historyconsentadapt.SavePlan(caseDir, mixedPlan); err != nil {
		t.Fatalf("SavePlan(%q): %v", mixedSource, err)
	}
	mixedOpt, err := historyconsentadapt.LoadPlan(caseDir, mixedSource)
	if err != nil || mixedOpt.IsNone() {
		t.Fatalf("LoadPlan(%q) = (%v, %v)", mixedSource, mixedOpt, err)
	}
	var gotMixed historyconsent.Plan
	mixedOpt.Match(func(p historyconsent.Plan) { gotMixed = p }, func() {})
	if gotMixed.ID().Wire() != mixedSource {
		t.Fatalf("LoadPlan(%q) returned source %q", mixedSource, gotMixed.ID().Wire())
	}
}

func TestRegenerateCommandClampingAndApplyNonMutation(t *testing.T) {
	at1 := instant.At(time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC))
	at2 := instant.At(time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC))

	// Fresh unapproved plan serializes non-nil empty chats array and omits approval fields.
	freshRec := historyconsentadapt.StorePlan(historyconsent.NewPlan(historyconsentadapt.SourceID("chat")))
	rawFresh, err := json.Marshal(freshRec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawFresh), `"chats":[]`) {
		t.Fatalf("fresh plan must encode empty chats slice, not null: %s", rawFresh)
	}
	if strings.Contains(string(rawFresh), `"approved"`) || strings.Contains(string(rawFresh), `"approved_at"`) || strings.Contains(string(rawFresh), `"approved_unlisted"`) {
		t.Fatalf("fresh unapproved plan leaked approval JSON fields: %s", rawFresh)
	}

	// Apply on invalid Record returns an error.
	if _, err := historyconsentadapt.Apply(historyconsentadapt.Record{}, historyconsent.CommandRevoke()); err == nil {
		t.Fatal("Apply on empty-source Record must return error")
	}

	// RegenerateCommand skips empty ID, clamps negative estimates to 0, and preserves all flags/fields.
	cmd := historyconsentadapt.RegenerateCommand([]connectorwire.HistoryChat{
		{ID: "", Name: "Ignored", Kind: "dm", Estimate: 100},
		{ID: "c1", Name: "Room 1", Kind: "custom_unknown", Muted: true, Collapsed: true, Done: true, Bot: true, Estimate: -42, Source: "other"},
	}, at1)
	rec1, err := historyconsentadapt.Apply(freshRec, cmd)
	if err != nil {
		t.Fatalf("Apply(Regenerate): %v", err)
	}
	if len(freshRec.Chats) != 0 {
		t.Fatalf("Apply mutated caller's freshRec.Chats: %+v", freshRec.Chats)
	}
	if len(rec1.Chats) != 1 || rec1.Chats[0].ID != "c1" || rec1.Chats[0].Estimate != 0 ||
		rec1.Chats[0].Kind != "custom_unknown" || !rec1.Chats[0].Muted || !rec1.Chats[0].Collapsed ||
		!rec1.Chats[0].Done || !rec1.Chats[0].Bot || rec1.Chats[0].FiledAs != "other" {
		t.Fatalf("RegenerateCommand mapping mismatch: %+v", rec1.Chats)
	}

	// Approve with unread unlisted still writes non-nil ApprovedUnlisted pointer,
	// and Apply does not mutate rec1.
	r1 := historyconsentadapt.ReadOf(true, false, true, true, false, 15, 0, 90, false)
	var unread historyconsent.Read
	reads := historyconsent.NewCurrentReads(
		[]historyconsent.ChatRead{historyconsent.NewChatRead(historyconsentadapt.ChatID("c1"), r1)},
		unread,
	)
	rec2, err := historyconsentadapt.Apply(rec1, historyconsentadapt.ApproveCommand(reads, at2))
	if err != nil {
		t.Fatalf("Apply(Approve): %v", err)
	}
	if rec1.ApprovedAt != nil || len(rec1.Approved) != 0 || rec1.ApprovedUnlisted != nil {
		t.Fatalf("Apply(Approve) mutated input rec1: %+v", rec1)
	}
	if rec2.ApprovedAt == nil || !rec2.ApprovedAt.Equal(time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)) || rec2.ApprovedUnlisted == nil || rec2.ApprovedUnlisted.Read {
		t.Fatalf("approved record shape mismatch: %+v", rec2)
	}

	// Round-trip through disk and verify unread unlisted approval catches any later unlisted read.
	data := t.TempDir()
	if err := historyconsentadapt.SaveRecord(data, rec2); err != nil {
		t.Fatal(err)
	}
	planOpt, err := historyconsentadapt.LoadPlan(data, "chat")
	if err != nil || planOpt.IsNone() {
		t.Fatalf("LoadPlan: (%v, %v)", planOpt, err)
	}
	var restored historyconsent.Plan
	planOpt.Match(func(p historyconsent.Plan) { restored = p }, func() {})
	if view := historyconsentadapt.WideningView(restored, reads); view.Changed {
		t.Fatalf("identical reads widened after disk reopen: %+v", view)
	}
	unlistedNow := historyconsentadapt.ReadOf(true, false, true, true, false, 0, 0, 30, false)
	view := historyconsentadapt.WideningView(restored, historyconsent.NewCurrentReads(
		[]historyconsent.ChatRead{historyconsent.NewChatRead(historyconsentadapt.ChatID("c1"), r1)},
		unlistedNow,
	))
	if !view.Changed || !view.Unlisted || view.Count != 0 {
		t.Fatalf("unlisted activation over unread unlisted approval must widen unlisted only: %+v", view)
	}
}

func TestStopFailClosedBoundaries(t *testing.T) {
	data := t.TempDir()
	histDir := filepath.Join(data, "history")

	// Missing STOP: ReadStop returns None, nil; RemoveStop is idempotent.
	if st, err := historyconsentadapt.ReadStop(data); err != nil || !st.IsNone() {
		t.Fatalf("ReadStop(missing) = (%v, %v), want (None, nil)", st, err)
	}
	if err := historyconsentadapt.RemoveStop(data); err != nil {
		t.Fatalf("RemoveStop(missing) = %v, want nil", err)
	}

	// Unreadable STOP (directory at STOP path) MUST fail closed with stop_file, not error out or allow import.
	stopDir := filepath.Join(histDir, "STOP")
	if err := os.MkdirAll(filepath.Join(stopDir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := historyconsentadapt.ReadStop(data)
	if err != nil || st.IsNone() {
		t.Fatalf("unreadable STOP dir must fail closed as Some(stop_file): (%v, %v)", st, err)
	}
	st.Match(func(v assistantwire.KBHistoryStop) {
		if v.Code != "stop_file" {
			t.Fatalf("unreadable STOP code = %q, want stop_file", v.Code)
		}
	}, func() { t.Fatal("expected Some") })
	if err := historyconsentadapt.RemoveStop(data); err == nil {
		t.Fatal("RemoveStop on non-empty directory must return error")
	}
	if err := os.RemoveAll(stopDir); err != nil {
		t.Fatal(err)
	}

	// Valid JSON with empty code normalizes to stop_file while preserving other fields.
	if err := os.WriteFile(filepath.Join(histDir, "STOP"), []byte(`{"by":"tool","text":"manual pause"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = historyconsentadapt.ReadStop(data)
	if err != nil || st.IsNone() {
		t.Fatalf("empty-code JSON STOP: (%v, %v)", st, err)
	}
	st.Match(func(v assistantwire.KBHistoryStop) {
		if v.Code != "stop_file" || v.By != "tool" || v.Text != "manual pause" {
			t.Fatalf("empty-code JSON STOP view = %+v", v)
		}
	}, func() { t.Fatal("expected Some") })

	// Short plain-text STOP trims whitespace without truncation.
	if err := os.WriteFile(filepath.Join(histDir, "STOP"), []byte("  owner paused manually \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = historyconsentadapt.ReadStop(data)
	if err != nil || st.IsNone() {
		t.Fatalf("short plain STOP: (%v, %v)", st, err)
	}
	st.Match(func(v assistantwire.KBHistoryStop) {
		if v.Code != "stop_file" || v.Text != "owner paused manually" {
			t.Fatalf("short plain STOP view = %+v", v)
		}
	}, func() { t.Fatal("expected Some") })

	// Hand-written plain text with multi-byte UTF-8 runes trims whitespace and clips to 200 runes cleanly.
	longUTF8 := "  \n" + strings.Repeat("\u4e2d", 225) + "\t  "
	if err := os.WriteFile(filepath.Join(histDir, "STOP"), []byte(longUTF8), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err = historyconsentadapt.ReadStop(data)
	if err != nil || st.IsNone() {
		t.Fatalf("plain UTF-8 STOP: (%v, %v)", st, err)
	}
	st.Match(func(v assistantwire.KBHistoryStop) {
		if v.Code != "stop_file" || !utf8.ValidString(v.Text) || utf8.RuneCountInString(v.Text) != 200 {
			t.Fatalf("clipped UTF-8 STOP: code=%q valid=%v runes=%d", v.Code, utf8.ValidString(v.Text), utf8.RuneCountInString(v.Text))
		}
	}, func() { t.Fatal("expected Some") })

	// Full WriteStop -> ReadStop round-trip including Args, Source, By, Text, At, permissions, and no tmp leak.
	want := assistantwire.KBHistoryStop{
		At:     time.Date(2026, 12, 18, 12, 34, 56, 0, time.UTC),
		Code:   "plan_changed",
		Args:   map[string]string{"count": "2", "method": "history_chats"},
		Text:   "widening detected",
		By:     "driver",
		Source: "chat-src",
	}
	if err := historyconsentadapt.WriteStop(data, want); err != nil {
		t.Fatalf("WriteStop: %v", err)
	}
	info, err := os.Stat(filepath.Join(histDir, "STOP"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("STOP file mode = %o, want 0600", mode)
	}
	st, err = historyconsentadapt.ReadStop(data)
	if err != nil || st.IsNone() {
		t.Fatalf("ReadStop(structured): (%v, %v)", st, err)
	}
	st.Match(func(got assistantwire.KBHistoryStop) {
		if !got.At.Equal(want.At) || got.Code != want.Code || got.Text != want.Text ||
			got.By != want.By || got.Source != want.Source ||
			got.Args["count"] != "2" || got.Args["method"] != "history_chats" {
			t.Fatalf("structured STOP mismatch: got %+v, want %+v", got, want)
		}
	}, func() { t.Fatal("expected Some") })

	if err := historyconsentadapt.RemoveStop(data); err != nil {
		t.Fatalf("RemoveStop: %v", err)
	}
	if err := historyconsentadapt.RemoveStop(data); err != nil {
		t.Fatalf("second RemoveStop must be idempotent: %v", err)
	}
}

type failCapture struct {
	kind string
	code string
	part string
}

func (f *failCapture) VisitInvalid(c fail.Code, p fail.Part) {
	f.kind, f.code, f.part = "invalid", c.Wire(), p.Wire()
}
func (f *failCapture) VisitRefused(c fail.Code)  { f.kind, f.code = "refused", c.Wire() }
func (f *failCapture) VisitMissing(c fail.Code)  { f.kind, f.code = "missing", c.Wire() }
func (f *failCapture) VisitConflict(c fail.Code) { f.kind, f.code = "conflict", c.Wire() }

func assertInvalidFail[T any](t *testing.T, label string, o outcome.Of[T, historyconsent.Fail], wantCode, wantPart string) {
	t.Helper()
	_, f := outcome.Unpack(o)
	if f == nil {
		t.Fatalf("%s: expected failure %s/%s, got Ok", label, wantCode, wantPart)
	}
	var cap failCapture
	f.Accept(&cap)
	if cap.kind != "invalid" || cap.code != wantCode || cap.part != wantPart {
		t.Fatalf("%s: got (%s, %s, %s), want (invalid, %s, %s)", label, cap.kind, cap.code, cap.part, wantCode, wantPart)
	}
}

func TestAdapterFailureCodesAndWireRoundTrips(t *testing.T) {
	assertInvalidFail(t, "ParseSourceID", historyconsent.ParseSourceID(" "), "historyconsent.source.empty", "source")
	assertInvalidFail(t, "ParseChatID", historyconsent.ParseChatID("\t"), "historyconsent.chat.empty", "chat")
	assertInvalidFail(t, "ParseCount", historyconsent.ParseCount(-1), "historyconsent.count.negative", "count")
	assertInvalidFail(t, "ParseDays", historyconsent.ParseDays(-1), "historyconsent.days.negative", "days")
	assertInvalidFail(t, "ParseReasonCode", historyconsent.ParseReasonCode("\n"), "historyconsent.reason_code.empty", "code")
	assertInvalidFail(t, "ParseReasonKey", historyconsent.ParseReasonKey(" "), "historyconsent.reason_arg_key.empty", "key")
	var zeroCode historyconsent.ReasonCode
	var zeroText historyconsent.ReasonText
	assertInvalidFail(t, "RestoreReason", historyconsent.RestoreReason(zeroCode, nil, zeroText), "historyconsent.reason.empty", "code")
	var zeroSource historyconsent.SourceID
	var zeroInstant instant.Instant
	assertInvalidFail(t, "RestorePlan", historyconsent.RestorePlan(
		zeroSource,
		historyconsent.NewPlanTimes(zeroInstant, opt.None[instant.Instant]()),
		nil,
		historyconsent.NewPlanConsent(nil, opt.None[historyconsent.Read]()),
	), "historyconsent.plan.no_source", "source")

	if got := historyconsentadapt.SourceID("Src/1").Wire(); got != "Src/1" {
		t.Fatalf("SourceID.Wire = %q", got)
	}
	if got := historyconsentadapt.ChatID("Chat:9").Wire(); got != "Chat:9" {
		t.Fatalf("ChatID.Wire = %q", got)
	}
	name, _ := outcome.Unpack(historyconsent.ParseChatName("General"))
	kind, _ := outcome.Unpack(historyconsent.ParseChatKind("group"))
	filing, _ := outcome.Unpack(historyconsent.ParseFiling("posts"))
	rc, _ := outcome.Unpack(historyconsent.ParseReasonCode("asked"))
	rk, _ := outcome.Unpack(historyconsent.ParseReasonKey("count"))
	rv, _ := outcome.Unpack(historyconsent.ParseReasonValue("7"))
	rt, _ := outcome.Unpack(historyconsent.ParseReasonText("owner stopped"))
	sb, _ := outcome.Unpack(historyconsent.ParseStopBy("tool"))
	cnt, _ := outcome.Unpack(historyconsent.ParseCount(19))
	days, _ := outcome.Unpack(historyconsent.ParseDays(365))
	if name.Wire() != "General" || kind.Wire() != "group" || filing.Wire() != "posts" ||
		rc.Wire() != "asked" || rk.Wire() != "count" || rv.Wire() != "7" ||
		rt.Wire() != "owner stopped" || sb.Wire() != "tool" ||
		cnt.Wire() != 19 || days.Wire() != 365 ||
		!historyconsent.FlagOn().Wire() || historyconsent.FlagOff().Wire() {
		t.Fatal("Wire round-trip mismatch across value objects")
	}
}
