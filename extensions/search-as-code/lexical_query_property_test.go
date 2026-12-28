package main

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseQueryTermsMultilingualPunctuationAndLongInputs(t *testing.T) {
	// CJK runs of mixed scripts become overlapping bigrams; a single CJK character stays itself.
	if got := parseQueryTerms("ひらがなカタカナ한글").Terms; !slices.Equal(got, []string{
		"ひら", "らが", "がな", "なカ", "カタ", "タカ", "カナ", "ナ한", "한글",
	}) {
		t.Fatalf("mixed CJK bigrams = %q", got)
	}
	if got := parseQueryTerms("库").Terms; !slices.Equal(got, []string{"库"}) {
		t.Fatalf("single CJK rune = %q", got)
	}

	// Quoted phrases stay whole, including spaces and punctuation; a negative quoted phrase is excluded as one term.
	q := parseQueryTerms(`"exit status 2" -"bad path"`)
	if !slices.Equal(q.Terms, []string{"exit status 2"}) || !slices.Equal(q.Negative, []string{"bad path"}) {
		t.Fatalf("quoted phrases: terms=%q negative=%q", q.Terms, q.Negative)
	}
	// An unterminated quote falls back to ordinary word splitting instead of swallowing the query.
	if got := parseQueryTerms(`"foo bar`).Terms; !slices.Equal(got, []string{"foo", "bar"}) {
		t.Fatalf("unterminated quote = %q", got)
	}

	// An inline key with a slash is not an inline filter and stays a searchable term.
	got := parseQueryTerms("foo/bar:baz")
	if !slices.Equal(got.Terms, []string{"foo/bar:baz", "foo", "bar", "baz"}) {
		t.Fatalf("slash key terms = %q", got.Terms)
	}
	// A known inline key with a value is skipped entirely; with an empty value it stays searchable.
	if qt := parseQueryTerms("scope:all"); !qt.empty() || len(qt.Raw) != 0 {
		t.Fatalf("inline filter must yield no terms: %+v", qt)
	}
	if got := parseQueryTerms("scope:").Terms; !slices.Equal(got, []string{"scope"}) {
		t.Fatalf("empty inline value = %q", got)
	}

	// Punctuation-only and control-character-only inputs fall back to literal substring search.
	if got := parseQueryTerms("...").Terms; !slices.Equal(got, []string{"..."}) {
		t.Fatalf("punctuation literal = %q", got)
	}
	if got := parseQueryTerms("\x01").Terms; !slices.Equal(got, []string{"\x01"}) {
		t.Fatalf("control literal = %q", got)
	}
	// Whitespace and duplicates collapse to one term.
	if got := parseQueryTerms("  x \t\n x ").Terms; !slices.Equal(got, []string{"x"}) {
		t.Fatalf("dedupe = %q", got)
	}

	// A word with inner punctuation longer than 64 runes keeps only its alphanumeric pieces.
	long := strings.Repeat("a", 70) + ".b"
	terms := parseQueryTerms(long).Terms
	if !slices.Equal(terms, []string{strings.Repeat("a", 70), "b"}) {
		t.Fatalf("long dotted word terms = %d items: %q", len(terms), terms)
	}
	// A very long query stays bounded by deduplication.
	huge := strings.Repeat("alpha ", 5000)
	if got := parseQueryTerms(huge).Terms; !slices.Equal(got, []string{"alpha"}) {
		t.Fatalf("huge query = %q", got)
	}
}

func TestSplitTermAndTermFreqBoundaries(t *testing.T) {
	if got := splitTerm("nodes.call"); !slices.Equal(got, []string{"nodes.call", "nodes", "call"}) {
		t.Fatalf("splitTerm nodes.call = %q", got)
	}
	if got := splitTerm("a/b/c/d"); !slices.Equal(got, []string{"a/b/c/d", "a", "b", "c", "d"}) {
		t.Fatalf("splitTerm path = %q", got)
	}
	if got := splitTerm("数据库-v2"); !slices.Equal(got, []string{"数据", "据库", "v2"}) {
		t.Fatalf("splitTerm mixed CJK = %q", got)
	}
	if got := splitTerm(""); len(got) != 0 {
		t.Fatalf("splitTerm empty = %q", got)
	}

	if n := termFreq("google go-to go", "go"); n != 2 {
		t.Fatalf("short term boundary count = %d, want 2", n)
	}
	if n := termFreq("_go go. xgo", "go"); n != 1 {
		t.Fatalf("underscore is a word byte: %d, want 1", n)
	}
	if n := termFreq("nodes node", "node"); n != 2 {
		t.Fatalf("long term counts substrings: %d, want 2", n)
	}
	if n := termFreq(strings.Repeat("go ", 100), "go"); n != 50 {
		t.Fatalf("term frequency cap = %d, want 50", n)
	}
	if n := termFreq("abc", ""); n != 0 {
		t.Fatalf("empty term = %d", n)
	}
	if n := termFreq("", "abc"); n != 0 {
		t.Fatalf("empty text = %d", n)
	}
}

func TestLexicalScoringBoundsAndTitleScore(t *testing.T) {
	q := parseQueryTerms("alpha beta")
	c := newLexCorpus(q)
	dAll := c.observe("alpha beta alpha")
	dOne := c.observe("alpha only")
	dNone := c.observe("nothing here")
	c.finish()

	if c.n != 3 || c.ideal <= 0 || c.avgLen <= 0 {
		t.Fatalf("corpus stats: n=%d ideal=%v avgLen=%v", c.n, c.ideal, c.avgLen)
	}
	sAll, hAll := c.score(dAll)
	sOne, hOne := c.score(dOne)
	sNone, hNone := c.score(dNone)
	if hAll != 2 || !(sAll > 0 && sAll < 1) || math.IsNaN(sAll) || math.IsInf(sAll, 0) {
		t.Fatalf("all-terms score = %v hits=%d", sAll, hAll)
	}
	if hOne != 1 || !(sOne > 0 && sOne < sAll) {
		t.Fatalf("partial score = %v hits=%d, want below %v", sOne, hOne, sAll)
	}
	if sNone != 0 || hNone != 0 {
		t.Fatalf("no-hit score = %v hits=%d", sNone, hNone)
	}
	if got := c.titleScore("alpha beta"); got != 1 {
		t.Fatalf("title holding every term = %v, want 1", got)
	}
	partial := c.titleScore("alpha")
	if !(partial > 0 && partial < 1) {
		t.Fatalf("partial title score = %v", partial)
	}
	if got := c.titleScore("unrelated"); got != 0 {
		t.Fatalf("unrelated title score = %v", got)
	}

	// A negative term disqualifies the turn regardless of positive matches.
	qn := parseQueryTerms("alpha -secret")
	cn := newLexCorpus(qn)
	dn := cn.observe("alpha secret")
	cn.finish()
	if !dn.neg {
		t.Fatal("negative term must mark the document")
	}
	if s, h := cn.score(dn); s != 0 || h != 0 {
		t.Fatalf("negative doc score = %v hits=%d", s, h)
	}

	// A corpus with no turns still yields finite, bounded scores; no query terms means no ideal score.
	ce := newLexCorpus(q)
	ce.finish()
	if s, h := ce.score(lexDoc{tf: []int{1, 1}, len: 1}); math.IsNaN(s) || math.IsInf(s, 0) || s < 0 || s > 1 || h != 2 {
		t.Fatalf("empty corpus score = %v hits=%d", s, h)
	}
	qe := newLexCorpus(parseQueryTerms(""))
	qe.finish()
	if qe.ideal != 0 {
		t.Fatalf("termless corpus ideal = %v, want 0", qe.ideal)
	}
	if s, h := qe.score(lexDoc{tf: []int{}, len: 1}); s != 0 || h != 0 {
		t.Fatalf("termless corpus score = %v hits=%d", s, h)
	}
	if got := qe.titleScore("alpha beta"); got != 0 {
		t.Fatalf("termless corpus title = %v", got)
	}
}

// lexPropRNG is a tiny deterministic xorshift generator, stable across Go versions.
type lexPropRNG uint64

func (r *lexPropRNG) next() uint64 {
	x := uint64(*r)
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	*r = lexPropRNG(x)
	return x
}

func (r *lexPropRNG) intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(r.next() % uint64(n))
}

func TestLexicalQueryBoundedInvariants(t *testing.T) {
	const seeds = 16
	wordPool := []string{"alpha", "beta", "go", "db", "数据库", "超时", "ひらがな", "한글", "nodes.call", "foo/bar.go", "err"}
	phrasePool := []string{`"exit status 2"`, `"数据库 超时"`, `"go test"`}
	inlinePool := []string{"scope:all", "model:opus", "project:persona"}
	literalPool := []string{"=>", "..."}

	var (
		queryWithTerms   int
		queryEmpty       int
		docsObserved     int
		positiveDocs     int
		negativeDocs     int
		negWithPositive  int
		totalExecHits    int
		totalExecNegSkip int
	)

	for seed := 0; seed < seeds; seed++ {
		rng := lexPropRNG(uint64(seed+1)*0x9e3779b97f4a7c15 | 1)

		// Build a query from a mix of plain words, phrases, inline filters, literals and (on odd seeds) a negative
		// term; every fourth seed uses only inline filters so the empty-term path is exercised too.
		var parts []string
		var plainWords []string
		negWord := ""
		if seed%4 == 3 {
			parts = append(parts, inlinePool[rng.intn(len(inlinePool))])
		} else {
			for i := 0; i < 1+rng.intn(3); i++ {
				w := wordPool[rng.intn(len(wordPool))]
				parts = append(parts, w)
				plainWords = append(plainWords, w)
			}
			parts = append(parts, phrasePool[rng.intn(len(phrasePool))])
			if rng.intn(2) == 0 {
				parts = append(parts, inlinePool[rng.intn(len(inlinePool))])
			}
			if rng.intn(3) == 0 {
				parts = append(parts, literalPool[rng.intn(len(literalPool))])
			}
			if seed%2 == 1 {
				negWord = wordPool[rng.intn(len(wordPool))]
				parts = append(parts, "-"+negWord)
			}
		}
		query := strings.Join(parts, " ")

		q := parseQueryTerms(query)
		q2 := parseQueryTerms(query)
		if !reflect.DeepEqual(q, q2) {
			t.Fatalf("seed %d: parseQueryTerms is not deterministic: %+v vs %+v", seed, q, q2)
		}
		if q.empty() {
			queryEmpty++
		} else {
			queryWithTerms++
		}
		for _, list := range [][]string{q.Terms, q.Negative, q.Raw} {
			seen := map[string]bool{}
			for _, term := range list {
				if term == "" || strings.TrimSpace(term) == "" {
					t.Fatalf("seed %d: empty term in %q", seed, list)
				}
				if term != strings.ToLower(term) {
					t.Fatalf("seed %d: term %q is not lower-cased", seed, term)
				}
				if seen[term] {
					t.Fatalf("seed %d: duplicate term %q in %q", seed, term, list)
				}
				seen[term] = true
			}
		}

		// Documents are drawn from the same vocabulary so hits are common, with one doc built from every plain word.
		texts := make([]string, 0, 5)
		if len(plainWords) > 0 {
			first := strings.Join(plainWords, " ")
			if negWord != "" {
				first += " " + negWord // positive hits present, but the negative term must still exclude the session
			}
			texts = append(texts, first)
		}
		for i := 0; i < 4; i++ {
			n := 2 + rng.intn(3)
			var toks []string
			for j := 0; j < n; j++ {
				toks = append(toks, wordPool[rng.intn(len(wordPool))])
			}
			if negWord != "" && i == 0 {
				toks = append(toks, negWord)
			}
			texts = append(texts, strings.Join(toks, " ")+strings.Repeat(" filler", rng.intn(8)))
		}

		corpus := newLexCorpus(q)
		docs := make([]lexDoc, len(texts))
		for i, text := range texts {
			docs[i] = corpus.observe(text)
		}
		corpus.finish()

		var sessions []*SessionRecord
		docNeg := map[string]bool{}
		for i, d := range docs {
			docsObserved++
			if d.neg {
				negativeDocs++
				if slices.ContainsFunc(d.tf, func(f int) bool { return f > 0 }) {
					negWithPositive++
				}
			}
			if len(d.tf) != len(q.Terms) || d.len < 1 {
				t.Fatalf("seed %d doc %d: malformed lexDoc %+v", seed, i, d)
			}
			s, hits := corpus.score(d)
			s2, hits2 := corpus.score(d)
			if s != s2 || hits != hits2 {
				t.Fatalf("seed %d doc %d: score not deterministic: (%v,%d) vs (%v,%d)", seed, i, s, hits, s2, hits2)
			}
			if math.IsNaN(s) || math.IsInf(s, 0) || s < 0 || s > 1 {
				t.Fatalf("seed %d doc %d: score %v out of [0,1]", seed, i, s)
			}
			if hits < 0 || hits > len(q.Terms) {
				t.Fatalf("seed %d doc %d: hits %d out of range for %d terms", seed, i, hits, len(q.Terms))
			}
			if d.neg && (s != 0 || hits != 0) {
				t.Fatalf("seed %d doc %d: negative doc scored %v hits=%d", seed, i, s, hits)
			}
			if hits == 0 && s != 0 {
				t.Fatalf("seed %d doc %d: zero hits with score %v", seed, i, s)
			}
			if hits > 0 {
				positiveDocs++
				if s <= 0 {
					t.Fatalf("seed %d doc %d: positive hits with score %v", seed, i, s)
				}
			}
			titleScore := corpus.titleScore(texts[i])
			if math.IsNaN(titleScore) || math.IsInf(titleScore, 0) || titleScore < 0 || titleScore > 1 {
				t.Fatalf("seed %d doc %d: titleScore %v out of [0,1]", seed, i, titleScore)
			}

			id := "s-" + string(rune('a'+seed)) + "-" + string(rune('a'+i))
			docNeg[id] = d.neg
			sessions = append(sessions, &SessionRecord{
				SessionID: id, Project: "p", Title: id, UpdatedAt: t0.Add(-time.Duration(i) * time.Hour),
				Turns: []SessionTurn{
					{Line: 1, Role: "user", Text: texts[i]},
					{Line: 2, Role: "assistant", Text: texts[i]},
				},
			})
		}

		res := executeSessions(nil, sessions, statsOf(sessions), scanProg(map[string]string{"query": query}), t0)
		seenHits := map[string]bool{}
		for _, h := range res.Hits {
			totalExecHits++
			if seenHits[h.SessionID] {
				t.Fatalf("seed %d: duplicate hit %q", seed, h.SessionID)
			}
			seenHits[h.SessionID] = true
			if docNeg[h.SessionID] {
				t.Fatalf("seed %d: negative session %q was returned", seed, h.SessionID)
			}
			if math.IsNaN(h.Score) || math.IsInf(h.Score, 0) || h.Score < 0 || h.Score > 12.0001 {
				t.Fatalf("seed %d: hit score %v out of bounded range", seed, h.Score)
			}
		}
		for id, neg := range docNeg {
			if neg && seenHits[id] {
				t.Fatalf("seed %d: negative session %q returned", seed, id)
			}
			if neg && !seenHits[id] {
				totalExecNegSkip++
			}
		}
	}

	// Anti-vacuity gates: every property above must have actually been exercised.
	if queryWithTerms == 0 || queryEmpty == 0 || queryWithTerms+queryEmpty != seeds {
		t.Fatalf("anti-vacuity: seeds split into %d non-empty and %d empty queries", queryWithTerms, queryEmpty)
	}
	if docsObserved < seeds*4 {
		t.Fatalf("anti-vacuity: only %d documents scored", docsObserved)
	}
	if positiveDocs == 0 {
		t.Fatal("anti-vacuity: no document ever had a positive lexical hit")
	}
	if negativeDocs == 0 || negWithPositive == 0 || totalExecNegSkip == 0 {
		t.Fatalf("anti-vacuity: negative exclusion not exercised on a matching document (docs=%d matching=%d skipped=%d)", negativeDocs, negWithPositive, totalExecNegSkip)
	}
	if totalExecHits == 0 {
		t.Fatal("anti-vacuity: executeSessions produced no hits across all seeds")
	}
}

func TestWordLabelsAndPlainLanguageFallbacks(t *testing.T) {
	roleCases := map[string]string{
		"User": "你", "Assistant": "助手", "Error": "报错", "File": "文件", "Tool": "工具输出",
		"Custom": "Custom", "": "内容",
	}
	for in, want := range roleCases {
		if got := roleLabel(in); got != want {
			t.Fatalf("roleLabel(%q) = %q, want %q", in, got, want)
		}
	}
	harnessCases := map[string]string{
		"claude-code": "Claude Code", "claude": "Claude Code", "codex": "Codex", "file": "代码文件",
		"cursor": harnessLabels["cursor"], "cursor-cli": harnessLabels["cursor-cli"],
		"antigravity": harnessLabels["antigravity"], "gemini-cli": harnessLabels["gemini-cli"],
		"": "未知工具", "other-agent": "other-agent",
	}
	for in, want := range harnessCases {
		if got := harnessLabel(in); got != want {
			t.Fatalf("harnessLabel(%q) = %q, want %q", in, got, want)
		}
	}
	errorKinds := map[string]string{
		"panic": "程序崩溃", "timeout": "超时", "quota_or_ratelimit": "额度或限流",
		"auth_or_permission": "没有权限", "command_or_test_failure": "命令或测试失败",
		"runtime_error": "报错", "": "报错",
	}
	for in, want := range errorKinds {
		if got := errorKindLabel(in); got != want {
			t.Fatalf("errorKindLabel(%q) = %q, want %q", in, got, want)
		}
	}
	if locationLabel(locationArchived) != "已移到云端" || locationLabel(locationUnconfirmed) != "可能没传完" || locationLabel("x") != "x" {
		t.Fatal("locationLabel fallback mismatch")
	}
	if groupFieldLabel("project") != "项目" || groupFieldLabel("branch") != "分支" || groupFieldLabel("other") != "other" {
		t.Fatal("groupFieldLabel fallback mismatch")
	}
	if groupKeyLabel("machine", "studio（hub）") != "studio（主电脑）" || groupKeyLabel("project", "alpha") != "alpha" {
		t.Fatal("groupKeyLabel mismatch")
	}
	if got := machineTitle("a（hub）b（hub）"); got != "a（主电脑）b（hub）" {
		t.Fatalf("machineTitle must replace only the first occurrence: %q", got)
	}
	if !hasHan("abc中") || hasHan("abc") || hasHan("") {
		t.Fatal("hasHan mismatch")
	}

	// resultTitle names recipes, pipeline code, typed words, error scope and the default.
	if got := resultTitle(&ExecutionResult{}, &Recipe{Name: "r"}); got != "常用搜索 · r" {
		t.Fatalf("recipe title = %q", got)
	}
	if got := resultTitle(&ExecutionResult{Program: SearchProgram{Query: `scan_sessions(query="x") |> limit(n=1)`}}, nil); got != "按你写的步骤搜到的结果" {
		t.Fatalf("pipeline title = %q", got)
	}
	longQuery := strings.Repeat("长", 60)
	if got := resultTitle(&ExecutionResult{Program: SearchProgram{Query: "  " + longQuery + " "}}, nil); !strings.HasPrefix(got, "「") || !strings.HasSuffix(got, "」的搜索结果") || len([]rune(got)) > 40+8 {
		t.Fatalf("clipped query title = %q", got)
	}
	if got := resultTitle(&ExecutionResult{Program: SearchProgram{Scope: "errors"}}, nil); got != "最近出现报错的聊天" {
		t.Fatalf("errors title = %q", got)
	}
	if got := resultTitle(&ExecutionResult{}, nil); got != "最近的聊天" {
		t.Fatalf("default title = %q", got)
	}

	// restoreFailure wraps raw messages and keeps messages written for the user.
	if got := restoreFailure("   "); !strings.HasPrefix(got, "没能恢复。") {
		t.Fatalf("empty restore failure = %q", got)
	}
	if got := restoreFailure("恢复失败：disk full"); !strings.Contains(got, "（详情：disk full）") {
		t.Fatalf("prefixed restore failure = %q", got)
	}
	if got := restoreFailure("network unreachable"); !strings.Contains(got, "（详情：network unreachable）") {
		t.Fatalf("raw restore failure = %q", got)
	}
	if got := restoreFailure("已经是中文说明"); got != "已经是中文说明" {
		t.Fatalf("user-facing restore failure changed: %q", got)
	}
	for _, action := range []string{"search", "pivot-query", "scope", "run-code", "save-recipe", "delete-recipe", "run-recipe", "rerun-history", "other"} {
		if got := actionFailure(action, errStub("boom")); got == "" || !strings.Contains(got, "boom") {
			t.Fatalf("actionFailure(%q) = %q", action, got)
		}
	}
	if got := actionFailure("other", errStub("中文错误")); got != "中文错误" {
		t.Fatalf("Chinese default action error = %q", got)
	}
	if dedupLabel("") != "聊天" || dedupLabel("session") != "聊天" || dedupLabel("file") != "文件" || dedupLabel("title") != "标题" || dedupLabel("x") != "x" {
		t.Fatal("dedupLabel mismatch")
	}
	if rankLabel("freshness") != "时间（新的在前）" || rankLabel("errors_first") != "报错在前、再按相关程度" || rankLabel("x") != "相关程度和新旧" {
		t.Fatal("rankLabel mismatch")
	}
}

type errStub string

func (e errStub) Error() string { return string(e) }
