package channel

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
)

func TestValidIDPatternBoundaries(t *testing.T) {
	valid := []string{
		"a",
		"ab",
		"a_b",
		"app",
		"feishu",
		"lark_agent",
		"abc123",
		"a_b_1",
		"abcdef1",
		"abcdefgh",
		"a1b2c3d",
		"abcdef123",
		"deadbeefz",
		"a1b2c3d4e",
		"facefeed_",
		"g" + strings.Repeat("z", 31),
		"a" + strings.Repeat("a", 31),
	}
	for _, id := range valid {
		if !ValidID(id) {
			t.Errorf("ValidID(%q) = false, want true", id)
		}
	}
	invalid := []string{
		"",
		"1abc",
		"Abc",
		"ABC",
		"_abc",
		"-abc",
		"a-b",
		"a b",
		"a.b",
		"é",
		"a\n",
		"a\x00b",
		"abcdef12",
		"deadbeef",
		"a1b2c3d4",
		"facefeed",
		"g" + strings.Repeat("z", 32),
		strings.Repeat("a", 8),
	}
	for _, id := range invalid {
		if ValidID(id) {
			t.Errorf("ValidID(%q) = true, want false", id)
		}
	}
}

func TestNewAskFieldsAndTitle(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	created := now.Add(-time.Minute)
	qs := []proto.Question{{Question: "Q?", Options: []proto.QuestionOption{{Label: "A"}}}}
	ix := proto.Interaction{
		ID:           "ix1",
		MachineID:    "m1",
		SessionID:    "s1",
		SessionTitle: "  hello\nworld ",
		Cwd:          "/Users/someone/project",
		Kind:         proto.IxPermission,
		Questions:    qs,
		CreatedAt:    created,
		ToolName:     "ask_user",
		Resumable:    true,
	}
	a := NewAsk("feishu", ix, now)
	if a.ID != "ix1" || a.Channel != "feishu" || a.MachineID != "m1" || a.SessionID != "s1" || a.Kind != proto.IxPermission {
		t.Errorf("NewAsk identity = %+v", a)
	}
	if a.Title != "hello\nworld" {
		t.Errorf("NewAsk Title = %q, want %q", a.Title, "hello\nworld")
	}
	if !a.At.Equal(now) || !a.CreatedAt.Equal(created) || !a.Later {
		t.Errorf("NewAsk times/later = at %v created %v later %v", a.At, a.CreatedAt, a.Later)
	}
	if !reflect.DeepEqual(a.Questions, qs) {
		t.Errorf("NewAsk Questions = %+v, want %+v", a.Questions, qs)
	}
	if len(a.Options) != 0 || len(a.Answers) != 0 || a.Step != 0 {
		t.Errorf("NewAsk unexpected fields: options=%v answers=%v step=%d", a.Options, a.Answers, a.Step)
	}
	if (NewAsk("app", proto.Interaction{ToolName: "ask_user"}, now)).Later {
		t.Error("ask_user without Resumable marked Later")
	}
	if (NewAsk("app", proto.Interaction{Resumable: true}, now)).Later {
		t.Error("non-ask_user with Resumable marked Later")
	}
	titleCases := []struct {
		name, sessionTitle, cwd, want string
	}{
		{"plain title wins", "Plain title", "/a/b", "Plain title"},
		{"empty title ignores cwd", "", "/a/b", ""},
		{"blank title falls back to cwd base", "   ", "/x/y", "y"},
		{"injected-only title falls back to cwd base", "<system-reminder>only</system-reminder>", "/x/y", "y"},
		{"context block title is used when present", `<persona-context kind="context" title="Old" url=""></persona-context>`, "/a/b/", "Old"},
		{"untitled context falls back to trailing slash base", `<persona-context kind="context" url=""></persona-context>`, "/a/b/", "b"},
		{"start script title falls back to cwd base", ". /tmp/agent-start-1.sh", "/x/y", "y"},
		{"blank title with empty cwd", "   ", "", ""},
		{"cwd root base", "<system-reminder>x</system-reminder>", "/", "/"},
	}
	for _, tc := range titleCases {
		t.Run(tc.name, func(t *testing.T) {
			got := NewAsk("app", proto.Interaction{SessionTitle: tc.sessionTitle, Cwd: tc.cwd}, now).Title
			if got != tc.want {
				t.Errorf("Title = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsApprovalWordVocabulary(t *testing.T) {
	count := 0
	for _, w := range yes {
		count++
		for _, variant := range []string{w, strings.ToUpper(w), "  " + w + "  ", w + "。"} {
			if !IsApprovalWord(variant) {
				t.Errorf("IsApprovalWord(%q) = false, want true (from %q)", variant, w)
			}
		}
	}
	for _, w := range no {
		count++
		for _, variant := range []string{w, strings.ToUpper(w), w + "!", w + "?"} {
			if !IsApprovalWord(variant) {
				t.Errorf("IsApprovalWord(%q) = false, want true (from %q)", variant, w)
			}
		}
	}
	for _, w := range planApprove {
		count++
		if !IsApprovalWord(w) {
			t.Errorf("IsApprovalWord(%q) = false, want true", w)
		}
	}
	if count == 0 {
		t.Fatal("no approval words checked")
	}
	for _, w := range planRun {
		if IsApprovalWord(w) {
			t.Errorf("IsApprovalWord(%q) = true, want false (plan run word)", w)
		}
	}
	for _, s := range []string{"", "   ", "maybe", "yes no", "approve please", "。允许", "允许 。", "allow now", "好的呀", "不行吧"} {
		if IsApprovalWord(s) {
			t.Errorf("IsApprovalWord(%q) = true, want false", s)
		}
	}
}

func TestNumberParsing(t *testing.T) {
	cases := []struct {
		text string
		n    int
		ok   bool
	}{
		{"1", 1, true},
		{" 2 ", 2, true},
		{"1。", 1, true},
		{"1、", 1, true},
		{"1!", 1, true},
		{"1！", 1, true},
		{"1?", 0, false},
		{"1？", 0, false},
		{"1。?", 0, false},
		{"１２", 12, true},
		{"1２", 12, true},
		{"１０", 10, true},
		{"0", 0, false},
		{"00", 0, false},
		{"01", 0, false},
		{"０", 0, false},
		{"０１", 0, false},
		{"", 0, false},
		{"   ", 0, false},
		{"+1", 0, false},
		{"-1", 0, false},
		{"1_0", 0, false},
		{"1e2", 0, false},
		{"1 2", 0, false},
		{"1.5", 0, false},
		{"( 1 )", 0, false},
		{"((1))", 0, false},
		{"(1", 0, false},
		{"1]", 0, false},
		{"()", 0, false},
		{"(1)", 1, true},
		{"（1）", 1, true},
		{"【1】", 1, true},
		{"[1]", 1, true},
		{"「1」", 1, true},
		{"『1』", 1, true},
		{"（１２）", 12, true},
		{"1)", 1, true},
		{"1）", 1, true},
		{"①", 1, true},
		{"⑳", 20, true},
		{"①。", 1, true},
		{"①?", 0, false},
		{"（①）", 0, false},
		{"①①", 0, false},
		{"⑴", 0, false},
		{"㉑", 0, false},
		{strings.Repeat("9", 400), 0, false},
	}
	for _, tc := range cases {
		n, ok := number(tc.text)
		if ok != tc.ok || (ok && n != tc.n) {
			t.Errorf("number(%q) = (%d, %v), want (%d, %v)", tc.text, n, ok, tc.n, tc.ok)
		}
	}
	for i := 1; i <= circledMax; i++ {
		r := rune(circledOne + i - 1)
		if n, ok := number(string(r)); !ok || n != i {
			t.Errorf("number(%q) = (%d, %v), want (%d, true)", string(r), n, ok, i)
		}
	}
}

func TestReadAnswerPermission(t *testing.T) {
	cases := []struct {
		text      string
		allow     bool
		hasAllow  bool
		wantAgain string
	}{
		{"允许", true, true, ""},
		{"同意", true, true, ""},
		{"批准", true, true, ""},
		{"yes", true, true, ""},
		{"YES!", true, true, ""},
		{"allow", true, true, ""},
		{"approved", true, true, ""},
		{"許可", true, true, ""},
		{"拒绝", false, true, ""},
		{"不批准", false, true, ""},
		{"no", false, true, ""},
		{"deny", false, true, ""},
		{"cancel", false, true, ""},
		{"拒否", false, true, ""},
		{"maybe", false, false, "Reply “allow” or “deny”."},
		{"批准并自动执行", false, false, "Reply “allow” or “deny”."},
		{"", false, false, "Reply “allow” or “deny”."},
	}
	for _, tc := range cases {
		a := &Ask{Kind: proto.IxPermission}
		r, done, again := ReadAnswer(i18n.En, a, tc.text)
		wantDone := tc.wantAgain == ""
		if done != wantDone || again != tc.wantAgain {
			t.Errorf("ReadAnswer(permission, %q) done=%v again=%q, want done=%v again=%q", tc.text, done, again, wantDone, tc.wantAgain)
		}
		if tc.hasAllow {
			if r.Allow == nil || *r.Allow != tc.allow {
				t.Errorf("ReadAnswer(permission, %q) Allow=%v, want %v", tc.text, r.Allow, tc.allow)
			}
		} else if r.Allow != nil || r.Approve != nil || r.Mode != "" || r.Feedback != "" || r.Answers != nil || r.Option != "" {
			t.Errorf("ReadAnswer(permission, %q) returned unexpected resolution %+v", tc.text, r)
		}
	}
	if _, _, again := ReadAnswer(i18n.Ja, &Ask{Kind: proto.IxPermission}, "maybe"); again != "「許可」か「拒否」で返信してください。" {
		t.Errorf("ja again = %q", again)
	}
	if _, _, again := ReadAnswer(i18n.Lang("xx"), &Ask{Kind: proto.IxPermission}, "maybe"); again != "回复「允许」或「拒绝」。" {
		t.Errorf("unknown lang again = %q", again)
	}
}

func TestReadAnswerPlan(t *testing.T) {
	cases := []struct {
		text         string
		approve      bool
		mode         string
		wantFeedback string
	}{
		{"1", true, "bypassPermissions", ""},
		{"1。", true, "bypassPermissions", ""},
		{"①", true, "bypassPermissions", ""},
		{"（1）", true, "bypassPermissions", ""},
		{"批准并自动执行", true, "bypassPermissions", ""},
		{"批准并自动执行。", true, "bypassPermissions", ""},
		{"批准并运行", true, "bypassPermissions", ""},
		{"批准运行", true, "bypassPermissions", ""},
		{"自动执行", true, "bypassPermissions", ""},
		{"approve and run", true, "bypassPermissions", ""},
		{"run", true, "bypassPermissions", ""},
		{"auto", true, "bypassPermissions", ""},
		{"承認して自動実行", true, "bypassPermissions", ""},
		{"自動実行", true, "bypassPermissions", ""},
		{"2", true, "acceptEdits", ""},
		{"2)", true, "acceptEdits", ""},
		{"２", true, "acceptEdits", ""},
		{"批准", true, "acceptEdits", ""},
		{"approve", true, "acceptEdits", ""},
		{"承認", true, "acceptEdits", ""},
		{"yes", true, "acceptEdits", ""},
		{"同意", true, "acceptEdits", ""},
		{"拒绝", false, "", ""},
		{"no", false, "", ""},
		{"不行", false, "", ""},
		{"改一下标题", false, "", "改一下标题"},
		{" 改一下 ", false, "", " 改一下 "},
		{"3", false, "", "3"},
		{"0", false, "", "0"},
		{"1?", false, "", "1?"},
		{"", false, "", ""},
	}
	for _, tc := range cases {
		r, done, again := ReadAnswer(i18n.En, &Ask{Kind: proto.IxPlan}, tc.text)
		if !done || again != "" {
			t.Errorf("ReadAnswer(plan, %q) done=%v again=%q, want done=true again empty", tc.text, done, again)
		}
		if r.Approve == nil || *r.Approve != tc.approve || r.Mode != tc.mode || r.Feedback != tc.wantFeedback {
			t.Errorf("ReadAnswer(plan, %q) = approve %v mode %q feedback %q, want approve %v mode %q feedback %q", tc.text, r.Approve, r.Mode, r.Feedback, tc.approve, tc.mode, tc.wantFeedback)
		}
	}
}

func TestReadAnswerScreen(t *testing.T) {
	a := &Ask{Kind: proto.IxScreen, Options: []string{"alpha", "beta", "gamma"}}
	for _, tc := range []struct{ text, want string }{
		{"1", "alpha"},
		{"2", "beta"},
		{"3。", "gamma"},
		{"（2）", "beta"},
		{"②", "beta"},
		{"３", "gamma"},
	} {
		r, done, again := ReadAnswer(i18n.En, a, tc.text)
		if !done || again != "" || r.Option != tc.want {
			t.Errorf("ReadAnswer(screen, %q) = option %q done=%v again=%q, want %q", tc.text, r.Option, done, again, tc.want)
		}
	}
	for _, text := range []string{"0", "4", "x", "", "1?"} {
		r, done, again := ReadAnswer(i18n.En, a, text)
		if done || again != "Reply with a number from 1 to 3." || r.Option != "" {
			t.Errorf("ReadAnswer(screen, %q) = option %q done=%v again=%q", text, r.Option, done, again)
		}
	}
	empty := &Ask{Kind: proto.IxScreen}
	if _, done, again := ReadAnswer(i18n.En, empty, "1"); done || again != "Reply with a number from 1 to 0." {
		t.Errorf("ReadAnswer(screen, empty, 1) done=%v again=%q", done, again)
	}
}

func TestReadAnswerQuestionProgression(t *testing.T) {
	a := &Ask{
		Kind: proto.IxQuestion,
		Questions: []proto.Question{
			{Question: "Pick one?", Options: []proto.QuestionOption{{Label: "Alpha"}, {Label: "Beta"}}},
			{Question: "Free?"},
			{Question: "Multi?", MultiSelect: true, Options: []proto.QuestionOption{{Label: "A"}, {Label: "B"}}},
		},
	}
	r, done, again := ReadAnswer(i18n.En, a, "1")
	if done || again != "" || a.Step != 1 || a.Answers["Pick one?"] != "Alpha" || r.Answers != nil {
		t.Fatalf("first answer: done=%v again=%q step=%d answers=%v resolution=%+v", done, again, a.Step, a.Answers, r)
	}
	r, done, again = ReadAnswer(i18n.En, a, " free text ")
	if done || again != "" || a.Step != 2 || a.Answers["Free?"] != "free text" || r.Answers != nil {
		t.Fatalf("second answer: done=%v again=%q step=%d answers=%v resolution=%+v", done, again, a.Step, a.Answers, r)
	}
	r, done, again = ReadAnswer(i18n.En, a, "2 and 1")
	if !done || again != "" || a.Step != 3 {
		t.Fatalf("third answer: done=%v again=%q step=%d", done, again, a.Step)
	}
	want := map[string]string{"Pick one?": "Alpha", "Free?": "free text", "Multi?": "B, A"}
	if !reflect.DeepEqual(r.Answers, want) || !reflect.DeepEqual(a.Answers, want) {
		t.Errorf("final answers = %v / %v, want %v", r.Answers, a.Answers, want)
	}

	single := &Ask{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "DB?", Options: []proto.QuestionOption{{Label: "SQLite"}, {Label: "MySQL"}}}}}
	r, done, again = ReadAnswer(i18n.En, single, "use sqlite")
	if !done || again != "" || r.Answers["DB?"] != "SQLite" {
		t.Errorf("single question = %+v done=%v again=%q", r, done, again)
	}

	doneAsk := &Ask{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Q?"}}, Step: 1}
	r, done, again = ReadAnswer(i18n.En, doneAsk, "anything")
	if done || again != "This question doesn't match anymore. Answer it in the app." || r.Answers != nil || doneAsk.Answers != nil || doneAsk.Step != 1 {
		t.Errorf("step at end: done=%v again=%q answers=%v step=%d", done, again, r.Answers, doneAsk.Step)
	}
	overAsk := &Ask{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Q?"}}, Step: 7}
	if _, done, again := ReadAnswer(i18n.En, overAsk, "x"); done || again != "This question doesn't match anymore. Answer it in the app." || overAsk.Step != 7 {
		t.Errorf("step past end: done=%v again=%q step=%d", done, again, overAsk.Step)
	}

	pre := &Ask{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Q?"}}, Answers: map[string]string{"Other": "kept"}}
	r, done, _ = ReadAnswer(i18n.En, pre, "value")
	if !done || r.Answers["Other"] != "kept" || r.Answers["Q?"] != "value" {
		t.Errorf("prepopulated answers = %v", r.Answers)
	}

	dup := &Ask{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Q?"}, {Question: "Q?"}}}
	if _, done, _ := ReadAnswer(i18n.En, dup, "first"); done {
		t.Fatal("duplicate first question completed early")
	}
	r, done, _ = ReadAnswer(i18n.En, dup, "second")
	if !done || r.Answers["Q?"] != "second" {
		t.Errorf("duplicate question answers = %v done=%v", r.Answers, done)
	}
}

func TestOptionAnswerAndUnknownKind(t *testing.T) {
	q := proto.Question{Question: "DB?", Options: []proto.QuestionOption{{Label: "SQLite"}, {Label: "MySQL"}}}
	for _, tc := range []struct{ text, want string }{
		{"use sqlite", "SQLite"},
		{"2", "MySQL"},
		{"  raw  ", "raw"},
		{"", ""},
		{"sqlite, encrypted", "sqlite, encrypted"},
	} {
		if got := optionAnswer(q, tc.text); got != tc.want {
			t.Errorf("optionAnswer(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
	for _, kind := range []string{proto.IxElicitation, "other", ""} {
		a := &Ask{Kind: kind}
		r, done, again := ReadAnswer(i18n.En, a, "anything")
		if done || again != "This one needs the app." {
			t.Errorf("ReadAnswer(kind=%q) done=%v again=%q", kind, done, again)
		}
		if r.Allow != nil || r.Approve != nil || r.Answers != nil || r.Option != "" || r.Mode != "" || r.Feedback != "" {
			t.Errorf("ReadAnswer(kind=%q) resolution = %+v", kind, r)
		}
	}
}

func TestMatchOptionBasicsAndEmpty(t *testing.T) {
	if _, ok := MatchOption(proto.Question{}, "anything"); ok {
		t.Fatal("empty options matched")
	}
	q := proto.Question{Options: []proto.QuestionOption{{Label: "SQLite"}, {Label: "Node.js"}, {Label: "My DB"}}}
	for _, tc := range []struct {
		text string
		want string
		ok   bool
	}{
		{"SQLite", "SQLite", true},
		{"sqlite", "SQLite", true},
		{"ＳＱＬｉｔｅ", "SQLite", true},
		{"sqlite!", "SQLite", true},
		{"  sqlite  ", "SQLite", true},
		{"Node.js", "Node.js", true},
		{"node js", "Node.js", true},
		{"nodejs", "Node.js", true},
		{"Node.js!", "Node.js", true},
		{"My DB", "My DB", true},
		{"my   db", "My DB", true},
		{"mydb", "My DB", true},
		{"sqlite, encrypted", "", false},
		{"SQLite?", "", false},
		{"", "", false},
		{"   ", "", false},
	} {
		got, ok := MatchOption(q, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(%q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
}

func TestMatchOptionNumberAmbiguity(t *testing.T) {
	q := proto.Question{Options: []proto.QuestionOption{{Label: "1"}, {Label: "3"}, {Label: "5"}}}
	for _, tc := range []struct {
		text string
		want string
		ok   bool
	}{
		{"1", "1", true},
		{"2", "3", true},
		{"3", "", false},
		{"4", "", false},
		{"5", "5", true},
		{"6", "", false},
		{"①", "1", true},
		{"（2）", "3", true},
	} {
		got, ok := MatchOption(q, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(%q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	workers := proto.Question{Options: []proto.QuestionOption{{Label: "2 workers"}, {Label: "4 workers"}, {Label: "8 workers"}}}
	for _, tc := range []struct {
		text string
		want string
		ok   bool
	}{
		{"1", "2 workers", true},
		{"2", "", false},
		{"3", "8 workers", true},
		{"4", "", false},
		{"5", "", false},
		{"8", "", false},
		{"8 workers", "8 workers", true},
	} {
		got, ok := MatchOption(workers, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(workers, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	machines := proto.Question{Options: []proto.QuestionOption{{Label: "two machines"}, {Label: "three machines"}}}
	for _, tc := range []struct {
		text string
		want string
		ok   bool
	}{
		{"1", "two machines", true},
		{"2", "three machines", true},
		{"two machines", "two machines", true},
		{"three machines", "three machines", true},
	} {
		got, ok := MatchOption(machines, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(machines, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	cjk := proto.Question{Options: []proto.QuestionOption{{Label: "三个选项"}, {Label: "五个选项"}}}
	for _, tc := range []struct {
		text string
		want string
		ok   bool
	}{
		{"1", "三个选项", true},
		{"2", "五个选项", true},
		{"3", "", false},
		{"三个选项", "三个选项", true},
	} {
		got, ok := MatchOption(cjk, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(cjk, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	leadingCases := []struct {
		label string
		n     int
		ok    bool
	}{
		{"2 workers", 2, true},
		{"1. Fix", 1, true},
		{"1.", 1, true},
		{"2,", 2, true},
		{"10", 10, true},
		{"1.5x", 0, false},
		{"1,000 rows", 0, false},
		{"  - 3 things", 3, true},
		{"三个", 3, true},
		{"两台", 2, true},
		{"两个", 2, true},
		{"十个", 10, true},
		{"十二个", 12, true},
		{"二十个", 20, true},
		{"二十三个", 23, true},
		{"一个", 1, true},
		{"一click", 0, false},
		{"零个", 0, false},
		{"百个", 0, false},
		{"", 0, false},
	}
	for _, tc := range leadingCases {
		n, ok := leadingNumber(tc.label)
		if ok != tc.ok || (ok && n != tc.n) {
			t.Errorf("leadingNumber(%q) = (%d, %v), want (%d, %v)", tc.label, n, ok, tc.n, tc.ok)
		}
	}
	cjkCases := []struct {
		s  string
		n  int
		ok bool
	}{
		{"1", 1, true}, {"10", 10, true}, {"99", 99, true}, {"0", 0, false}, {"01", 0, false},
		{"一", 1, true}, {"九", 9, true}, {"十", 10, true}, {"十一", 11, true}, {"十九", 19, true},
		{"二十", 20, true}, {"九十九", 99, true}, {"一十", 10, true}, {"两", 0, false}, {"一百", 0, false},
		{"十十", 0, false}, {"十0", 0, false}, {"", 0, false}, {"123abc", 0, false},
	}
	for _, tc := range cjkCases {
		n, ok := cjkNumber(tc.s)
		if ok != tc.ok || (ok && n != tc.n) {
			t.Errorf("cjkNumber(%q) = (%d, %v), want (%d, %v)", tc.s, n, ok, tc.n, tc.ok)
		}
	}
}

func TestMatchOptionOrdinals(t *testing.T) {
	q := proto.Question{Options: []proto.QuestionOption{{Label: "Alpha"}, {Label: "Beta"}, {Label: "Gamma"}, {Label: "Delta"}}}
	cases := []struct {
		text string
		want string
		ok   bool
	}{
		{"first", "Alpha", true},
		{"second", "Beta", true},
		{"the third", "Gamma", true},
		{"I'll pick the second one", "Beta", true},
		{"pick 2", "Beta", true},
		{"option 2", "Beta", true},
		{"number 2 please", "Beta", true},
		{"2nd", "Beta", true},
		{"3rd", "Gamma", true},
		{"4th", "Delta", true},
		{"last", "Delta", true},
		{"the last one", "Delta", true},
		{"最后一个", "Delta", true},
		{"最後", "Delta", true},
		{"最後の選択肢", "Delta", true},
		{"第2个", "Beta", true},
		{"第二项", "Beta", true},
		{"选项2", "Beta", true},
		{"第二个吧", "Beta", true},
		{"2号", "Beta", true},
		{"二", "Beta", true},
		{"two", "Beta", true},
		{"option two", "Beta", true},
		{"2番目", "Beta", true},
		{"二番目", "Beta", true},
		{"選択肢2", "Beta", true},
		{"2つ目", "Beta", true},
		{"5th", "", false},
		{"option 5", "", false},
		{"第99个", "", false},
		{"2nd?", "", false},
		{"secondly", "", false},
		{"1st place", "", false},
		{"lastly", "", false},
		{"第", "", false},
		{"第二?", "", false},
		{"number 2, please", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := MatchOption(q, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(%q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	numbered := proto.Question{Options: []proto.QuestionOption{{Label: "1"}, {Label: "3"}, {Label: "5"}}}
	for _, tc := range []struct {
		text, want string
	}{
		{"first", "1"},
		{"second", "3"},
		{"third", "5"},
		{"last", "5"},
	} {
		got, ok := MatchOption(numbered, tc.text)
		if !ok || got != tc.want {
			t.Errorf("MatchOption(numbered, %q) = (%q, %v), want (%q, true)", tc.text, got, ok, tc.want)
		}
	}
}

func TestMatchOptionSentencesAndFillers(t *testing.T) {
	q := proto.Question{Options: []proto.QuestionOption{{Label: "SQLite"}, {Label: "MySQL"}, {Label: "PostgreSQL"}}}
	multi := q
	multi.MultiSelect = true
	cases := []struct {
		text string
		want string
		ok   bool
	}{
		{"use SQLite", "SQLite", true},
		{"I'd go with sqlite", "SQLite", true},
		{"SQLite, please", "SQLite", true},
		{"sqlite please", "SQLite", true},
		{"我选SQLite", "SQLite", true},
		{"SQLite就行", "SQLite", true},
		{"SQLiteで", "SQLite", true},
		{"Postgres", "PostgreSQL", true},
		{"post", "PostgreSQL", true},
		{"sql", "", false},
		{"the cache", "", false},
		{"SQLite, encrypted", "", false},
		{"delete after a backup", "", false},
		{"approve but rename it", "", false},
		{"MySQL 8.0", "", false},
		{"SQLite?", "", false},
		{"SQLite? please", "SQLite", true},
		{"not SQLite", "", false},
		{"no SQLite", "", false},
		{"除了 SQLite", "", false},
		{"SQLite and MySQL", "", false},
		{"SQLite/MySQL", "", false},
		{"SQLite MySQL", "", false},
		{"all", "", false},
		{"prove", "", false},
		{"the", "", false},
		{"sq", "", false},
	}
	for _, tc := range cases {
		got, ok := MatchOption(q, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(%q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	multiCases := []struct {
		text string
		want string
		ok   bool
	}{
		{"SQLite and MySQL", "SQLite, MySQL", true},
		{"MySQL and SQLite", "MySQL, SQLite", true},
		{"SQLite, SQLite", "SQLite", true},
		{"SQLite or MySQL", "", false},
		{"SQLite/MySQL", "SQLite, MySQL", true},
		{"SQLite／MySQL", "SQLite, MySQL", true},
		{"SQLite MySQL", "SQLite, MySQL", true},
		{"SQLite、MySQL", "SQLite, MySQL", true},
		{"SQLite;MySQL", "SQLite, MySQL", true},
		{"SQLite，MySQL", "SQLite, MySQL", true},
		{"SQLite & MySQL", "SQLite, MySQL", true},
		{"SQLite 和 MySQL", "SQLite, MySQL", true},
		{"SQLite plus MySQL", "SQLite, MySQL", true},
		{"SQLite と MySQL", "SQLite, MySQL", true},
		{"MySQL, SQLite, MySQL", "MySQL, SQLite", true},
		{"SQLite, unknown", "", false},
	}
	for _, tc := range multiCases {
		got, ok := MatchOption(multi, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(multi, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	js := proto.Question{Options: []proto.QuestionOption{{Label: "Java"}, {Label: "JavaScript"}}}
	for _, tc := range []struct {
		text, want string
		ok         bool
	}{
		{"use JavaScript", "JavaScript", true},
		{"JavaScript", "JavaScript", true},
		{"Java", "Java", true},
		{"use Java", "Java", true},
		{"Java?", "", false},
	} {
		got, ok := MatchOption(js, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(js, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	node := proto.Question{Options: []proto.QuestionOption{{Label: "Node"}, {Label: "Node.js"}}}
	for _, tc := range []struct {
		text, want string
		ok         bool
	}{
		{"Node.js", "Node.js", true},
		{"nodejs", "Node.js", true},
		{"use node", "Node", true},
		{"node.js please", "Node.js", true},
	} {
		got, ok := MatchOption(node, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(node, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	goQ := proto.Question{Options: []proto.QuestionOption{{Label: "Go"}, {Label: "Good"}}}
	for _, tc := range []struct {
		text, want string
		ok         bool
	}{
		{"go", "Go", true},
		{"good", "Good", true},
		{"go please", "Go", true},
		{"good please", "Good", true},
		{"I am good", "", false},
		{"I'd go with good", "Good", true},
		{"not go", "", false},
	} {
		got, ok := MatchOption(goQ, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(goQ, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	short := proto.Question{Options: []proto.QuestionOption{{Label: "A"}, {Label: "C#"}}}
	for _, tc := range []struct {
		text, want string
		ok         bool
	}{
		{"C#", "C#", true},
		{"A", "A", true},
		{"a", "A", true},
		{"use A", "", false},
		{"use C#", "", false},
	} {
		got, ok := MatchOption(short, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(short, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	cjkQ := proto.Question{Options: []proto.QuestionOption{{Label: "数据库"}, {Label: "缓存"}, {Label: "最 好"}}}
	for _, tc := range []struct {
		text, want string
		ok         bool
	}{
		{"用数据库吧", "数据库", true},
		{"用缓存", "缓存", true},
		{"数据库", "数据库", true},
		{"数据", "数据库", true},
		{"数", "", false},
		{"数据库加密", "", false},
		{"最好", "最 好", true},
	} {
		got, ok := MatchOption(cjkQ, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(cjkQ, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	quant := proto.Question{Options: []proto.QuestionOption{{Label: "全部选项"}, {Label: "其他"}}}
	if got, ok := MatchOption(quant, "全部"); ok || got != "" {
		t.Errorf("MatchOption(quant, 全部) = (%q, %v), want false", got, ok)
	}
	if got, ok := MatchOption(quant, "全部选项"); !ok || got != "全部选项" {
		t.Errorf("MatchOption(quant, 全部选项) = (%q, %v), want true", got, ok)
	}
	allTests := proto.Question{Options: []proto.QuestionOption{{Label: "All tests"}, {Label: "None"}}}
	for _, tc := range []struct {
		text, want string
		ok         bool
	}{
		{"all", "", false},
		{"all tests", "All tests", true},
		{"all test", "All tests", true},
	} {
		got, ok := MatchOption(allTests, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(allTests, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	cache := proto.Question{Options: []proto.QuestionOption{{Label: "Use the cache"}, {Label: "Approve"}}}
	for _, tc := range []struct {
		text, want string
		ok         bool
	}{
		{"the cache", "Use the cache", true},
		{"cache", "Use the cache", true},
		{"use the", "Use the cache", true},
		{"prove", "", false},
		{"app", "Approve", true},
		{"ap", "", false},
	} {
		got, ok := MatchOption(cache, tc.text)
		if ok != tc.ok || got != tc.want {
			t.Errorf("MatchOption(cache, %q) = (%q, %v), want (%q, %v)", tc.text, got, ok, tc.want, tc.ok)
		}
	}
	qLabel := proto.Question{Options: []proto.QuestionOption{{Label: "SQLite?"}}}
	if got, ok := MatchOption(qLabel, "SQLite?"); !ok || got != "SQLite?" {
		t.Errorf("question-mark label exact = (%q, %v)", got, ok)
	}
	if got, ok := MatchOption(qLabel, "sqlite"); !ok || got != "SQLite?" {
		t.Errorf("question-mark label loose = (%q, %v)", got, ok)
	}
}

type optionRNG struct{ state uint64 }

func newOptionRNG(seed uint64) *optionRNG {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return &optionRNG{state: seed}
}

func (r *optionRNG) next() uint64 {
	x := r.state
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	r.state = x
	return x
}

func (r *optionRNG) intn(n int) int { return int(r.next() % uint64(n)) }

func TestMatchOptionBoundedProperties(t *testing.T) {
	seeds := []uint64{1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 144, 233, 377, 610, 987, 1597}
	if len(seeds) < 12 {
		t.Fatalf("need at least 12 seeds, have %d", len(seeds))
	}
	labelPool := []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "eta", "theta", "iota", "kappa", "lambda", "mu"}
	var cases, exactMatches, numberMatches, negativeMatches, nearMissNegatives, multiSelectCases int
	for _, seed := range seeds {
		rng := newOptionRNG(seed)
		for iter := 0; iter < 40; iter++ {
			count := 2 + rng.intn(4)
			perm := rng.next()
			labels := make([]string, count)
			used := map[string]bool{}
			for i := range labels {
				for {
					cand := labelPool[(perm+uint64(i*3)+uint64(rng.intn(len(labelPool))))%uint64(len(labelPool))]
					if !used[cand] {
						used[cand] = true
						labels[i] = cand
						break
					}
				}
			}
			opts := make([]proto.QuestionOption, count)
			for i, l := range labels {
				opts[i] = proto.QuestionOption{Label: l}
			}
			q := proto.Question{Options: opts, MultiSelect: rng.intn(2) == 1}
			for i, label := range labels {
				cases++
				got, ok := MatchOption(q, label)
				if !ok || got != label {
					t.Fatalf("seed %d: exact label %q in %v = (%q, %v)", seed, label, labels, got, ok)
				}
				exactMatches++
				got, ok = MatchOption(q, strings.ToUpper(label))
				if !ok || got != label {
					t.Fatalf("seed %d: uppercase label %q = (%q, %v)", seed, label, got, ok)
				}
				cases++
				numberText := strconv.Itoa(i + 1)
				got, ok = MatchOption(q, numberText)
				if !ok || got != label {
					t.Fatalf("seed %d: number %s in %v = (%q, %v)", seed, numberText, labels, got, ok)
				}
				numberMatches++
				negative := "unmatched-" + strconv.Itoa(rng.intn(1000))
				if got, ok := MatchOption(q, negative); ok || got != "" {
					t.Fatalf("seed %d: negative %q matched %q", seed, negative, got)
				}
				negativeMatches++
			}
			if got, ok := MatchOption(q, labels[0]+" and zzz-unmatched"); ok || got != "" {
				t.Fatalf("seed %d: near-miss negative matched %q", seed, got)
			}
			nearMissNegatives++
			if q.MultiSelect && len(labels) >= 2 {
				multiSelectCases++
				first, second := labels[0], labels[1]
				want := second + ", " + first
				got, ok := MatchOption(q, second+" and "+first)
				if !ok || got != want {
					t.Fatalf("seed %d: multi %q and %q = (%q, %v), want %q", seed, second, first, got, ok, want)
				}
				cases++
			}
		}
	}
	if cases < 1000 || exactMatches < 300 || numberMatches < 300 || negativeMatches < 300 || nearMissNegatives < 300 || multiSelectCases < 50 {
		t.Fatalf("anti-vacuity gate failed: cases=%d exact=%d number=%d negative=%d nearMiss=%d multiSelectCases=%d",
			cases, exactMatches, numberMatches, negativeMatches, nearMissNegatives, multiSelectCases)
	}
}
