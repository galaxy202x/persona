package clean

import (
	"strings"
	"testing"
)

// Every fixture here is invented: no real message, name or address.

func TestOwnerTextKeepsHandTypedWords(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"太长了，说重点", "太长了，说重点"},
		{"  Shorter please.  ", "Shorter please."},
		{"帮我看看这段：\n> 引用别人的一大段话\n> 第二行", "帮我看看这段："},
		{"看下这个报错\n```\npanic: invented failure\n```", "看下这个报错"},
		{"以后别用表格<pasted_content id=\"x\">一大段粘贴的内容</pasted_content>", "以后别用表格"},
	}
	for _, c := range cases {
		got, why := OwnerText(c.in)
		if why != Kept || got != c.want {
			t.Errorf("OwnerText(%q) = %q, %q; want %q kept", c.in, got, why, c.want)
		}
	}
}

func TestOwnerTextDropsWhatTheOwnerDidNotType(t *testing.T) {
	cases := map[string]Reason{
		"":                                       Empty,
		"这周五前给你\n🤖 AI 代答":                        AIFooter,
		"Sure, Thursday works. (answered by AI)": AIFooter,
		"[转发] 某个通知的全文":                           Forward,
		"---------- Forwarded message ----------\nFrom: someone@example.com": Forward,
		"[语音] 今天下午三点开会":                                                      Voice,
		"[图片]":                                                               Attachment,
		"[文件] [图片]":                                                          Attachment,
		"/agent 帮我回一下":                                                       Slash,
		"https://example.com/a/b":                                            LinkOnly,
		"> 全是引用":                                                             Quote,
		"```\ncode only\n```":                                                Code,
		"<pasted_content>只有粘贴</pasted_content>":                              Pasted,
		strings.Repeat("很长的一段", 120):                                         TooLong,
	}
	for in, want := range cases {
		if _, why := OwnerText(in); why != want {
			t.Errorf("OwnerText(%.30q) = %q, want %q", in, why, want)
		}
	}
}

func TestParseDayLine(t *testing.T) {
	l, ok := ParseDayLine("09:05 我: 以后先说结论")
	if !ok || l.Time != "09:05" || l.Speaker != OwnerSpeaker || l.Text != "以后先说结论" {
		t.Fatalf("got %+v %v", l, ok)
	}
	l, ok = ParseDayLine("18:30 Alex Example：明天见\n第二行")
	if !ok || l.Speaker != "Alex Example" || l.Text != "明天见\n第二行" {
		t.Fatalf("multi-line, full-width colon: got %+v %v", l, ok)
	}
	if _, ok := ParseDayLine("# 2026-11-02"); ok {
		t.Fatal("a header is no message")
	}
}

func TestCopiedFrom(t *testing.T) {
	reply := "这里是助手上一条回复的正文，里面有一长段说明文字，会被复制回来当成主人的话发出去。"
	if !CopiedFrom("帮我改改："+reply, reply) {
		t.Fatal("a reply pasted back is copied")
	}
	if CopiedFrom("太长了，说重点", reply) {
		t.Fatal("a short own line is not copied")
	}
}

func TestLang(t *testing.T) {
	for in, want := range map[string]string{"太长了": "zh", "Keep it short.": "en", "短くして": "ja", "OK 好的": "zh", "123": ""} {
		if got := Lang(in); got != want {
			t.Errorf("Lang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClip(t *testing.T) {
	if got := Clip("一二三四五六", 4); got != "一二三…" {
		t.Fatalf("got %q", got)
	}
	if got := Clip("short", 40); got != "short" {
		t.Fatalf("got %q", got)
	}
}

func TestScrubberRemovesFactsAndNames(t *testing.T) {
	s := NewScrubber("zh-Hans", []string{"王小明", "Alex Example", "Alex", "我"}, []string{"蓝鸟项目群"}, []string{"Bluebird"})
	in := "我听王小明说 Bluebird 的上线在蓝鸟项目群里定了 2026-12-08，预算 ¥3,000，占 35%，有问题 call 138 0000 0000 或发 me@example.com，见 https://example.com/x，@Alex 和 alex 都知道"
	out := s.Text(in)
	for _, leak := range []string{"王小明", "Bluebird", "蓝鸟项目群", "2026", "3,000", "35", "138", "example.com", "Alex", "alex"} {
		if strings.Contains(out, leak) {
			t.Errorf("scrubbed text still has %q: %s", leak, out)
		}
	}
	for _, ph := range []string{"【某人】", "【某项目】", "【某群】", "【数字】", "【邮箱】", "【链接】"} {
		if !strings.Contains(out, ph) {
			t.Errorf("scrubbed text lacks %s: %s", ph, out)
		}
	}
	if !strings.HasPrefix(out, "我听") {
		t.Errorf("a one-character name must not eat ordinary words: %s", out)
	}
}

func TestRuleScrubKeepsSmallStyleCounts(t *testing.T) {
	s := NewScrubber("en", []string{"Riley"}, nil, nil)
	got := s.Rule("At most 2 sentences; never mention Riley or 2026-12-08 or 45%")
	if !strings.Contains(got, "2 sentences") {
		t.Errorf("a style count is kept: %s", got)
	}
	for _, leak := range []string{"Riley", "2026", "45%"} {
		if strings.Contains(got, leak) {
			t.Errorf("rule still has %q: %s", leak, got)
		}
	}
	if !strings.Contains(got, "[someone]") {
		t.Errorf("English placeholders: %s", got)
	}
}

func TestScrubberTerminatesAndProtectsPlaceholders(t *testing.T) {
	// Names that overlap with English placeholders ("Someone", "Group", "Project", "Link", "Email")
	// previously caused infinite replacement loops and corrupted earlier placeholders.
	s := NewScrubber(
		"en",
		[]string{"Someone", "Link", "Email", "Alex"},
		[]string{"Group", "a group"},
		[]string{"Project", "a project", "Bluebird"},
	)
	in := "Ask Alex Alex and Someone about Project, Bluebird, a group, Group, https://example.com/a and me@example.com, @Alex, 2026-12-08"
	got := s.Text(in)
	want := "Ask [someone] [someone] and [someone] about [a project], [a project], [a group], [a group], [link] and [email], @[someone], [number]"
	if got != want {
		t.Fatalf("Text() = %q, want %q", got, want)
	}
	// Substrings inside larger words must still stay untouched.
	if untouched := s.Text("Alexander works on projection and regrouping"); untouched != "Alexander works on projection and regrouping" {
		t.Fatalf("whole-word boundary broken: %q", untouched)
	}
	// Non-ASCII names matching Chinese placeholder tokens must not corrupt already-emitted placeholders.
	zh := NewScrubber("zh-Hans", []string{"链接"}, []string{"某项目"}, []string{"蓝鸟"})
	if gotZh := zh.Text("见 https://example.com 蓝鸟 和 链接"); gotZh != "见 【链接】 【某项目】 和 【某人】" {
		t.Fatalf("zh placeholder protection broken: %q", gotZh)
	}
}

func TestCopiedFromFindsRunAtAnyOffset(t *testing.T) {
	run := strings.Repeat("一二三四五六七八九十", 3) // 30 runes
	source := "前言" + run + "后记"
	if !CopiedFrom("前缀五个字"+run, source) {
		t.Fatal("a copied 30-rune run starting off the stride must be detected")
	}
	short := strings.Repeat("一二三四五六七八九十", 2) + "一二三四五六七八九" // 29 runes
	if CopiedFrom(short, source) {
		t.Fatal("29 runes is below the copied-run threshold")
	}
}

func TestScrubberRemovesHostPaths(t *testing.T) {
	s := NewScrubber("en", []string{"alice"}, nil, nil)
	in := "see /Users/alice/work/plan.md, C:\\Users\\alice\\secret.txt, ~/notes/todo.md, D:/work/a.txt, " +
		"\\\\fileserver\\share\\a.txt, \\\\?\\UNC\\fileserver\\share\\b.txt, $HOME/notes/c.md, %USERPROFILE%\\d.txt, " +
		"file://localhost/Users/alice/e.txt and https://example.com/home/x plus GET /users/me, /data/export, and/or /agent"
	got := s.Text(in)
	for _, leak := range []string{"/Users", "alice", "C:\\", "~/", "secret.txt", "D:/", "fileserver", "$HOME", "%USERPROFILE%", "e.txt"} {
		if strings.Contains(got, leak) {
			t.Errorf("scrubbed text still has host path fragment %q: %s", leak, got)
		}
	}
	if n := strings.Count(got, "[path]"); n != 8 {
		t.Errorf("path placeholders = %d, want 8: %s", n, got)
	}
	if n := strings.Count(got, "[link]"); n != 2 {
		t.Errorf("link placeholders = %d, want 2: %s", n, got)
	}
	for _, keep := range []string{"GET /users/me", "/data/export", "and/or", "/agent"} {
		if !strings.Contains(got, keep) {
			t.Errorf("ordinary slash text %q was altered: %s", keep, got)
		}
	}
	spaced := s.Text("path C:\\Users\\John Smith\\Documents\\secret.txt and /Users/alice/My Documents/x here")
	for _, leak := range []string{"Smith", "Documents", "secret.txt", "alice", "/Users"} {
		if strings.Contains(spaced, leak) {
			t.Errorf("path with spaces leaked %q: %s", leak, spaced)
		}
	}
	if n := strings.Count(spaced, "[path]"); n != 2 {
		t.Errorf("spaced path placeholders = %d, want 2: %s", n, spaced)
	}
	zh := NewScrubber("zh-Hans", nil, nil, nil)
	if got := zh.Text("看下 /home/alice/项目 和 C:\\Users\\alice\\a.txt"); !strings.Contains(got, "【路径】") || strings.Contains(got, "alice") {
		t.Errorf("Chinese path placeholders: %s", got)
	}
}

func TestHostPathScrubDoesNotCrossLinesOrSwallowWords(t *testing.T) {
	s := NewScrubber("en", nil, nil, nil)
	cases := []struct{ in, want string }{
		{"/tmp/report.txt\nPlease review this", "[path]\nPlease review this"},
		{"See /tmp/a.txt Please check", "See [path] Please check"},
		{"Check /var/log/app.log Next Monday", "Check [path] Next Monday"},
	}
	for _, c := range cases {
		if got := s.Text(c.in); got != c.want {
			t.Errorf("Text(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	spaced := s.Text("open /Users/Jane Smith/My Documents/report.pdf and C:\\Users\\Jane Smith\\file.txt now")
	for _, leak := range []string{"Jane", "Smith", "Documents", "report.pdf", "file.txt", "/Users", "C:\\"} {
		if strings.Contains(spaced, leak) {
			t.Errorf("spaced path leaked %q: %s", leak, spaced)
		}
	}
	if n := strings.Count(spaced, "[path]"); n != 2 || !strings.Contains(spaced, " and ") || !strings.Contains(spaced, " now") {
		t.Errorf("spaced path scrub = %q, want 2 placeholders and surrounding words kept", spaced)
	}
}

func TestScrubberRemovesWindowsDevicePaths(t *testing.T) {
	s := NewScrubber("en", nil, nil, nil)
	for _, in := range []string{
		`\\?\C:\work\secret.txt`,
		`\\.\C:\work\secret.txt`,
		`\\?\C:\My Documents\secret.txt`,
		`\\.\C:\My Documents\secret.txt`,
		`\\?\UNC\server\share\secret.txt`,
		`\\?\UNC\server\share\My Docs\secret.txt`,
	} {
		if got := s.Text(in); got != "[path]" {
			t.Errorf("Text(%q) = %q, want [path]", in, got)
		}
	}
	if got := s.Text("See " + `\\?\C:\work\secret.txt` + " Please check"); got != "See [path] Please check" {
		t.Errorf("device path swallowed surrounding words: %q", got)
	}
	if got := s.Text("See " + `\\.\C:\work\secret.txt` + "\nNext Monday"); got != "See [path]\nNext Monday" {
		t.Errorf("device path crossed newline: %q", got)
	}
}

func TestScrubberRemovesFileURLsWithSpaces(t *testing.T) {
	s := NewScrubber("en", nil, nil, nil)
	cases := []struct{ in, want string }{
		{"open file:///C:/Users/alice/My Documents/secret.txt now", "open [link] now"},
		{"open file:///Users/Jane Smith/My Documents/report.pdf now", "open [link] now"},
		{"file:///tmp/report.txt\nPlease review this", "[link]\nPlease review this"},
		{"See file:///tmp/a.txt Please check", "See [link] Please check"},
	}
	for _, c := range cases {
		if got := s.Text(c.in); got != c.want {
			t.Errorf("Text(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
