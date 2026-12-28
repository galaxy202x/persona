package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestParseVocabLine(t *testing.T) {
	cases := []struct {
		line   string
		input  string
		output string
		ok     bool
	}{
		{"", "", "", false},
		{"   ", "", "", false},
		{"# 注释", "", "", false},
		{"  # 注释 ", "", "", false},
		{"acme.billing_api", "acme billing api", "acme.billing_api", true},
		{"Acme.Billing_API", "acme billing api", "Acme.Billing_API", true},
		{"acme billing api=>acme.billing_api", "acme billing api", "acme.billing_api", true},
		{"acme.billing_api = acme.billing_api", "acme billing api", "acme.billing_api", true},
		{"错词=>正确", "错词", "正确", true},
		{"a=b=>c", "a b", "c", true},
		{"普通文本里的箭头 -> 不是分隔符", "普通文本里的箭头 不是分隔符", "普通文本里的箭头 -> 不是分隔符", true},
		{"=>", "", "", false},
		{"a=>", "a", "", false},
		{"=b", "", "b", false},
	}
	for _, tc := range cases {
		e, ok := parseVocabLine(tc.line)
		if ok != tc.ok {
			t.Fatalf("line=%q ok=%v want %v", tc.line, ok, tc.ok)
		}
		if !ok {
			continue
		}
		if e.input != tc.input || e.output != tc.output {
			t.Fatalf("line=%q got (%q,%q) want (%q,%q)", tc.line, e.input, e.output, tc.input, tc.output)
		}
	}
}

func TestVocabularyEnglishWordBoundary(t *testing.T) {
	v := LoadVocabularyForTest(t, []string{"app=>application"})
	if got := v.Apply("open the app now"); got != "open the application now" {
		t.Fatalf("whole word: %q", got)
	}
	if got := v.Apply("apple is fruit"); got != "apple is fruit" {
		t.Fatalf("substring must not match: %q", got)
	}
	// Case and punctuation/space normalization.
	if got := v.Apply("APP,"); got != "application," {
		t.Fatalf("case/punct: %q", got)
	}
	if got := v.Apply("app."); got != "application." {
		t.Fatalf("punct tail: %q", got)
	}
}

func TestVocabularyCanonicalOnlyNormalizes(t *testing.T) {
	v := LoadVocabularyForTest(t, []string{"acme.billing_api"})
	for _, in := range []string{"acme.billing_api", "Acme BILLING API", "acme billing api"} {
		if got := v.Apply(in); got != "acme.billing_api" {
			t.Fatalf("%q -> %q", in, got)
		}
	}
}

func TestVocabularyChineseSubstring(t *testing.T) {
	v := LoadVocabularyForTest(t, []string{"摩托=>motor"})
	if got := v.Apply("我买了一辆摩托"); got != "我买了一辆motor" {
		t.Fatalf("chinese substring: %q", got)
	}
}

func TestVocabularyLongestFirst(t *testing.T) {
	v := LoadVocabularyForTest(t, []string{"app=>a", "app store=>应用商店"})
	if got := v.Apply("app store"); got != "应用商店" {
		t.Fatalf("longest rule must win: %q", got)
	}
	if got := v.Apply("app"); got != "a" {
		t.Fatalf("short rule still applies: %q", got)
	}
}

func TestVocabularyInterimStable(t *testing.T) {
	v := LoadVocabularyForTest(t, []string{"acme billing=>acme.billing"})
	first := v.Apply("acme")
	second := v.Apply("acme billing")
	third := v.Apply("acme billing api")
	if first != "acme" || second != "acme.billing" || third != "acme.billing api" {
		t.Fatalf("interim chain: %q / %q / %q", first, second, third)
	}
	// Re-applying the final text must be idempotent: no cascade.
	if again := v.Apply(second); again != second {
		t.Fatalf("idempotency: %q -> %q", second, again)
	}
}

func TestVocabularyLearnPriorityAndConflict(t *testing.T) {
	dir := t.TempDir()
	static := []string{"acme billing=>静态写法"}
	if _, _, err := LearnVocabulary(dir, "acme billing", "学习写法"); err != nil {
		t.Fatal(err)
	}
	v, err := LoadVocabulary(dir, static)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Apply("acme billing"); got != "学习写法" {
		t.Fatalf("learned must win: %q", got)
	}
	// A second learn update keeps the newest output and bumps count.
	total, updated, err := LearnVocabulary(dir, "ACME.BILLING", "最新写法")
	if err != nil || !updated || total != 1 {
		t.Fatalf("update: total=%d updated=%v err=%v", total, updated, err)
	}
	v, err = LoadVocabulary(dir, static)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Apply("acme billing"); got != "最新写法" {
		t.Fatalf("newest wins: %q", got)
	}

	// Persisted JSON is 0600 and reloadable from a fresh load.
	info, err := os.Stat(filepath.Join(dir, vocabFileName))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("perm=%o want 0600", perm)
	}
	raw, err := os.ReadFile(filepath.Join(dir, vocabFileName))
	if err != nil {
		t.Fatal(err)
	}
	var f learnedFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Entries) != 1 || f.Entries[0].Count != 2 {
		t.Fatalf("entries=%+v", f.Entries)
	}
}

func TestVocabularyMissingFileIsEmpty(t *testing.T) {
	v, err := LoadVocabulary(t.TempDir(), []string{"a=>b"})
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Apply("a"); got != "b" {
		t.Fatalf("static-only load: %q", got)
	}
}

func TestLearnValidatesAndBounds(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := LearnVocabulary(dir, "  ", "x"); err == nil {
		t.Fatal("empty input must fail")
	}
	if _, _, err := LearnVocabulary(dir, "x", ""); err == nil {
		t.Fatal("empty output must fail")
	}
	if _, _, err := LearnVocabulary("", "a", "b"); err == nil {
		t.Fatal("missing data dir must fail")
	}
}

func TestVocabularyReloadAfterLearn(t *testing.T) {
	dir := t.TempDir()
	v, _ := LoadVocabulary(dir, nil)
	// The client reloads on every session; simulate that boundary.
	client := NewClient("key", dir)
	client.vocab = v
	if _, _, err := LearnVocabulary(dir, "错词", "对词"); err != nil {
		t.Fatal(err)
	}
	client.reloadVocabulary()
	if got := client.vocab.Apply("错词"); got != "对词" {
		t.Fatalf("reload picks up learn: %q", got)
	}
}

func LoadVocabularyForTest(t *testing.T, lines []string) *Vocabulary {
	t.Helper()
	v, err := LoadVocabulary(t.TempDir(), lines)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Ensure the apply path handles nil safely (defensive for tests/old paths).
func TestVocabularyNilSafe(t *testing.T) {
	var v *Vocabulary
	if got := v.Apply("x"); got != "x" {
		t.Fatal(got)
	}
}

func TestGlossaryPriorityLearnedOverGlossaryOverStatic(t *testing.T) {
	dir := t.TempDir()
	static := []string{"acme billing=>静态写法", "static_only=>静态独有"}
	if _, _, err := LearnVocabulary(dir, "acme billing", "学习写法"); err != nil {
		t.Fatal(err)
	}
	base, err := LoadVocabulary(dir, static)
	if err != nil {
		t.Fatal(err)
	}
	glossary := []string{"acme billing=>glossary 写法", "glossary_only=>词表独有"}

	merged := base.withGlossary(glossary)
	// Learned wins over a same-key glossary entry.
	if got := merged.Apply("acme billing"); got != "学习写法" {
		t.Fatalf("learned must win over glossary: %q", got)
	}
	// Glossary overrides static for the same key.
	if got := merged.Apply("static only"); got != "静态独有" {
		t.Fatalf("static entry must remain when glossary lacks the key: %q", got)
	}
	// A glossary-only key is active.
	if got := merged.Apply("glossary only"); got != "词表独有" {
		t.Fatalf("glossary entry missing: %q", got)
	}

	// The base vocabulary is untouched: no glossary rules leaked into it.
	if got := base.Apply("glossary only"); got != "glossary only" {
		t.Fatalf("base mutated by glossary merge: %q", got)
	}
	if got := base.Apply("acme billing"); got != "学习写法" {
		t.Fatalf("base learned entry changed: %q", got)
	}
}

func TestGlossaryCanonicalWordNormalization(t *testing.T) {
	base := NewVocabulary(nil)
	// A plain standard word is a whole-token normalization rule: variant
	// spacing/case/punctuation maps to the authored spelling.
	v := base.withGlossary([]string{"acme.billing_api"})
	for _, in := range []string{"acme billing api", "ACME BILLING API", "acme.billing_api"} {
		if got := v.Apply(in); got != "acme.billing_api" {
			t.Fatalf("%q -> %q", in, got)
		}
	}
	// Mapping separators keep working for glossary entries.
	v = base.withGlossary([]string{"错词=>标准词", "另一错词=另一标准词"})
	if got := v.Apply("错词"); got != "标准词" {
		t.Fatalf("=> mapping: %q", got)
	}
	if got := v.Apply("另一错词"); got != "另一标准词" {
		t.Fatalf("= mapping: %q", got)
	}
}

func TestGlossaryEmptyMatchesBaseBehavior(t *testing.T) {
	dir := t.TempDir()
	static := []string{"app=>application"}
	if _, err := LoadVocabulary(dir, static); err != nil {
		t.Fatal(err)
	}
	client := NewClient("key", dir)
	client.staticVocab = static

	// Nil/empty glossary must return the exact base vocabulary and behave
	// like 0.4.0 (no extra copy, no persistence).
	got := client.jobVocabulary(nil)
	if got != client.vocab || got.Apply("app") != "application" {
		t.Fatalf("nil glossary changed behavior")
	}
	got = client.jobVocabulary([]string{})
	if got != client.vocab || got.Apply("app") != "application" {
		t.Fatalf("empty glossary changed behavior")
	}
	if _, err := os.Stat(filepath.Join(dir, vocabFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("glossary path must not create vocabulary.json, stat err=%v", err)
	}
}

func TestGlossaryJobsAreIsolated(t *testing.T) {
	dir := t.TempDir()
	client := NewClient("key", dir)
	client.staticVocab = []string{"shared=>静态"}

	jobA := client.jobVocabulary([]string{"final=>job A"})
	jobB := client.jobVocabulary([]string{"final=>job B"})
	if got := jobA.Apply("final"); got != "job A" {
		t.Fatalf("job A: %q", got)
	}
	if got := jobB.Apply("final"); got != "job B" {
		t.Fatalf("job B: %q", got)
	}
	// Neither job may leak into the shared base or into the other.
	if got := client.vocab.Apply("final"); got != "final" {
		t.Fatalf("shared client vocabulary polluted: %q", got)
	}
	if got := jobA.Apply("final"); got != "job A" {
		t.Fatalf("job A changed after job B: %q", got)
	}
}

func TestNormalizeGlossaryDedupesAndTrims(t *testing.T) {
	in := []string{"  a=>b  ", "", "   ", "a=>b", "c"}
	out := normalizeGlossary(in)
	want := []string{"a=>b", "c"}
	if !slices.Equal(out, want) {
		t.Fatalf("got %v want %v", out, want)
	}
	if normalizeGlossary(nil) != nil || normalizeGlossary([]string{"", "  "}) != nil {
		t.Fatal("empty glossary must stay nil")
	}
}
