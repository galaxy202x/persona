package channel

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/transcript"
)

func TestRunWaitFromAndQueued(t *testing.T) {
	base := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	later := base.Add(time.Hour)
	earlier := base.Add(-time.Hour)
	cases := []struct {
		name string
		run  Run
		want time.Time
	}{
		{"started only", Run{Started: base}, base},
		{"again after started", Run{Started: base, Again: later}, later},
		{"again before started ignored", Run{Started: base, Again: earlier}, base},
		{"again equal started ignored", Run{Started: base, Again: base}, base},
		{"held uses held at", Run{Started: base, Held: true, HeldAt: later}, later},
		{"held with zero held at uses started", Run{Started: base, Held: true}, base},
		{"not held ignores held at", Run{Started: base, HeldAt: later}, base},
		{"again beats held at", Run{Started: base, Held: true, HeldAt: later, Again: later.Add(time.Minute)}, later.Add(time.Minute)},
		{"again beats earlier held at", Run{Started: base, Held: true, HeldAt: later, Again: base.Add(2 * time.Hour)}, base.Add(2 * time.Hour)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.run.WaitFrom(); !got.Equal(tc.want) {
				t.Errorf("WaitFrom() = %v, want %v", got, tc.want)
			}
		})
	}
	r := &Run{Started: base, Held: true, HeldAt: later}
	for _, tc := range []struct {
		now  time.Time
		want bool
	}{
		{later.Add(QueuedMost - time.Nanosecond), true},
		{later.Add(QueuedMost), false},
		{later.Add(QueuedMost + time.Nanosecond), false},
		{later.Add(-time.Second), true},
	} {
		if got := r.Queued(tc.now); got != tc.want {
			t.Errorf("Queued(%v) = %v, want %v", tc.now, got, tc.want)
		}
	}
}

func TestRunAdvanceBase(t *testing.T) {
	cases := []struct {
		name            string
		run             Run
		last            int
		history         string
		renumbered      bool
		wantBase        int
		wantBaseHistory string
	}{
		{"forward", Run{Base: 5, BaseHistory: "h1"}, 10, "h1", false, 10, "h1"},
		{"backward ignored", Run{Base: 5, BaseHistory: "h1"}, 3, "h1", false, 5, "h1"},
		{"same history ignored", Run{Base: 10, BaseHistory: "h1"}, 8, "h1", false, 10, "h1"},
		{"history change with last", Run{Base: 5, BaseHistory: "h1"}, 7, "h2", false, 7, "h2"},
		{"history change zero last keeps base", Run{Base: 5, BaseHistory: "h1"}, 0, "h2", false, 5, "h2"},
		{"history change empty history keeps history", Run{Base: 5, BaseHistory: "h1"}, 0, "", false, 5, "h1"},
		{"renumbered lower", Run{Base: 10, BaseHistory: "h1"}, 2, "", true, 2, "h1"},
		{"renumbered zero keeps base", Run{Base: 10, BaseHistory: "h1"}, 0, "", true, 10, "h1"},
		{"renumbered with history", Run{Base: 10, BaseHistory: "h1"}, 0, "h2", true, 10, "h2"},
		{"first history learned", Run{Base: 5}, 5, "h1", false, 5, "h1"},
		{"first history with zero last", Run{Base: 5}, 0, "h1", false, 5, "h1"},
		{"empty history keeps history", Run{Base: 5, BaseHistory: "h1"}, 20, "", false, 20, "h1"},
		{"negative last ignored", Run{Base: 5, BaseHistory: "h1"}, -1, "h1", false, 5, "h1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.run
			r.advanceBase(tc.last, tc.history, tc.renumbered)
			if r.Base != tc.wantBase || r.BaseHistory != tc.wantBaseHistory {
				t.Errorf("advanceBase = Base %d History %q, want Base %d History %q", r.Base, r.BaseHistory, tc.wantBase, tc.wantBaseHistory)
			}
		})
	}
}

func TestRunHoldIn(t *testing.T) {
	t0 := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	now := t0.Add(2 * time.Hour)
	base := t0
	r := Run{
		ID: "run1", Channel: "feishu", ReplyTo: "msg1", MachineID: "m1", SessionID: "s1",
		TargetKind: "conversation", Label: "L", Base: 10, BaseHistory: "h1",
		MsgIDs: []string{"a"}, Probe: "p", Head: true, Started: base, Seen: true,
		ReceiptPending: true, Held: false, HeldAt: t0, Folded: []Folded{{ReplyTo: "old"}},
		Ext: map[string]string{"k": "v"}, Again: t0.Add(time.Minute), Recalled: true,
		FollowContinuations: true, RelatedIDs: []string{"r1"}, RelatedProbes: []string{"rp"},
		ToneCard: proto.ToneCardRef{ID: "card", Version: 2},
	}
	r.HoldIn(20, "h1", false, now)
	if r.Base != 20 || r.BaseHistory != "h1" {
		t.Errorf("HoldIn base = %d/%q, want 20/h1", r.Base, r.BaseHistory)
	}
	if !r.Started.Equal(base) || !r.HeldAt.Equal(now) {
		t.Errorf("HoldIn times = started %v heldAt %v, want %v/%v", r.Started, r.HeldAt, base, now)
	}
	if !r.Held || r.MsgIDs != nil || r.Probe != "" || r.Head || r.Seen || r.Folded != nil || !r.Again.IsZero() || r.FollowContinuations {
		t.Errorf("HoldIn did not reset run fields: %+v", r)
	}
	if r.ID != "run1" || r.Channel != "feishu" || r.ReplyTo != "msg1" || r.MachineID != "m1" || r.SessionID != "s1" || r.TargetKind != "conversation" || r.Label != "L" {
		t.Errorf("HoldIn changed identity fields: %+v", r)
	}
	if !r.ReceiptPending || !r.Recalled || !reflect.DeepEqual(r.Ext, map[string]string{"k": "v"}) || r.ToneCard != (proto.ToneCardRef{ID: "card", Version: 2}) {
		t.Errorf("HoldIn changed retained fields: %+v", r)
	}
	if !slices.Equal(r.RelatedIDs, []string{"r1"}) || !slices.Equal(r.RelatedProbes, []string{"rp"}) {
		t.Errorf("HoldIn changed related fields: %v %v", r.RelatedIDs, r.RelatedProbes)
	}
	zeroStarted := Run{Base: 1, BaseHistory: "h1"}
	zeroStarted.HoldIn(5, "h2", false, now)
	if !zeroStarted.Started.Equal(now) || !zeroStarted.HeldAt.Equal(now) || zeroStarted.Base != 5 || zeroStarted.BaseHistory != "h2" || !zeroStarted.Held {
		t.Errorf("HoldIn zero Started = %+v", zeroStarted)
	}
}

func TestRunFold(t *testing.T) {
	t0 := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	cases := []struct {
		name       string
		r, o       Run
		wantBase   int
		wantHist   string
		wantStart  time.Time
		wantHead   bool
		wantProbe  string
		wantMsgIDs []string
	}{
		{
			name:     "earlier base wins",
			r:        Run{Base: 10, BaseHistory: "h2", Started: t0.Add(time.Minute), MsgIDs: []string{"b"}, Probe: "rp"},
			o:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"a"}, Probe: "op"},
			wantBase: 5, wantHist: "h1", wantStart: t0, wantHead: false, wantProbe: "rp", wantMsgIDs: []string{"a", "b"},
		},
		{
			name:     "zero receiver base takes other",
			r:        Run{Base: 0, BaseHistory: "", Started: t0.Add(time.Minute), MsgIDs: []string{"b"}},
			o:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"a"}},
			wantBase: 5, wantHist: "h1", wantStart: t0, wantHead: false, wantProbe: "", wantMsgIDs: []string{"a", "b"},
		},
		{
			name:     "history rewrite from non-held earlier",
			r:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"}},
			o:        Run{Base: 5, BaseHistory: "h2", Started: t0.Add(time.Minute), MsgIDs: []string{"a"}},
			wantBase: 5, wantHist: "h2", wantStart: t0, wantHead: false, wantMsgIDs: []string{"a", "b"},
		},
		{
			name:     "history rewrite ignored from held earlier",
			r:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"}},
			o:        Run{Base: 5, BaseHistory: "h2", Held: true, Started: t0, MsgIDs: []string{"a"}},
			wantBase: 5, wantHist: "h1", wantStart: t0, wantHead: false, wantMsgIDs: []string{"a", "b"},
		},
		{
			name:     "later earlier history copied when receiver has none",
			r:        Run{Base: 5, BaseHistory: "", Started: t0, MsgIDs: []string{"b"}},
			o:        Run{Base: 7, BaseHistory: "h2", Started: t0, MsgIDs: []string{"a"}},
			wantBase: 5, wantHist: "h2", wantStart: t0, wantHead: false, wantMsgIDs: []string{"a", "b"},
		},
		{
			name:     "earlier base without history clears history",
			r:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"}},
			o:        Run{Base: 3, BaseHistory: "", Started: t0, MsgIDs: []string{"a"}},
			wantBase: 3, wantHist: "", wantStart: t0, wantHead: false, wantMsgIDs: []string{"a", "b"},
		},
		{
			name:     "head run earlier sets head",
			r:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"}, Probe: "rp"},
			o:        Run{Base: 1, BaseHistory: "h1", Head: true, Started: t0, Probe: "op"},
			wantBase: 1, wantHist: "h1", wantStart: t0, wantHead: true, wantProbe: "rp", wantMsgIDs: []string{"b"},
		},
		{
			name:     "unnamed unprobed non-held sets head",
			r:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"}, Probe: "rp"},
			o:        Run{Base: 5, BaseHistory: "h1", Started: t0},
			wantBase: 5, wantHist: "h1", wantStart: t0, wantHead: true, wantProbe: "rp", wantMsgIDs: []string{"b"},
		},
		{
			name:     "unnamed probed from base zero sets head",
			r:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"}},
			o:        Run{Base: 0, BaseHistory: "h1", Probe: "op", Started: t0},
			wantBase: 0, wantHist: "h1", wantStart: t0, wantHead: true, wantProbe: "op", wantMsgIDs: []string{"b"},
		},
		{
			name:     "unnamed probed from nonzero base does not set head",
			r:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"}},
			o:        Run{Base: 5, BaseHistory: "h1", Probe: "op", Started: t0},
			wantBase: 5, wantHist: "h1", wantStart: t0, wantHead: false, wantProbe: "op", wantMsgIDs: []string{"b"},
		},
		{
			name:     "unnamed held does not set head",
			r:        Run{Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"}},
			o:        Run{Base: 5, BaseHistory: "h1", Held: true, Started: t0},
			wantBase: 5, wantHist: "h1", wantStart: t0, wantHead: false, wantProbe: "", wantMsgIDs: []string{"b"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.r
			o := tc.o
			r.Fold(&o)
			if r.Base != tc.wantBase || r.BaseHistory != tc.wantHist || !r.Started.Equal(tc.wantStart) || r.Head != tc.wantHead || r.Probe != tc.wantProbe || !slices.Equal(r.MsgIDs, tc.wantMsgIDs) {
				t.Errorf("Fold = Base %d Hist %q Started %v Head %v Probe %q MsgIDs %v", r.Base, r.BaseHistory, r.Started, r.Head, r.Probe, r.MsgIDs)
			}
		})
	}
	r := Run{
		Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"b"},
		Folded: []Folded{{ReplyTo: "r-existing", Ext: map[string]string{"e": "1"}}},
		Ext:    map[string]string{"keep": "yes"},
	}
	o := Run{
		Base: 5, BaseHistory: "h1", Started: t0, MsgIDs: []string{"a"}, ReplyTo: "o-reply",
		Folded: []Folded{{ReplyTo: "o-old", Ext: map[string]string{"oe": "2"}}},
		Ext:    map[string]string{"oe": "ext"},
	}
	r.Fold(&o)
	wantFolded := []Folded{
		{ReplyTo: "r-existing", Ext: map[string]string{"e": "1"}},
		{ReplyTo: "o-old", Ext: map[string]string{"oe": "2"}},
		{ReplyTo: "o-reply", Ext: map[string]string{"oe": "ext"}},
	}
	if !reflect.DeepEqual(r.Folded, wantFolded) {
		t.Errorf("Folded = %+v, want %+v", r.Folded, wantFolded)
	}
	if !reflect.DeepEqual(r.Ext, map[string]string{"keep": "yes"}) {
		t.Errorf("Ext = %v, want unchanged", r.Ext)
	}
	o.MsgIDs[0] = "mutated-o"
	if r.MsgIDs[0] != "a" {
		t.Errorf("Fold aliased o.MsgIDs: %v", r.MsgIDs)
	}
	r.MsgIDs[0] = "mutated-r"
	if o.MsgIDs[0] != "mutated-o" {
		t.Errorf("Fold aliased r.MsgIDs: %v", o.MsgIDs)
	}
}

func TestTrimAnswer(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"empty", "", ""},
		{"plain", "  hello  \n", "hello"},
		{"blank lines", "\n\nhello\n\n", "hello"},
		{"indented code kept", "    code\n  more \n", "    code\n  more"},
		{"tab code kept", "\tcode\n  x  ", "\tcode\n  x"},
		{"blank then code", "\n\n    code\n", "    code"},
		{"blank then tab", "\n\tcode\n", "\tcode"},
		{"three spaces trimmed", "   three\n", "three"},
		{"ideographic space", "　wide　", "wide"},
		{"crlf blank then code", "\r\n\r\n    code\r\n", "    code"},
		{"all blank lines", "   \n   \n", ""},
		{"only tab newline", "\t\n", ""},
		{"newline tab", "\n\t", ""},
		{"spaces only", "    ", ""},
		{"space tab code", " \t code", "code"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TrimAnswer(tc.in); got != tc.want {
				t.Errorf("TrimAnswer(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestStopReasonAndStopped(t *testing.T) {
	if got := StopReason("a\n\tb  c"); got != "a b c" {
		t.Errorf("StopReason whitespace = %q", got)
	}
	if got := StopReason("   "); got != "" {
		t.Errorf("StopReason whitespace-only = %q", got)
	}
	exact := strings.Repeat("x", StoppedMost)
	if got := StopReason(exact); got != exact {
		t.Errorf("StopReason exact length changed: len=%d", len(got))
	}
	long := exact + "y"
	wantLong := exact + "…"
	if got := StopReason(long); got != wantLong {
		t.Errorf("StopReason long = %q, want 300 runes plus ellipsis", got)
	}
	cjkLong := strings.Repeat("中", StoppedMost+5)
	if got := StopReason(cjkLong); got != strings.Repeat("中", StoppedMost)+"…" {
		t.Errorf("StopReason CJK truncation mismatch: rune len=%d", len([]rune(got)))
	}
	notice := func(text string) proto.Item {
		return proto.Item{Role: "assistant", Kind: proto.KindNotice, Text: text}
	}
	tool := proto.Item{Role: "assistant", Kind: proto.KindToolUse}
	thinking := proto.Item{Role: "assistant", Kind: proto.KindThinking, Text: "hmm"}
	blankText := proto.Item{Role: "assistant", Kind: proto.KindText, Text: "  \n"}
	duration := proto.Item{Role: "assistant", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 1, Source: "native"}}
	cases := []struct {
		name  string
		items []proto.Item
		want  string
	}{
		{"nil", nil, ""},
		{"assistant text", []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: "hi"}}, ""},
		{"interrupted", []proto.Item{notice(transcript.InterruptedNotice)}, transcript.InterruptedNotice},
		{"interrupted padded", []proto.Item{notice("  " + transcript.InterruptedNotice + " ")}, transcript.InterruptedNotice},
		{"api error", []proto.Item{notice(transcript.APIErrorPrefix + "boom")}, transcript.APIErrorPrefix + "boom"},
		{"api error multiline", []proto.Item{notice(transcript.APIErrorPrefix + "boom\n details")}, transcript.APIErrorPrefix + "boom details"},
		{"api error long", []proto.Item{notice(transcript.APIErrorPrefix + strings.Repeat("z", StoppedMost+10))}, transcript.APIErrorPrefix + strings.Repeat("z", 293) + "…"},
		{"other notice", []proto.Item{notice("goals")}, ""},
		{"task notice interrupted", []proto.Item{{Role: "assistant", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, Task: &proto.TaskNote{Kind: "agent"}}}, ""},
		{"trailing thinking skipped", []proto.Item{notice(transcript.InterruptedNotice), thinking}, transcript.InterruptedNotice},
		{"trailing blank text skipped", []proto.Item{notice(transcript.InterruptedNotice), blankText}, transcript.InterruptedNotice},
		{"trailing duration skipped", []proto.Item{notice(transcript.InterruptedNotice), duration}, transcript.InterruptedNotice},
		{"trailing compact struct skipped", []proto.Item{notice(transcript.InterruptedNotice), {Role: "assistant", Kind: proto.KindNotice, Compact: &proto.Compact{}}}, transcript.InterruptedNotice},
		{"trailing compacted notice skipped", []proto.Item{notice(transcript.InterruptedNotice), notice(transcript.CompactedNotice)}, transcript.InterruptedNotice},
		{"trailing summary notice skipped", []proto.Item{notice(transcript.InterruptedNotice), notice(transcript.CompactSummaryNotice)}, transcript.InterruptedNotice},
		{"trailing compact notice skipped", []proto.Item{notice(transcript.InterruptedNotice), notice(transcript.CompactNotice)}, transcript.InterruptedNotice},
		{"trailing tool stops", []proto.Item{notice(transcript.InterruptedNotice), tool}, ""},
		{"trailing other notice wins", []proto.Item{notice(transcript.InterruptedNotice), notice("goals")}, ""},
		{"last notice wins", []proto.Item{notice(transcript.APIErrorPrefix + "x"), notice(transcript.InterruptedNotice)}, transcript.InterruptedNotice},
		{"last task notice wins", []proto.Item{notice(transcript.InterruptedNotice), {Role: "assistant", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, Task: &proto.TaskNote{Kind: "agent"}}}, ""},
		{"blank notice stops", []proto.Item{notice(transcript.InterruptedNotice), notice("  ")}, ""},
		{"task compaction notice stops", []proto.Item{notice(transcript.InterruptedNotice), {Role: "assistant", Kind: proto.KindNotice, Text: transcript.CompactedNotice, Task: &proto.TaskNote{Kind: "agent"}}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Stopped(tc.items); got != tc.want {
				t.Errorf("Stopped() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWorkingAndBackground(t *testing.T) {
	cases := []struct {
		name string
		s    proto.Session
		want bool
	}{
		{"working", proto.Session{Status: proto.StatusWorking}, true},
		{"offline working", proto.Session{Status: proto.StatusOffline}, false},
		{"offline starting", proto.Session{Status: proto.StatusOffline, Starting: true}, false},
		{"offline compaction running", proto.Session{Status: proto.StatusOffline, Compaction: &proto.Compaction{State: proto.CompactionRunning}}, false},
		{"idle starting", proto.Session{Status: proto.StatusIdle, Starting: true}, true},
		{"idle compaction running", proto.Session{Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionRunning}}, true},
		{"idle compaction done", proto.Session{Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionDone}}, false},
		{"done compaction running", proto.Session{Status: proto.StatusDone, Compaction: &proto.Compaction{State: proto.CompactionRunning}}, true},
		{"blocked", proto.Session{Status: proto.StatusBlocked}, false},
		{"unknown", proto.Session{Status: proto.StatusUnknown}, false},
		{"empty", proto.Session{}, false},
	}
	for _, tc := range cases {
		if got := Working(tc.s); got != tc.want {
			t.Errorf("Working(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	s := proto.Session{
		Background: []proto.BackgroundTask{{ID: "a"}, {ID: "b", Daemon: true}, {ID: "c"}},
		Subagents:  []proto.Subagent{{ID: "x", Running: true}, {ID: "y", Running: false}, {ID: "z", Running: true}},
	}
	if got := Background(s); got != 4 {
		t.Errorf("Background() = %d, want 4", got)
	}
	if got := Background(proto.Session{}); got != 0 {
		t.Errorf("Background(empty) = %d, want 0", got)
	}
	if got := Background(proto.Session{Background: []proto.BackgroundTask{{Daemon: true}}, Subagents: []proto.Subagent{{Running: false}}}); got != 0 {
		t.Errorf("Background(daemon/stopped) = %d, want 0", got)
	}
}

func TestProbeExtraction(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		fallbacks []string
		want      string
	}{
		{"simple", "hello", nil, "hello"},
		{"trimmed", "  hello world  ", nil, "hello world"},
		{"first nonblank line", "\n\n  line one  \nline two", nil, "line one"},
		{"internal spaces kept", "  a   b  ", nil, "a   b"},
		{"crlf line", "abc\r\ndef", nil, "abc"},
		{"fallback used", "", []string{"  ", "fallback\nmore"}, "fallback"},
		{"first fallback", "", []string{"a", "b"}, "a"},
		{"all blank", "   \n\t", nil, ""},
		{"empty all", "", []string{"", "  \n"}, ""},
		{"skip blank fallback", "", []string{"  \n", "x"}, "x"},
		{"ascii truncation", "abcdefghijklmnopqrstuvwxyz", nil, "abcdefghijklmnopqrstuvwx"},
		{"cjk truncation", strings.Repeat("中", 25), nil, strings.Repeat("中", 24)},
		{"cjk exact", strings.Repeat("中", 24), nil, strings.Repeat("中", 24)},
		{"emoji truncation", strings.Repeat("😀", 25), nil, strings.Repeat("😀", 24)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Probe(tc.text, tc.fallbacks...); got != tc.want {
				t.Errorf("Probe(%q, %v) = %q, want %q", tc.text, tc.fallbacks, got, tc.want)
			}
		})
	}
}

func TestDurationFormatting(t *testing.T) {
	cases := []struct {
		lang i18n.Lang
		d    time.Duration
		want string
	}{
		{i18n.En, 0, "0s"},
		{i18n.En, 999 * time.Millisecond, "1s"},
		{i18n.En, 499 * time.Millisecond, "0s"},
		{i18n.En, 500 * time.Millisecond, "1s"},
		{i18n.En, 59*time.Second + 400*time.Millisecond, "59s"},
		{i18n.En, 59*time.Second + 500*time.Millisecond, "1m 0s"},
		{i18n.En, time.Minute, "1m 0s"},
		{i18n.En, 61 * time.Second, "1m 1s"},
		{i18n.En, 3599 * time.Second, "59m 59s"},
		{i18n.En, 3600 * time.Second, "1h 0m"},
		{i18n.En, 3661 * time.Second, "1h 1m"},
		{i18n.En, 86399 * time.Second, "23h 59m"},
		{i18n.En, 25*time.Hour + time.Minute + time.Second, "25h 1m"},
		{i18n.ZhHans, 12 * time.Second, "12 秒"},
		{i18n.ZhHans, 185 * time.Second, "3 分 5 秒"},
		{i18n.ZhHans, time.Hour, "1 小时 0 分"},
		{i18n.Ja, 12 * time.Second, "12秒"},
		{i18n.Ja, 185 * time.Second, "3分5秒"},
		{i18n.Ja, time.Hour, "1時間0分"},
	}
	for _, tc := range cases {
		if got := Duration(tc.lang, tc.d); got != tc.want {
			t.Errorf("Duration(%s, %v) = %q, want %q", tc.lang, tc.d, got, tc.want)
		}
	}
}

func TestRunCheckTransitions(t *testing.T) {
	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	en := i18n.En
	zh := i18n.Lang("xx")
	existsOnline := Look{Now: now, Exists: true, Online: true, Lang: en}
	t.Run("run timeout boundary", func(t *testing.T) {
		r := &Run{Started: now.Add(-RunMost), Seen: true}
		if got := r.Check(existsOnline); got.Do != Read {
			t.Errorf("age == RunMost: %+v, want Read", got)
		}
		r = &Run{Started: now.Add(-RunMost - time.Nanosecond), Seen: true}
		got := r.Check(existsOnline)
		wantNote := "Still not done after 4h 0m, so I stopped waiting. Check the result in the app."
		if got.Do != Finish || got.End != EndGaveUp || got.Note != wantNote {
			t.Errorf("age > RunMost: %+v, want Finish gave_up note %q", got, wantNote)
		}
	})
	t.Run("held timeout boundary", func(t *testing.T) {
		r := &Run{Started: now.Add(-HeldMost), Held: true, Seen: true}
		if got := r.Check(existsOnline); got.Do != Read {
			t.Errorf("held age == HeldMost: %+v, want Read", got)
		}
		r = &Run{Started: now.Add(-HeldMost - time.Nanosecond), Held: true, Seen: true}
		got := r.Check(existsOnline)
		if got.Do != Finish || got.End != EndGaveUp || !strings.Contains(got.Note, "2h 0m") {
			t.Errorf("held age > HeldMost: %+v", got)
		}
		r = &Run{Started: now.Add(-RunMost), Held: true, Seen: true}
		if got := r.Check(existsOnline); got.Do != Finish || got.End != EndGaveUp {
			t.Errorf("held age == RunMost still finishes: %+v", got)
		}
	})
	t.Run("timeout end kind and language", func(t *testing.T) {
		age := RunMost + time.Nanosecond
		cases := []struct {
			name string
			run  Run
			look Look
			end  End
			note string
		}{
			{"offline", Run{Started: now.Add(-age)}, Look{Now: now, Exists: true, Online: true, Offline: true, Lang: en}, EndOffline, "Still not done after 4h 0m, so I stopped waiting. Check the result in the app."},
			{"missing and offline machine", Run{Started: now.Add(-age)}, Look{Now: now, Lang: en}, EndOffline, "Still not done after 4h 0m, so I stopped waiting. Check the result in the app."},
			{"missing but online machine", Run{Started: now.Add(-age)}, Look{Now: now, Online: true, Lang: en}, EndGaveUp, "Still not done after 4h 0m, so I stopped waiting. Check the result in the app."},
			{"exists offline machine flag false", Run{Started: now.Add(-age)}, Look{Now: now, Exists: true, Lang: en}, EndGaveUp, "Still not done after 4h 0m, so I stopped waiting. Check the result in the app."},
			{"unknown language defaults zh", Run{Started: now.Add(-age)}, Look{Now: now, Exists: true, Online: true, Lang: zh}, EndGaveUp, "已经 4 小时 0 分 了还没做完，先不等了；结果到 App 里看。"},
			{"ja", Run{Started: now.Add(-age)}, Look{Now: now, Exists: true, Online: true, Lang: i18n.Ja}, EndGaveUp, "4時間0分経っても終わらないため、待つのをやめました。結果はAppで確認してください。"},
		}
		for _, tc := range cases {
			r := tc.run
			got := r.Check(tc.look)
			if got.Do != Finish || got.End != tc.end || got.Note != tc.note {
				t.Errorf("%s: Check = %+v, want Finish end %q note %q", tc.name, got, tc.end, tc.note)
			}
		}
	})
	t.Run("missing after grace uses wait from", func(t *testing.T) {
		base := now.Add(-MissingAfter)
		r := &Run{Started: base}
		if got := r.Check(Look{Now: now, Online: true, Lang: en}); got.Do != Wait {
			t.Errorf("missing at exact grace: %+v, want Wait", got)
		}
		r = &Run{Started: base.Add(-time.Nanosecond)}
		got := r.Check(Look{Now: now, Online: true, Lang: en})
		if got.Do != Finish || got.End != EndGone || got.Note != "This chat is gone (closed or deleted)." {
			t.Errorf("missing past grace: %+v", got)
		}
		r = &Run{Started: base.Add(-time.Hour), Held: true, HeldAt: base.Add(-time.Nanosecond)}
		if got := r.Check(Look{Now: now, Online: true, Lang: en}); got.Do != Finish || got.End != EndGone {
			t.Errorf("missing past grace with held at: %+v", got)
		}
		r = &Run{Started: base.Add(-time.Hour), Held: true, HeldAt: base, Again: base.Add(-time.Nanosecond)}
		if got := r.Check(Look{Now: now, Online: true, Lang: en}); got.Do != Finish || got.End != EndGone {
			t.Errorf("missing past grace with again: %+v", got)
		}
		r = &Run{Started: base.Add(-time.Hour)}
		if got := r.Check(Look{Now: now, Online: false, Lang: en}); got.Do != Wait {
			t.Errorf("missing without online machine: %+v, want Wait", got)
		}
	})
	t.Run("working waiting and graces", func(t *testing.T) {
		r := &Run{Started: now}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Working: true, Lang: en}); got.Do != Wait || !r.Seen {
			t.Errorf("working: %+v Seen=%v, want Wait and Seen=true", got, r.Seen)
		}
		r = &Run{Started: now}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Waiting: true, Lang: en}); got.Do != Wait || r.Seen {
			t.Errorf("waiting: %+v Seen=%v, want Wait and Seen=false", got, r.Seen)
		}
		r = &Run{Started: now.Add(-QuietGrace + time.Nanosecond)}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Lang: en}); got.Do != Wait {
			t.Errorf("unseen within quiet grace: %+v, want Wait", got)
		}
		r = &Run{Started: now.Add(-QuietGrace)}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Lang: en}); got.Do != Read {
			t.Errorf("unseen at quiet grace: %+v, want Read", got)
		}
		r = &Run{Started: now.Add(-QuietGrace), Seen: true}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Offline: true, Lang: en}); got.Do != Wait {
			t.Errorf("offline within grace: %+v, want Wait", got)
		}
		r = &Run{Started: now.Add(-OfflineGrace), Seen: true}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Offline: true, Lang: en}); got.Do != Read {
			t.Errorf("offline at grace: %+v, want Read", got)
		}
		r = &Run{Started: now.Add(-OfflineGrace + time.Nanosecond), Seen: true}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Offline: true, Lang: en}); got.Do != Wait {
			t.Errorf("offline within grace minus epsilon: %+v, want Wait", got)
		}
		r = &Run{Started: now.Add(-30 * time.Second), Seen: false}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Offline: true, Lang: en}); got.Do != Wait {
			t.Errorf("unseen offline past quiet grace within offline grace: %+v, want Wait", got)
		}
		r = &Run{Started: now.Add(-OfflineGrace), Seen: false}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Offline: true, Lang: en}); got.Do != Read {
			t.Errorf("unseen offline at grace: %+v, want Read", got)
		}
		r = &Run{Started: now.Add(-time.Hour), Seen: true}
		if got := r.Check(Look{Now: now, Exists: true, Online: true, Lang: en}); got.Do != Read {
			t.Errorf("default read: %+v, want Read", got)
		}
	})
}

func TestEndOfPrecedence(t *testing.T) {
	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	cases := []struct {
		name string
		rd   Reading
		look Look
		want End
	}{
		{"interrupted beats all", Reading{Stopped: transcript.InterruptedNotice, Completed: true, Answer: "x"}, Look{Now: now, Failed: true, Offline: true}, EndStopped},
		{"api error beats offline", Reading{Stopped: transcript.APIErrorPrefix + "x", Completed: true, Answer: "x"}, Look{Now: now, Offline: true}, EndError},
		{"failed beats offline", Reading{Completed: true, Answer: "x"}, Look{Now: now, Failed: true, Offline: true}, EndError},
		{"offline completed with answer", Reading{Completed: true, Answer: "x"}, Look{Now: now, Offline: true}, EndDone},
		{"offline completed blank answer", Reading{Completed: true, Answer: "  "}, Look{Now: now, Offline: true}, EndOffline},
		{"offline incomplete with answer", Reading{Answer: "x"}, Look{Now: now, Offline: true}, EndOffline},
		{"offline no answer", Reading{}, Look{Now: now, Offline: true}, EndOffline},
		{"plain done", Reading{Answer: "x"}, Look{Now: now}, EndDone},
		{"other stopped", Reading{Stopped: "other", Answer: "x"}, Look{Now: now}, EndDone},
	}
	for _, tc := range cases {
		if got := endOf(tc.rd, tc.look); got != tc.want {
			t.Errorf("%s: endOf = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestRunDecideTransitions(t *testing.T) {
	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	en := i18n.En
	t.Run("held unrelated wins", func(t *testing.T) {
		r := &Run{Held: true, Started: now.Add(-time.Hour)}
		rd := Reading{Answer: "x", Unrelated: true, InFlight: true, Stopped: transcript.InterruptedNotice, Last: 9, History: "h", Rescanned: true}
		got := r.Decide(rd, Look{Now: now, Background: 2, Lang: en})
		want := &Result{Quiet: true, End: EndUnrelated, Last: 9, History: "h", Rescanned: true}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("Decide = %+v, want %+v", got, want)
		}
	})
	t.Run("in flight gate", func(t *testing.T) {
		r := &Run{Started: now.Add(-time.Hour)}
		last := now.Add(-InFlightMost + time.Nanosecond)
		if got := r.Decide(Reading{InFlight: true, LastItemAt: last, Answer: "x"}, Look{Now: now, Lang: en}); got != nil {
			t.Errorf("in flight within window = %+v, want nil", got)
		}
		if got := r.Decide(Reading{InFlight: true, LastItemAt: now.Add(time.Minute), Answer: "x"}, Look{Now: now, Lang: en}); got != nil {
			t.Errorf("in flight future timestamp = %+v, want nil", got)
		}
		if got := r.Decide(Reading{InFlight: true, LastItemAt: now.Add(-InFlightMost), Answer: "x"}, Look{Now: now, Lang: en}); got == nil {
			t.Error("in flight at window boundary = nil, want result")
		}
		if got := r.Decide(Reading{InFlight: true, Answer: "x"}, Look{Now: now, Lang: en}); got == nil {
			t.Error("in flight with zero LastItemAt = nil, want result")
		}
		if got := r.Decide(Reading{InFlight: true, LastItemAt: last, Stopped: transcript.InterruptedNotice}, Look{Now: now, Lang: en}); got == nil {
			t.Error("in flight with stopped reason = nil, want result")
		}
		if got := r.Decide(Reading{InFlight: true, LastItemAt: last}, Look{Now: now, Failed: true, Lang: en}); got == nil {
			t.Error("in flight with failed look = nil, want result")
		}
	})
	t.Run("blank answer waits", func(t *testing.T) {
		r := &Run{Started: now.Add(-time.Hour)}
		if got := r.Decide(Reading{Answer: "   "}, Look{Now: now, Background: 2, Lang: en}); got != nil {
			t.Errorf("blank answer with background = %+v, want nil", got)
		}
		held := &Run{Held: true, Started: now.Add(-time.Hour), HeldAt: now.Add(-HeldIdleMost + time.Nanosecond)}
		if got := held.Decide(Reading{Answer: ""}, Look{Now: now, Lang: en}); got != nil {
			t.Errorf("held within idle grace = %+v, want nil", got)
		}
		held = &Run{Held: true, Started: now.Add(-time.Hour), HeldAt: now.Add(-HeldIdleMost)}
		got := held.Decide(Reading{Answer: "", Stopped: transcript.InterruptedNotice, Last: 4, History: "h", Rescanned: true}, Look{Now: now, Lang: en})
		want := &Result{Quiet: true, Last: 4, History: "h", Rescanned: true, Stopped: transcript.InterruptedNotice, End: EndStopped}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("held quiet end = %+v, want %+v", got, want)
		}
		heldOffline := &Run{Held: true, Started: now.Add(-time.Hour), HeldAt: now.Add(-HeldIdleMost)}
		got = heldOffline.Decide(Reading{Completed: true, Answer: "  "}, Look{Now: now, Offline: true, Lang: en})
		if got == nil || got.End != EndOffline || !got.Quiet {
			t.Errorf("held quiet offline = %+v, want quiet EndOffline", got)
		}
		unseen := &Run{Started: now.Add(-EmptyGrace + time.Nanosecond)}
		if got := unseen.Decide(Reading{}, Look{Now: now, Lang: en}); got != nil {
			t.Errorf("unseen within empty grace = %+v, want nil", got)
		}
		unseen = &Run{Started: now.Add(-EmptyGrace)}
		got = unseen.Decide(Reading{Stopped: transcript.APIErrorPrefix + "x", Last: 3, History: "h"}, Look{Now: now, Lang: en})
		want = &Result{Last: 3, History: "h", Stopped: transcript.APIErrorPrefix + "x", End: EndError}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("unseen past empty grace = %+v, want %+v", got, want)
		}
		seen := &Run{Started: now, Seen: true}
		got = seen.Decide(Reading{Last: 1}, Look{Now: now, Lang: en})
		if got == nil || got.End != EndDone || got.Quiet || got.Answer != "" {
			t.Errorf("seen blank answer = %+v, want empty done result", got)
		}
	})
	t.Run("nonblank answer results", func(t *testing.T) {
		r := &Run{Started: now.Add(-time.Hour)}
		rd := Reading{Answer: "done", Mixed: true, Stopped: transcript.InterruptedNotice, Last: 7, History: "h2", Rescanned: true}
		got := r.Decide(rd, Look{Now: now, Lang: en})
		want := &Result{Answer: "done", Mixed: true, Last: 7, History: "h2", Rescanned: true, End: EndStopped}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("nonblank answer = %+v, want %+v", got, want)
		}
		got = r.Decide(Reading{Answer: "done"}, Look{Now: now, Offline: true, Lang: en})
		if got == nil || got.End != EndOffline || got.Answer != "done" {
			t.Errorf("offline answer = %+v", got)
		}
		got = r.Decide(Reading{Answer: "done", Completed: true}, Look{Now: now, Offline: true, Lang: en})
		if got == nil || got.End != EndDone {
			t.Errorf("offline completed answer = %+v", got)
		}
		for count, wantNote := range map[int]string{
			1: "1 background task is still running. I'll tell you when it's done.",
			2: "2 background tasks are still running. I'll tell you when they're done.",
		} {
			got = r.Decide(Reading{Answer: "work"}, Look{Now: now, Background: count, Lang: en})
			if got == nil || !got.Held || got.End != EndDone || got.Note != wantNote || got.Stopped != "" || got.Quiet {
				t.Errorf("background %d = %+v, want note %q", count, got, wantNote)
			}
		}
	})
}

func TestRunFind(t *testing.T) {
	t0 := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	items := []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "hello probe here", ClientMsgID: "other", TS: t0},
		{Role: "assistant", Kind: proto.KindText, Text: "hello probe here", TS: t0},
		{Role: "user", Kind: proto.KindNotice, Text: "hello probe here", TS: t0},
		{Role: "user", Kind: proto.KindText, Text: "hello probe here", TS: t0.Add(-time.Minute)},
		{Role: "user", Kind: proto.KindText, Text: "hello probe here", TS: t0},
		{Role: "user", Kind: proto.KindText, Text: "no match", TS: t0.Add(time.Hour)},
	}
	if i, ok := (&Run{Head: true, MsgIDs: []string{"x"}}).Find(nil, nil); i != 0 || !ok {
		t.Errorf("Head Find = (%d, %v), want (0, true)", i, ok)
	}
	if i, ok := (&Run{}).Find(items, nil); i != 0 || !ok {
		t.Errorf("unnamed Find = (%d, %v), want (0, true)", i, ok)
	}
	r := &Run{MsgIDs: []string{"m1"}, Probe: "probe", Started: t0}
	withID := append([]proto.Item{{Role: "user", Kind: proto.KindText, Text: "x", ClientMsgID: "m1", TS: t0.Add(-time.Hour)}}, items...)
	if i, ok := r.Find(withID, nil); i != 0 || !ok {
		t.Errorf("MsgID priority Find = (%d, %v), want (0, true)", i, ok)
	}
	if i, ok := r.Find(items, nil); i != 4 || !ok {
		t.Errorf("probe fallback Find = (%d, %v), want (4, true)", i, ok)
	}
	noMatch := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "other", ClientMsgID: "m1x", TS: t0}}
	if i, ok := r.Find(noMatch, nil); i != 0 || ok {
		t.Errorf("no match Find = (%d, %v), want (0, false)", i, ok)
	}
	if i, ok := (&Run{MsgIDs: []string{"m1"}, Probe: ""}).Find(items, nil); i != 0 || ok {
		t.Errorf("MsgID missing without probe Find = (%d, %v), want (0, false)", i, ok)
	}
	zeroTS := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "probe"}}
	if i, ok := r.Find(zeroTS, nil); i != 0 || !ok {
		t.Errorf("zero timestamp probe Find = (%d, %v), want (0, true)", i, ok)
	}
	custom := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "nothing"}, {Role: "user", Kind: proto.KindText, Text: "nothing"}}
	holds := func(it proto.Item) bool { return it.Text == "nothing" }
	if i, ok := r.Find(custom, holds); i != 0 || !ok {
		t.Errorf("custom holds Find = (%d, %v), want (0, true)", i, ok)
	}
	emptyProbe := &Run{Probe: "probe", Started: t0}
	allowTagged := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "probe", ClientMsgID: "tagged", TS: t0}}
	if i, ok := emptyProbe.Find(allowTagged, nil); i != 0 || !ok {
		t.Errorf("no MsgIDs probe Find = (%d, %v), want (0, true)", i, ok)
	}
	againRun := &Run{MsgIDs: []string{"m1"}, Probe: "probe", Started: t0.Add(-time.Hour), Again: t0}
	beforeAgain := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "probe", TS: t0.Add(-time.Minute)}}
	if i, ok := againRun.Find(beforeAgain, nil); i != 0 || ok {
		t.Errorf("probe before Again Find = (%d, %v), want (0, false)", i, ok)
	}
	atAgain := []proto.Item{{Role: "user", Kind: proto.KindText, Text: "probe", TS: t0}}
	if i, ok := againRun.Find(atAgain, nil); i != 0 || !ok {
		t.Errorf("probe at Again Find = (%d, %v), want (0, true)", i, ok)
	}
}
