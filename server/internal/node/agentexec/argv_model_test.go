package agentexec

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestWithoutModelArgsShortEqualsAndDanglingSeparator(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"strips -m=value", []string{"codex", "-m=old", "--yolo"}, []string{"codex", "--yolo"}},
		{"strips mixed model spellings", []string{"codex", "--model=a", "-m=b", "-m", "c", "--model", "d", "--verbose"}, []string{"codex", "--verbose"}},
		{"dangling --model before -- preserves -- and suffix", []string{"codex", "--model", "--", "--model", "keep", "-m=keep"}, []string{"codex", "--", "--model", "keep", "-m=keep"}},
		{"dangling -m before -- preserves -- and suffix", []string{"codex", "-m", "--", "-m=keep"}, []string{"codex", "--", "-m=keep"}},
		{"preserves -m= after --", []string{"codex", "-m=drop", "--", "-m=keep"}, []string{"codex", "--", "-m=keep"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WithoutModelArgs(tc.in); !slices.Equal(got, tc.want) {
				t.Fatalf("WithoutModelArgs(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRapidWithoutModelArgsInvariants(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		model := rapid.StringMatching(`[a-z][a-z0-9._-]{0,12}`).Draw(rt, "model")
		spellings := [][]string{
			{"--model", model},
			{"-m", model},
			{"--model=" + model},
			{"-m=" + model},
			{"--model"},
			{"-m"},
		}
		prefix := rapid.SampledFrom(spellings).Draw(rt, "prefix")
		suffix := rapid.SampledFrom(spellings).Draw(rt, "suffix")

		args := append([]string{"agent", "--verbose"}, prefix...)
		args = append(args, "--")
		args = append(args, suffix...)

		want := append([]string{"agent", "--verbose", "--"}, suffix...)
		if got := WithoutModelArgs(args); !slices.Equal(got, want) {
			rt.Fatalf("WithoutModelArgs(%q) = %q, want %q", args, got, want)
		}
	})
}
