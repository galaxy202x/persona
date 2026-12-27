package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// regexSafetyCtxAlternation rebuilds the sorted, QuoteMeta-escaped
// alternation from a static word list, mirroring how the package-level
// ctxVerbPattern/ctxEventPattern constants were precomputed.
func regexSafetyCtxAlternation(words []string, dedup bool) string {
	seen := map[string]bool{}
	var out []string
	for _, w := range words {
		if dedup {
			if seen[w] {
				continue
			}
			seen[w] = true
		}
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b string) int {
		if d := utf8.RuneCountInString(b) - utf8.RuneCountInString(a); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	for i := range out {
		out[i] = regexp.QuoteMeta(out[i])
	}
	return `(?:` + strings.Join(out, "|") + `)`
}

// TestRegexSafetyContextAlternations keeps the precompiled constants in sync
// with the static word lists and checks the generated verb/event regexps.
func TestRegexSafetyContextAlternations(t *testing.T) {
	if got := regexSafetyCtxAlternation(ctxVerbList, true); got != ctxVerbPattern {
		t.Fatal("ctxVerbPattern is stale; regenerate it from ctxVerbList")
	}
	if got := regexSafetyCtxAlternation(ctxEventList, false); got != ctxEventPattern {
		t.Fatal("ctxEventPattern is stale; regenerate it from ctxEventList")
	}
	if ctxVerbRe == nil || !ctxVerbRe.MatchString("跟进") {
		t.Fatal("ctxVerbRe did not match a known verb")
	}
	if ctxEventRe == nil || !ctxEventRe.MatchString("参加例会") {
		t.Fatal("ctxEventRe did not match a known event")
	}

	// QuoteMeta-escaped words must match literally, including metacharacters.
	re := regexp.MustCompile(regexSafetyCtxAlternation([]string{"a.b"}, false))
	if !re.MatchString("a.b") {
		t.Fatal("escaped literal did not match itself")
	}
	if re.MatchString("axb") {
		t.Fatal("escaped literal matched an unescaped metacharacter")
	}
}
