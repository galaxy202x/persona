package titleguard

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// Topic takes markdown only for syntax at the start of a line and a paired inline wrap; the same characters
// mid-line are text (#3869). Tag blocks keep coming out whole.
func TestTitleTopic(t *testing.T) {
	for in, want := range map[string]string{
		"修复 C# 编译错误":                     "修复 C# 编译错误",
		"A* 寻路":                          "A* 寻路",
		"跟进 #3471":                       "跟进 #3471",
		"a>b":                            "a>b",
		"### 修复 C#":                      "修复 C#",
		"> 引用风格标题":                       "引用风格标题",
		"- 待办":                           "待办",
		"+ 加号列表":                         "加号列表",
		">x 无空格引用":                       "x 无空格引用",
		"`code` 包裹":                      "code 包裹",
		"**加粗**标题":                       "加粗标题",
		"**没闭合的加粗":                       "**没闭合的加粗", // a lone marker is not a wrap
		"`只有左反引号":                        "`只有左反引号",
		"⏰ 定时任务":                         "定时任务",
		"提醒 ⏰ 开会":                        "提醒 ⏰ 开会", // the clock only goes at the start of a line
		`<at id="u1">某人</at> 跟进`:         "跟进",
		`<at>某人 跟进`:                      `<at>某人 跟进`, // a tag without its closing pair is not a block, and the > stays
		"# A\n- B\n* C#":                 "A B C#",
		"> - 嵌套的引用列表":                    "嵌套的引用列表",
		"- # 修复 #3471":                   "修复 #3471",
		">>>> 多层引用":                      "多层引用",
		"####### 七级井号":                   "####### 七级井号", // seven hashes are not a heading
		"##no-space":                     "##no-space",
		strings.Repeat(">", 20000) + "x": "x", // a long quote chain is one anchored, linear match
		strings.Repeat("修", 20):          strings.Repeat("修", MaxTopic-1) + "…",
		"查 order_sync_worker 今天的报警":      "查 order_sync_worker 今天的…", // an identifier uses half its characters (#40500)
	} {
		if got := Topic(in); got != want {
			t.Errorf("Topic(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanNoiseMismatchedTagsAndNesting(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "mismatched opening and closing tags keep intermediate prose",
			in:   "Fix <div> layout and stray </span>",
			want: "Fix <div> layout and stray </span>",
		},
		{
			name: "generic type parameter before unrelated closing tag keeps prose",
			in:   "Update Map<String, Int> before </div>",
			want: "Update Map<String, Int> before </div>",
		},
		{
			name: "unclosed outer tag still removes matched inner block",
			in:   `Check <outer> keep <at id="u1">Alice</at> tail`,
			want: "Check <outer> keep tail",
		},
		{
			name: "case-insensitive matched tag block is removed",
			in:   `<AT id="u1">Alice</at> follow up`,
			want: "follow up",
		},
		{
			name: "nested same-name tag block is removed as a whole",
			in:   "<div>outer <div>inner</div> end</div> keep",
			want: "keep",
		},
		{
			name: "bare less-than comparison before matched tag block stays intact",
			in:   `check a<b and <at id="u1">Alice</at> ok`,
			want: "check a<b and ok",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CleanNoise(tc.in)
			if strings.Join(strings.Fields(got), " ") != tc.want {
				t.Fatalf("CleanNoise(%q) = %q, want words %q", tc.in, got, tc.want)
			}
		})
	}
	if got := CutRunes("hello", -2); got != "" {
		t.Fatalf("CutRunes(\"hello\", -2) = %q, want empty", got)
	}
}

func TestRapidCleanNoiseTagMatching(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		openTag := rapid.SampledFrom([]string{"div", "span", "section", "at"}).Draw(rt, "open")
		closeTag := rapid.SampledFrom([]string{"div", "span", "section", "at"}).Draw(rt, "close")
		prose := rapid.SampledFrom([]string{"keep this prose", "layout fix", "core logic"}).Draw(rt, "prose")
		in := "before <" + openTag + "> " + prose + " </" + closeTag + "> after"
		got := CleanNoise(in)
		if openTag != closeTag {
			if !strings.Contains(got, prose) {
				rt.Fatalf("CleanNoise(%q) dropped prose %q: got %q", in, prose, got)
			}
		} else {
			if strings.Contains(got, prose) {
				rt.Fatalf("CleanNoise(%q) kept matched tag block body %q: got %q", in, prose, got)
			}
		}
	})
}
