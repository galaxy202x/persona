package codexqueue

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestDisplayTextLeavesTheOwnersWords(t *testing.T) {
	const block = "<persona-context kind=\"snapshot\">\nThe page they look at.\n</persona-context>\n\n"
	full := []string{
		"  Fix the build  ",
		block + "Fix the build",
		block + "<persona-view-error>no page</persona-view-error>\nFix the build",
		"Fix this: " + block,
		block,
	}
	want := []string{
		"Fix the build",
		"Fix the build",
		"Fix the build",
		"Fix this: <persona-context kind=\"snapshot\">\nThe page they look at.\n</persona-context>",
		"",
	}
	if got := DisplayTexts(full); !slices.Equal(got, want) {
		t.Fatalf("DisplayTexts = %q, want %q", got, want)
	}
}

func TestDisplayTextMatchedAndNestedPersonaBlocks(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "mismatched closing tag inside body does not truncate block",
			in:   "<persona-context>The doc mentions </persona-view-error> inline.</persona-context>\n\nFix the build",
			want: "Fix the build",
		},
		{
			name: "nested same-name block closes at outer matching tag",
			in:   "<persona-context>outer <persona-context>inner</persona-context> tail</persona-context>\nFix the build",
			want: "Fix the build",
		},
		{
			name: "quoted greater-than and tag lookalike in opening tag attribute",
			in:   "<persona-context title=\"a > <persona-context>\">snapshot</persona-context>\nFix the build",
			want: "Fix the build",
		},
		{
			name: "mismatched outer open/close tags are not stripped",
			in:   "<persona-context>literal text</persona-other> keep",
			want: "<persona-context>literal text</persona-other> keep",
		},
		{
			name: "unclosed persona tag is preserved",
			in:   "<persona-context>unclosed body",
			want: "<persona-context>unclosed body",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DisplayText(tc.in); got != tc.want {
				t.Fatalf("DisplayText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRapidDisplayTextStripsMatchedLeadingBlocks(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nBlocks := rapid.IntRange(0, 3).Draw(rt, "nBlocks")
		var prefix strings.Builder
		tags := []string{"context", "view-error", "snapshot", "hint-1"}
		for i := 0; i < nBlocks; i++ {
			tag := rapid.SampledFrom(tags).Draw(rt, "tag")
			other := rapid.SampledFrom(tags).Draw(rt, "other")
			nested := rapid.Bool().Draw(rt, "nested")
			hasGTAttr := rapid.Bool().Draw(rt, "gtAttr")

			prefix.WriteString("<persona-")
			prefix.WriteString(tag)
			if hasGTAttr {
				prefix.WriteString(` note="x > y"`)
			}
			prefix.WriteString(">")
			if other != tag {
				prefix.WriteString("mentions </persona-" + other + "> ")
			}
			if nested {
				prefix.WriteString("<persona-" + tag + ">nested</persona-" + tag + "> ")
			}
			prefix.WriteString("body</persona-")
			prefix.WriteString(tag)
			prefix.WriteString(">\n")
		}
		owner := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9 .,!?-]{0,30}[A-Za-z0-9]`).Draw(rt, "owner")
		got := DisplayText("  " + prefix.String() + "  " + owner + "  ")
		if got != owner {
			rt.Fatalf("DisplayText failed to recover owner text:\ninput=%q\ngot=%q\nwant=%q", prefix.String()+owner, got, owner)
		}
		if DisplayText(got) != got {
			rt.Fatalf("DisplayText not idempotent on %q", got)
		}
	})
}
