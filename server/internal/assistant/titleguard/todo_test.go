package titleguard

import (
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// What a task's prompt opens with for the agent is not its todo's title (#2775).
func TestCleanTodo(t *testing.T) {
	for in, want := range map[string]string{
		"ultrathink ultracode 主人 11-05 19:47 的反馈，已授权直接开工：待办标题改成短标题": "待办标题改成短标题",
		"秘书派活（主人授权过，直接做）：查 CI 为什么挂了":                                "查 CI 为什么挂了",
		"think hard 修登录崩溃":       "修登录崩溃",
		"【派活】11/05 08:30 的消息：周报": "周报",
		"看看 CI 为什么挂了":            "看看 CI 为什么挂了",
		"修复 3.2 的崩溃":             "修复 3.2 的崩溃", // a version number is not a date
		"v2.0 发布说明":              "v2.0 发布说明",
		"11-05 的反馈：周报":           "周报",
		"ultrathink":             "",
		"把收件箱的分拣改成按会话合并，再给每件事写一句总结，最后跑一遍回放":                     "把收件箱的分拣改成按会话合并，再给每件事",
		"ultrathink ultracode 主人 11-05 19:47 反馈，直接做：把待办标题改成短标题": "把待办标题改成短标题",
		"一二三四五六七八九十一二三四五👨‍👩‍👧‍👦 家庭相册":                           "一二三四五六七八九十一二三四五",
		"🚀 把首页加载速度提上来": "🚀 把首页加载速度提上来",
		// # * > and a backtick mid-line are text, not noise (#3869).
		"修复 C# 编译错误":               "修复 C# 编译错误",
		"A* 寻路":                    "A* 寻路",
		"跟进 #3471 的回归":             "跟进 #3471 的回归",
		"检查 a>b 的边界":               "检查 a>b 的边界",
		"### 修复 C# 编译错误":           "修复 C# 编译错误",
		"- 跟进 #3471":               "跟进 #3471",
		"+ 列表待办":                   "列表待办",
		"`code` 路径也要保留":            "code 路径也要保留",
		"**加粗**的待办":                "加粗的待办",
		"**只有开头两个星号":               "**只有开头两个星号", // a lone marker is not a wrap
		`<at id="u1">某人</at> 跟进回归`: "跟进回归",
	} {
		if got := CleanTodo(in, maxTodo); got != want {
			t.Errorf("CleanTodo(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCutFlagsKeycapsAndNonPositiveLimits(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"negative max returns empty without panicking", "fix login", -3, ""},
		{"zero max returns empty", "fix login", 0, ""},
		{"regional indicator flag pair is not split in half", "a🇺🇸b", 2, "a"},
		{"second flag in consecutive flags is not split in half", "🇺🇸🇯🇵x", 3, "🇺🇸"},
		{"keycap sequence with enclosing mark U+20E3 is not split", "a1️⃣b", 3, "a"},
		{"keycap sequence without FE0F is not split before U+20E3", "a1\u20e3b", 2, "a"},
		{"whole flag kept when budget fits both indicators", "a🇺🇸b", 3, "a🇺🇸"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Cut(tc.in, tc.max); got != tc.want {
				t.Fatalf("Cut(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
		})
	}
}

func TestRapidCutGraphemeAndLimitInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		units := rapid.SliceOfN(rapid.SampledFrom([]string{"a", "字", "🇺🇸", "🇯🇵", "1️⃣", "👨‍👩‍👧‍👦"}), 1, 8).Draw(rt, "units")
		s := strings.Join(units, "")
		limit := rapid.IntRange(-2, utf8.RuneCountInString(s)+1).Draw(rt, "max")
		got := Cut(s, limit)
		if limit <= 0 {
			if got != "" {
				rt.Fatalf("Cut(%q, %d) = %q, want empty", s, limit, got)
			}
			return
		}
		if utf8.RuneCountInString(got) > limit {
			rt.Fatalf("Cut(%q, %d) = %q exceeds max runes", s, limit, got)
		}
		ri := 0
		for _, r := range got {
			if r >= 0x1f1e6 && r <= 0x1f1ff {
				ri++
			}
		}
		if ri%2 != 0 {
			rt.Fatalf("Cut(%q, %d) = %q left an unpaired regional indicator", s, limit, got)
		}
		if strings.HasSuffix(got, "1\ufe0f") {
			rt.Fatalf("Cut(%q, %d) = %q split a keycap sequence", s, limit, got)
		}
	})
}
