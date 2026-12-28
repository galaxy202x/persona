package main

import (
	"context"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPipelineParserMalformedInputsAndPositionalArgs(t *testing.T) {
	for _, code := range []string{"", "# only a comment", "// nope\n\n"} {
		if _, err := parsePipelineCode(code); err == nil || !strings.Contains(err.Error(), "一个搜索步骤都没有") {
			t.Fatalf("empty pipeline %q error = %v", code, err)
		}
	}
	var many []string
	for i := 0; i <= maxSteps; i++ {
		many = append(many, "limit(n=1)")
	}
	if _, err := parsePipelineCode(strings.Join(many, "\n")); err == nil || !strings.Contains(err.Error(), "最多") {
		t.Fatalf("too many steps error = %v", err)
	}
	for _, code := range []string{
		"not_a_call",
		"frobnicate()",
		`scan_sessions(query="x)`,
		"scan_sessions(query=)",
		`scan_sessions(query="x" bad)`,
		`scan_sessions(query="x"y)`,
		`where("x")`,
	} {
		if _, err := parsePipelineCode(code); err == nil {
			t.Fatalf("malformed pipeline %q was accepted", code)
		}
	}

	steps, err := parsePipelineCode(strings.Join([]string{
		"# comment",
		`scan_sessions("hello")`,
		`scan_files("pkg")`,
		`match_regex("foo")`,
		`group_by("model")`,
		`correlate("project")`,
		`dedup("title")`,
		`rank("freshness")`,
		`limit(10)`,
		`limit("20")`,
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []map[string]string{
		{"query": "hello"}, {"pattern": "pkg"}, {"pattern": "foo"}, {"field": "model"},
		{"by": "project"}, {"by": "title"}, {"by": "freshness"}, {"n": "10"}, {"n": "20"},
	}
	if len(steps) != len(wantArgs) {
		t.Fatalf("positional steps = %+v", steps)
	}
	for i, want := range wantArgs {
		if !reflect.DeepEqual(steps[i].Args, want) {
			t.Fatalf("step %d args = %v, want %v", i, steps[i].Args, want)
		}
	}

	args, named, err := parseStepArgs(`query="a\"b\\c", n=5, flag='x'`)
	if err != nil || !named || args["query"] != `a"b\c` || args["n"] != "5" || args["flag"] != "x" {
		t.Fatalf("parseStepArgs escapes = %v named=%v err=%v", args, named, err)
	}
	args, named, err = parseStepArgs(`query = "x"  scope='all',`)
	if err != nil || !named || args["query"] != "x" || args["scope"] != "all" {
		t.Fatalf("parseStepArgs spacing = %v named=%v err=%v", args, named, err)
	}
	if _, named, err := parseStepArgs(`=1`); err != nil || named {
		t.Fatalf("positional fallback = named=%v err=%v", named, err)
	}
	if _, _, err := parseStepArgs(`query="unterminated`); err == nil || !strings.Contains(err.Error(), "unterminated") {
		t.Fatalf("unterminated error = %v", err)
	}
	if _, _, err := parseStepArgs(`query=`); err == nil || !strings.Contains(err.Error(), "missing value") {
		t.Fatalf("missing value error = %v", err)
	}

	unquotes := map[string]string{
		`"a\nb"`:     "a\nb",
		`"a\qb"`:     `a\qb`,
		`"a\"b\\c"`:  `a"b\c`,
		`'a\'b'`:     "a'b",
		`'a"b'`:      `a"b`,
		`bare`:       "bare",
		` "spaced" `: "spaced",
	}
	for in, want := range unquotes {
		if got := unquoteStepString(in); got != want {
			t.Fatalf("unquoteStepString(%s) = %q, want %q", in, got, want)
		}
	}

	parts := splitPipelineSteps(`scan_sessions(query="a |> b \" |> c") |> limit(n=1)`)
	if !slices.Equal(parts, []string{`scan_sessions(query="a |> b \" |> c") `, " limit(n=1)"}) {
		t.Fatalf("splitPipelineSteps quotes = %q", parts)
	}
	if parts := splitPipelineSteps("limit(n=1)"); len(parts) != 1 {
		t.Fatalf("splitPipelineSteps single = %q", parts)
	}

	if err := validateSteps(nil); err == nil {
		t.Fatal("empty steps must be refused")
	}
	if err := validateSteps([]StepSpec{{Op: "where", Args: map[string]string{"role": "user"}}}); err == nil {
		t.Fatal("pipeline without a source must be refused")
	}
	valid := [][]StepSpec{
		{{Op: "scan_files", Args: map[string]string{"pattern": "x"}}},
		{{Op: "scan_sessions"}, {Op: "match_regex", Args: map[string]string{"pattern": "a(b)"}}},
		{{Op: "scan_sessions"}, {Op: "limit", Args: map[string]string{"n": "1"}}},
		{{Op: "scan_sessions"}, {Op: "limit", Args: map[string]string{"n": "100"}}},
	}
	for i, steps := range valid {
		if err := validateSteps(steps); err != nil {
			t.Fatalf("valid steps %d refused: %v", i, err)
		}
	}
	invalid := [][]StepSpec{
		{{Op: "scan_sessions", Args: map[string]string{"scope": "bogus"}}},
		{{Op: "scan_sessions", Args: map[string]string{"mode": "fuzzy"}}},
		{{Op: "scan_sessions"}, {Op: "match_regex"}},
		{{Op: "scan_sessions"}, {Op: "match_regex", Args: map[string]string{"pattern": "("}}},
		{{Op: "scan_sessions"}, {Op: "limit", Args: map[string]string{"n": "0"}}},
		{{Op: "scan_sessions"}, {Op: "limit", Args: map[string]string{"n": "101"}}},
		{{Op: "scan_sessions"}, {Op: "limit", Args: map[string]string{"n": "abc"}}},
	}
	for i, steps := range invalid {
		if err := validateSteps(steps); err == nil {
			t.Fatalf("invalid steps %d accepted", i)
		}
	}
}

func TestCompileOverridesAndNaturalLanguageTokens(t *testing.T) {
	recipe := &Recipe{ID: "my-recipe", Name: "我的配方", Scope: "errors", Code: `scan_sessions(query="x") |> limit(n=9)`}
	p, err := CompileProgram(CompileInput{Recipe: recipe})
	if err != nil {
		t.Fatal(err)
	}
	if p.RecipeID != "my-recipe" || p.Title != "我的配方" || p.Scope != "errors" ||
		p.Steps[0].Args["scope"] != "errors" || p.Steps[0].Args["query"] != "x" {
		t.Fatalf("recipe compile = %+v", p)
	}
	p, err = CompileProgram(CompileInput{Recipe: recipe, Scope: "all"})
	if err != nil || p.Scope != "all" || p.Steps[0].Args["scope"] != "all" {
		t.Fatalf("recipe scope override = %+v, %v", p, err)
	}
	p, err = CompileProgram(CompileInput{Recipe: recipe, Scope: "bogus"})
	if err != nil || p.Scope != "conversation" || p.Steps[0].Args["scope"] != "conversation" {
		t.Fatalf("invalid scope must fall back to conversation: %+v, %v", p, err)
	}

	// Explicit code accepts overrides, capped limit, lower-cased mode, and ignores pipeline-like query text.
	p, err = CompileProgram(CompileInput{
		Code:  `scan_sessions(query="orig", scope="all") |> limit(n=5)`,
		Query: "new words", Scope: "user", Project: "proj", Harness: "codex", Model: "m1",
		Since: "7d", Machine: "m-1", ProjectKey: "pk", Mode: "LEXICAL", Limit: 500,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "搜索 · new words" || p.Query != "new words" || p.Scope != "user" {
		t.Fatalf("code override header = %+v", p)
	}
	a := p.Steps[0].Args
	if a["query"] != "new words" || a["scope"] != "user" || a["project"] != "proj" || a["harness"] != "codex" ||
		a["model"] != "m1" || a["since"] != "7d" || a["machine"] != "m-1" || a["project_key"] != "pk" || a["mode"] != "lexical" {
		t.Fatalf("scan_sessions overrides = %v", a)
	}
	if p.Steps[1].Args["n"] != "100" {
		t.Fatalf("limit cap override = %v", p.Steps[1].Args)
	}
	p, err = CompileProgram(CompileInput{Code: `scan_sessions(query="x") |> limit(n=5)`, Query: `scan_sessions(query="y")`, Limit: 0, Mode: "fuzzy"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "自己写的搜索步骤" || p.Steps[0].Args["query"] != "x" || p.Steps[1].Args["n"] != "5" || p.Steps[0].Args["mode"] != "" {
		t.Fatalf("pipeline-like query / invalid mode override: %+v", p)
	}

	// Natural-language tokens fill the scan step and add the matching operators.
	p, err = CompileProgram(CompileInput{
		Query: "scope:user project:alpha harness:claude model:opus since:7d machine:m1 mode:lexical " +
			"regex:foo group:model correlate:project file:*.go without:tools alpha",
		ProjectKey: "pk", Limit: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	a = p.Steps[0].Args
	if a["query"] != "alpha" || a["scope"] != "user" || a["project"] != "alpha" || a["harness"] != "claude" ||
		a["model"] != "opus" || a["since"] != "7d" || a["machine"] != "m1" || a["mode"] != "lexical" || a["project_key"] != "pk" {
		t.Fatalf("natural-language scan args = %v", a)
	}
	var ops []string
	for _, s := range p.Steps {
		ops = append(ops, s.Op)
	}
	if !slices.Equal(ops, []string{"scan_sessions", "scan_files", "exclude_tools", "match_regex", "correlate", "group_by", "rank", "limit"}) {
		t.Fatalf("natural-language ops = %v", ops)
	}
	if p.Steps[1].Args["glob"] != "*.go" || p.Steps[3].Args["pattern"] != "foo" ||
		p.Steps[4].Args["by"] != "project" || p.Steps[5].Args["field"] != "model" ||
		p.Steps[6].Args["by"] != "relevance_freshness" || p.Steps[7].Args["n"] != "100" {
		t.Fatalf("natural-language step args = %+v", p.Steps)
	}
	if p.Scope != "user" || p.Title != "搜索 · alpha" {
		t.Fatalf("natural-language header = %+v", p)
	}

	// Invalid inline tokens stay free words; a hybrid mode adds no explicit mode argument.
	p, err = CompileProgram(CompileInput{Query: "scope:bogus mode:fuzzy mode:hybrid without:all error"})
	if err != nil {
		t.Fatal(err)
	}
	if q := p.Steps[0].Args["query"]; !strings.Contains(q, "scope:bogus") || !strings.Contains(q, "mode:fuzzy") || !strings.Contains(q, "without:all") {
		t.Fatalf("invalid inline tokens were dropped: %q", q)
	}
	if p.Steps[0].Args["mode"] != "" {
		t.Fatalf("hybrid mode must not be written explicitly: %v", p.Steps[0].Args)
	}
	rank := p.Steps[len(p.Steps)-2]
	if rank.Op != "rank" || rank.Args["by"] != "errors_first" {
		t.Fatalf("error intent rank = %+v", rank)
	}
	for _, q := range []string{"报错", "异常", "失败", "panic"} {
		p, err := CompileProgram(CompileInput{Query: q})
		if err != nil {
			t.Fatal(err)
		}
		last := p.Steps[len(p.Steps)-2]
		if last.Args["by"] != "errors_first" {
			t.Fatalf("query %q rank = %v", q, last.Args)
		}
	}

	// exclude_tools defaults on only for the conversation scope, and an explicit value overrides it.
	p, err = CompileProgram(CompileInput{Query: "x", Scope: "all"})
	if err != nil || slices.ContainsFunc(p.Steps, func(s StepSpec) bool { return s.Op == "exclude_tools" }) {
		t.Fatalf("scope all default exclude_tools: %+v, %v", p.Steps, err)
	}
	no := false
	p, err = CompileProgram(CompileInput{Query: "x", Scope: "conversation", ExcludeTools: &no})
	if err != nil || slices.ContainsFunc(p.Steps, func(s StepSpec) bool { return s.Op == "exclude_tools" }) {
		t.Fatalf("exclude_tools=false ignored: %+v, %v", p.Steps, err)
	}
	yes := true
	p, err = CompileProgram(CompileInput{Query: "x", Scope: "all", ExcludeTools: &yes})
	if err != nil || !slices.ContainsFunc(p.Steps, func(s StepSpec) bool { return s.Op == "exclude_tools" }) {
		t.Fatalf("exclude_tools=true ignored: %+v, %v", p.Steps, err)
	}

	// Titles and regex validation of natural-language queries.
	if p, err := CompileProgram(CompileInput{}); err != nil || p.Title != "最近的聊天" {
		t.Fatalf("default title = %q, %v", p.Title, err)
	}
	if p, err := CompileProgram(CompileInput{Query: "scope:errors"}); err != nil || p.Title != "最近出现报错的聊天" || p.Scope != "errors" {
		t.Fatalf("errors title = %q scope=%q, %v", p.Title, p.Scope, err)
	}
	if _, err := CompileProgram(CompileInput{Query: "regex:("}); err == nil || !strings.Contains(err.Error(), "regex:(") {
		t.Fatalf("invalid regex token error = %v", err)
	}

	for q, want := range map[string]bool{
		"scan_sessions(query=\"x\")": true, "  limit(n=1)": true, "a |> b": true,
		"scan_sessions": false, "scan_sessionsx(": false, "": false,
	} {
		if got := looksLikePipelineCode(q); got != want {
			t.Fatalf("looksLikePipelineCode(%q) = %v, want %v", q, got, want)
		}
	}
}

func operatorSessions() []*SessionRecord {
	return []*SessionRecord{
		{
			SessionID: "s1", Project: "alpha", Title: "first title", Branch: "main", Harness: "claude-code",
			Model: "m1", UpdatedAt: t0, ErrorCount: 1, Files: []string{"pkg/shared/config.go"},
			Turns: []SessionTurn{
				{Line: 1, Role: "user", Text: "needle in user"},
				{Line: 2, Role: "tool", Text: "needle tool", IsTool: true},
				{Line: 3, Role: "assistant", Text: "needle reply"},
				{Line: 4, Role: "error", Text: "panic: needle", IsError: true, ErrorKind: "panic"},
			},
		},
		{
			SessionID: "s2", Project: "beta", Title: "second title", Branch: "dev", Harness: "codex",
			Model: "m2", UpdatedAt: t0.Add(-24 * time.Hour), Files: []string{"config.go"},
			Turns: []SessionTurn{
				{Line: 1, Role: "user", Text: "other"},
				{Line: 2, Role: "assistant", Text: "needle"},
			},
		},
		{
			SessionID: "s3", Project: "alpha", Title: "third title", Branch: "main", Harness: "claude-code",
			Model: "m1", UpdatedAt: t0.Add(-time.Hour), Files: []string{"pkg/x.go"},
			Turns: []SessionTurn{
				{Line: 1, Role: "user", Text: "needle again"},
				{Line: 2, Role: "assistant", Text: "fine"},
			},
		},
	}
}

func scanHits(t *testing.T, sessions []*SessionRecord, query, scope string) []*SearchHit {
	t.Helper()
	prog := SearchProgram{Steps: []StepSpec{{Op: "scan_sessions", Args: map[string]string{"query": query, "scope": scope}}}}
	res := executeSessions(nil, sessions, statsOf(sessions), prog, t0)
	return res.Hits
}

func TestOperatorBoundariesWhereExcludeRegexAndDedup(t *testing.T) {
	sessions := operatorSessions()

	hits := scanHits(t, sessions, "needle", "all")
	if len(hits) != 3 {
		t.Fatalf("baseline hits = %d", len(hits))
	}
	whereCases := []struct {
		name string
		args map[string]string
		want []string
	}{
		{"project", map[string]string{"project": "alp"}, []string{"s1", "s3"}},
		{"harness", map[string]string{"harness": "codex"}, []string{"s2"}},
		{"model", map[string]string{"model": "m1"}, []string{"s1", "s3"}},
		{"machine", map[string]string{"machine": "all"}, []string{"s1", "s2", "s3"}},
		{"since", map[string]string{"since": "2h"}, []string{"s1", "s3"}},
		{"has_error true", map[string]string{"has_error": "true"}, []string{"s1"}},
		{"has_error false", map[string]string{"has_error": "false"}, []string{"s2", "s3"}},
		{"role user", map[string]string{"role": "user"}, []string{"s1", "s3"}},
		{"role tool", map[string]string{"role": "tool"}, []string{"s1"}},
		{"invalid since ignored", map[string]string{"since": "nonsense"}, []string{"s1", "s2", "s3"}},
	}
	for _, tc := range whereCases {
		got := evalWhere(scanHits(t, sessions, "needle", "all"), sessions, tc.args, t0)
		var ids []string
		for _, h := range got {
			ids = append(ids, h.SessionID)
		}
		slices.Sort(ids)
		if !slices.Equal(ids, tc.want) {
			t.Fatalf("where %s = %v, want %v", tc.name, ids, tc.want)
		}
	}
	toolHit := evalWhere(scanHits(t, sessions, "needle", "all"), sessions, map[string]string{"role": "tool"}, t0)
	if len(toolHit) != 1 || len(toolHit[0].Snippets) != 1 || toolHit[0].Snippets[0].Role != "Tool" {
		t.Fatalf("role filter snippets = %+v", toolHit)
	}

	// exclude_tools strips Tool snippets; when none remain it rebuilds from non-tool turns, matching query terms.
	stripped := evalExcludeTools(scanHits(t, sessions, "needle", "all"), sessions, "")
	for _, h := range stripped {
		for _, sn := range h.Snippets {
			if sn.Role == "Tool" {
				t.Fatalf("exclude_tools kept a tool snippet: %+v", h)
			}
		}
	}
	toolOnly := &SearchHit{ID: "session:s1", SessionID: "s1", SourceKind: "session", Snippets: []EvidenceSnippet{{Role: "Tool", Text: "t"}}}
	rebuilt := evalExcludeTools([]*SearchHit{toolOnly}, sessions, "")
	if len(rebuilt) != 1 || len(rebuilt[0].Snippets) != 3 {
		t.Fatalf("rebuilt snippets = %+v", rebuilt)
	}
	if rebuilt[0].Snippets[0].Role != "User" || rebuilt[0].Snippets[2].Role != "Error" {
		t.Fatalf("rebuilt roles = %+v", rebuilt[0].Snippets)
	}
	panicOnly := evalExcludeTools([]*SearchHit{{ID: "session:s1", SessionID: "s1", SourceKind: "session", Snippets: []EvidenceSnippet{{Role: "Tool"}}}}, sessions, "panic")
	if len(panicOnly) != 1 || len(panicOnly[0].Snippets) != 1 || !strings.Contains(panicOnly[0].Snippets[0].Text, "panic") {
		t.Fatalf("term-filtered rebuild = %+v", panicOnly)
	}
	if got := evalExcludeTools([]*SearchHit{{ID: "session:gone", SessionID: "gone", SourceKind: "session", Snippets: []EvidenceSnippet{{Role: "Tool"}}}}, sessions, ""); len(got) != 0 {
		t.Fatalf("tool-only hit without session must be dropped: %+v", got)
	}
	fileHit := &SearchHit{ID: "file:p:a.go", SourceKind: "file", Snippets: []EvidenceSnippet{{Role: "Tool", Text: "keep"}}}
	if got := evalExcludeTools([]*SearchHit{fileHit}, sessions, ""); len(got) != 1 || got[0].Snippets[0].Role != "Tool" {
		t.Fatalf("file hit must pass through exclude_tools: %+v", got)
	}

	// match_regex filters snippets, keeps a hit matching title/project, adds 3.0, and ignores invalid patterns.
	before := scanHits(t, sessions, "needle", "all")
	same := evalMatchRegex(before, "(")
	if len(same) != len(before) {
		t.Fatalf("invalid regex changed hits: %d vs %d", len(same), len(before))
	}
	matched := evalMatchRegex(scanHits(t, sessions, "needle", "all"), "reply")
	if len(matched) != 1 || matched[0].SessionID != "s1" || len(matched[0].Snippets) != 1 || matched[0].Snippets[0].Text != "needle reply" {
		t.Fatalf("regex snippet filter = %+v", matched)
	}
	titleMatched := evalMatchRegex(scanHits(t, sessions, "needle", "all"), "third title")
	if len(titleMatched) != 1 || titleMatched[0].SessionID != "s3" || len(titleMatched[0].Snippets) == 0 {
		t.Fatalf("regex title filter = %+v", titleMatched)
	}
	base := scanHits(t, sessions, "needle", "all")[0].Score
	if got := evalMatchRegex(scanHits(t, sessions, "needle", "all"), "reply")[0].Score; got != base+3.0 {
		t.Fatalf("regex score bonus = %v, want %v", got, base+3.0)
	}

	// dedup by title, file and session.
	dupTitle := []*SearchHit{{ID: "a", SessionID: "a", Title: " Same "}, {ID: "b", SessionID: "b", Title: "same"}, {ID: "c", SessionID: "c", Title: "other"}}
	if got := evalDedup(dupTitle, "title"); len(got) != 2 || got[0].ID != "a" || got[1].ID != "c" {
		t.Fatalf("dedup title = %+v", got)
	}
	dupFile := []*SearchHit{{ID: "a", SessionID: "a", Files: []string{"A.go"}}, {ID: "b", SessionID: "b", Files: []string{"a.go"}}, {ID: "c", SessionID: "c"}}
	if got := evalDedup(dupFile, "file"); len(got) != 2 || got[0].ID != "a" || got[1].ID != "c" {
		// The first two share a path case-insensitively; the third has no files so it keys by its ID.
		t.Fatalf("dedup file = %+v", got)
	}
	dupFile2 := []*SearchHit{{ID: "a", SessionID: "a", Files: []string{"A.go"}}, {ID: "b", SessionID: "b", Files: []string{"a.go"}}}
	if got := evalDedup(dupFile2, "file"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("dedup file = %+v", got)
	}
	dupSession := []*SearchHit{{ID: "x", SessionID: "same"}, {ID: "y", SessionID: "same"}, {ID: "z"}, {ID: "z"}, {ID: ""}}
	if got := evalDedup(dupSession, ""); len(got) != 3 {
		t.Fatalf("dedup session = %+v", got)
	}
}

func TestOperatorBoundariesCorrelateGroupRankAndScan(t *testing.T) {
	sessions := operatorSessions()
	hits := scanHits(t, sessions, "needle", "all")

	// correlate by file matches the shared base name and caps references.
	links := evalCorrelate(hits, sessions, "file")
	if links == 0 || hits[0].Correlated == nil {
		t.Fatal("correlate by file found no shared file between s1 and s2")
	}
	var foundShared bool
	for _, h := range hits {
		for _, ref := range h.Correlated {
			if ref.SharedKey == "pkg/shared/config.go" && ref.Kind == "session" {
				foundShared = true
			}
			if ref.Kind == "session" && ref.ID == "session:"+h.SessionID {
				t.Fatalf("hit correlated with itself: %+v", h)
			}
		}
		if len(h.Correlated) > 5 {
			t.Fatalf("correlated refs exceed the cap: %d", len(h.Correlated))
		}
	}
	if !foundShared {
		t.Fatal("shared file reference missing")
	}

	// Many sessions sharing a file are capped at 4 session references.
	var many []*SessionRecord
	for i := 0; i < 8; i++ {
		many = append(many, &SessionRecord{
			SessionID: "m" + string(rune('a'+i)), Project: "p", Title: "t", Files: []string{"pkg/shared/config.go"},
			UpdatedAt: t0, Turns: []SessionTurn{{Line: 1, Role: "user", Text: "needle"}},
		})
	}
	corr := evalCorrelate([]*SearchHit{{ID: "session:ma", SessionID: "ma", SourceKind: "session", Files: []string{"pkg/shared/config.go"}}}, many, "file")
	if corr != 4 {
		t.Fatalf("correlate cap links = %d, want 4", corr)
	}

	// Project and branch correlation only link non-empty values.
	proj := evalCorrelate([]*SearchHit{{ID: "session:s1", SessionID: "s1", SourceKind: "session", Project: "alpha"}}, sessions, "project")
	if proj != 1 {
		t.Fatalf("project correlate links = %d, want 1 (s3)", proj)
	}
	emptyProj := evalCorrelate([]*SearchHit{{ID: "session:s1", SessionID: "s1", SourceKind: "session"}}, sessions, "project")
	if emptyProj != 0 {
		t.Fatalf("empty project correlated %d links", emptyProj)
	}
	branch := evalCorrelate([]*SearchHit{{ID: "session:s1", SessionID: "s1", SourceKind: "session", Branch: "main"}}, sessions, "branch")
	if branch != 1 {
		t.Fatalf("branch correlate links = %d, want 1 (s3)", branch)
	}

	// Cross-hit correlation (session and file hit sharing a file) is capped at 5 total references.
	crossHits := []*SearchHit{
		{ID: "session:ma", SessionID: "ma", SourceKind: "session", Files: []string{"pkg/shared/config.go"}},
		{ID: "file:p:pkg/shared/config.go", SourceKind: "file", Title: "config.go", Files: []string{"pkg/shared/config.go"}},
	}
	// Add enough sessions to reach the 4-reference session cap first.
	for i := 1; i < 6; i++ {
		many = append(many, &SessionRecord{SessionID: "z" + string(rune('a'+i)), Project: "p", Title: "t", Files: []string{"pkg/shared/config.go"}, UpdatedAt: t0, Turns: []SessionTurn{{Line: 1, Role: "user", Text: "x"}}})
	}
	crossHits[0].Correlated = nil
	links = evalCorrelate(crossHits, many, "file")
	if len(crossHits[0].Correlated) != 5 || len(crossHits[1].Correlated) != 4 || links != 9 {
		t.Fatalf("cross-hit correlation refs: hit0=%d hit1=%d links=%d", len(crossHits[0].Correlated), len(crossHits[1].Correlated), links)
	}

	// group_by covers every field and falls back to project for unknown fields.
	ghits := []*SearchHit{
		{Title: strings.Repeat("长", 60), Project: "alpha", Harness: "claude-code", Model: "m1", ErrorCount: 1, ErrorKind: "panic", Machine: "m-1", MachineName: "Laptop", Snippets: []EvidenceSnippet{{Role: "User"}}},
		{Title: "b", Project: "alpha", Harness: "claude-code", ErrorCount: 0, Machine: "m-1", MachineName: "Laptop", Snippets: []EvidenceSnippet{{Role: "Assistant"}}},
		{Title: "c", Project: "beta", Harness: "codex"},
	}
	if groups := evalGroupBy(ghits, "harness"); len(groups) != 2 || groups[0].Key != "claude-code" || groups[0].Count != 2 || groups[1].Key != "codex" {
		t.Fatalf("group_by harness = %+v", groups)
	}
	if groups := evalGroupBy(ghits, "model"); len(groups) != 2 || groups[0].Key != "unknown" {
		t.Fatalf("group_by model = %+v", groups)
	}
	if groups := evalGroupBy(ghits, "error_kind"); len(groups) != 2 || groups[0].Key != "no_error" || groups[0].Count != 2 {
		t.Fatalf("group_by error_kind = %+v", groups)
	}
	if groups := evalGroupBy(ghits, "machine"); len(groups) != 2 || groups[0].Key != "Laptop" || groups[0].Count != 2 {
		t.Fatalf("group_by machine = %+v", groups)
	}
	if groups := evalGroupBy(ghits, "role"); len(groups) != 3 || !slices.ContainsFunc(groups, func(g GroupSummary) bool { return g.Key == "Conversation" && g.Count == 1 }) {
		t.Fatalf("group_by role = %+v", groups)
	}
	projGroups := evalGroupBy(ghits, "unknown-field")
	if len(projGroups) != 2 || projGroups[0].Field != "project" || projGroups[0].Key != "alpha" || projGroups[0].Count != 2 {
		t.Fatalf("group_by unknown = %+v", projGroups)
	}
	if len(projGroups[0].Samples) != 2 || len([]rune(projGroups[0].Samples[0])) > 48 {
		t.Fatalf("group samples = %+v", projGroups[0].Samples)
	}
	// Samples are capped at three.
	four := make([]*SearchHit, 4)
	for i := range four {
		four[i] = &SearchHit{Title: "t", Project: "p"}
	}
	if groups := evalGroupBy(four, "project"); len(groups[0].Samples) != 3 {
		t.Fatalf("group samples cap = %d", len(groups[0].Samples))
	}
	// An empty project falls back to workspace.
	if groups := evalGroupBy([]*SearchHit{{Title: "t"}}, "project"); len(groups) != 1 || groups[0].Key != "workspace" {
		t.Fatalf("empty project group = %+v", groups)
	}

	// rank formulas and tie ordering.
	fresh := &SearchHit{SessionID: "fresh", UpdatedAt: t0, Score: 10}
	old := &SearchHit{SessionID: "old", UpdatedAt: t0.Add(-48 * time.Hour), Score: 10}
	future := &SearchHit{SessionID: "future", UpdatedAt: t0.Add(10 * time.Hour), Score: 10}
	evalRank([]*SearchHit{fresh, old, future}, "freshness", t0)
	oldWant := (4.0/(1.0+48.0/24.0))*10.0 + 10.0*0.2
	if future.Score != 4*10+10*0.2 || fresh.Score != 4*10+10*0.2 || math.Abs(old.Score-oldWant) > 1e-9 {
		t.Fatalf("freshness scores: future=%v fresh=%v old=%v want %v", future.Score, fresh.Score, old.Score, oldWant)
	}
	errHit := &SearchHit{SessionID: "err", UpdatedAt: t0, Score: 5, ErrorCount: 2}
	evalRank([]*SearchHit{errHit}, "errors_first", t0)
	if errHit.Score != 5+10+4 {
		t.Fatalf("errors_first score = %v", errHit.Score)
	}
	rf1 := &SearchHit{SessionID: "rf1", UpdatedAt: t0, Score: 1.234}
	evalRank([]*SearchHit{rf1}, "relevance_freshness", t0)
	if want := math.Round((1.234+4)*100) / 100; rf1.Score != want {
		t.Fatalf("relevance_freshness score = %v, want %v", rf1.Score, want)
	}
	tieA := &SearchHit{SessionID: "a", UpdatedAt: t0, Score: 5}
	tieB := &SearchHit{SessionID: "b", UpdatedAt: t0.Add(time.Hour), Score: 5}
	ordered := []*SearchHit{tieA, tieB}
	evalRank(ordered, "custom", t0)
	if ordered[0].SessionID != "b" {
		t.Fatalf("tie order = %v", ordered[0].SessionID)
	}

	// parseSince accepts days, hours, dates and RFC3339, and ignores malformed input.
	for in, want := range map[string]time.Time{
		"":           {},
		"7d":         t0.Add(-7 * 24 * time.Hour),
		"2H":         t0.Add(-2 * time.Hour),
		"2026-11-01": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		"2026-13-40": {},
		"0d":         {},
		"-1d":        {},
		"0h":         {},
		"7m":         {},
		"nonsense":   {},
	} {
		if got := parseSince(in, t0); !got.Equal(want) {
			t.Fatalf("parseSince(%q) = %v, want %v", in, got, want)
		}
	}

	// Scope membership for tool, error and conversational turns.
	user := SessionTurn{Role: "user", Text: "u"}
	assistant := SessionTurn{Role: "assistant", Text: "a"}
	tool := SessionTurn{Role: "tool", Text: "t", IsTool: true}
	errTurn := SessionTurn{Role: "error", Text: "e", IsError: true}
	scopeCases := []struct {
		scope string
		turn  SessionTurn
		want  bool
	}{
		{"conversation", user, true}, {"conversation", assistant, true}, {"conversation", tool, false}, {"conversation", errTurn, false},
		{"user", user, true}, {"user", assistant, false}, {"user", tool, false},
		{"assistant", assistant, true}, {"assistant", user, false},
		{"errors", errTurn, true}, {"errors", tool, false}, {"errors", user, false},
		{"all", tool, true}, {"all", errTurn, true},
	}
	for _, tc := range scopeCases {
		if got := turnFitsScope(tc.turn, tc.scope); got != tc.want {
			t.Fatalf("turnFitsScope(%s, %s) = %v, want %v", tc.turn.Role, tc.scope, got, tc.want)
		}
	}

	// splitQueryTerms and match helpers.
	if got := splitQueryTerms(` "Alpha" scope:all alpha (beta), gamma:delta `); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("splitQueryTerms = %q", got)
	}
	if countTermMatches("anything", nil) != 1 {
		t.Fatal("empty term list must count as a match")
	}
	if countTermMatches("Alpha Beta", []string{"alpha", "gamma"}) != 1 || !matchesAnyTerm("Alpha", []string{"alpha"}) ||
		!matchesAllTerms("Alpha Beta", []string{"alpha", "beta"}) || matchesAllTerms("Alpha", []string{"alpha", "beta"}) ||
		!matchesAllTerms("anything", nil) {
		t.Fatal("term match helpers mismatch")
	}
}

func TestExecuteSessionsPinnedScopeTracesAndCancellation(t *testing.T) {
	sessions := operatorSessions()

	// A pinned project excludes other projects before any operator runs.
	pinnedProg := SearchProgram{Steps: []StepSpec{
		{Op: "scan_sessions", Args: map[string]string{"query": "needle", "scope": "all", "project_key": projectKey("alpha")}},
		{Op: "where", Args: map[string]string{"role": "user"}},
	}}
	pinned := executeSessions(nil, sessions, statsOf(sessions), pinnedProg, t0)
	if len(pinned.Hits) != 2 {
		t.Fatalf("pinned hits = %+v", pinned.Hits)
	}
	for _, h := range pinned.Hits {
		if h.Project != "alpha" {
			t.Fatalf("pinned pipeline leaked project %q", h.Project)
		}
	}

	// No group_by step still groups the hits by project.
	if len(pinned.Groups) != 1 || pinned.Groups[0].Field != "project" || pinned.Groups[0].Key != "alpha" || pinned.Groups[0].Count != 2 {
		t.Fatalf("default groups = %+v", pinned.Groups)
	}
	if len(pinned.StepTraces) != 2 || pinned.StepTraces[0].Index != 1 || pinned.StepTraces[1].Index != 2 ||
		pinned.StepTraces[0].InputCount != 2 || pinned.StepTraces[1].InputCount != len(pinned.Hits) ||
		pinned.StepTraces[0].DurationUs < 1 || pinned.StepTraces[0].OutputCount != 2 {
		t.Fatalf("step traces = %+v", pinned.StepTraces)
	}
	if pinned.ScannedSessions != len(sessions) || pinned.TotalMatches != len(pinned.Hits) || pinned.RanAt != t0.UTC() || pinned.TotalDurationMs < 1 {
		t.Fatalf("result metadata = %+v", pinned)
	}

	// Limit truncates, and an invalid n falls back to defaultLim.
	limProg := SearchProgram{Steps: []StepSpec{
		{Op: "scan_sessions", Args: map[string]string{"query": "needle", "scope": "all"}},
		{Op: "limit", Args: map[string]string{"n": "2"}},
	}}
	if res := executeSessions(nil, sessions, statsOf(sessions), limProg, t0); len(res.Hits) != 2 || res.TotalMatches != 2 {
		t.Fatalf("limit n=2 = %d hits", len(res.Hits))
	}
	badLim := SearchProgram{Steps: []StepSpec{
		{Op: "scan_sessions", Args: map[string]string{"query": "needle", "scope": "all"}},
		{Op: "limit", Args: map[string]string{"n": "0"}},
	}}
	res := executeSessions(nil, sessions, statsOf(sessions), badLim, t0)
	if len(res.Hits) != 3 || !strings.Contains(res.StepTraces[1].Note, "最多留 25 条") {
		t.Fatalf("invalid limit fallback = %+v", res.StepTraces[1])
	}

	// scan_files adds repository hits beside session hits.
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "pkg", "needle.go"), "package pkg\n// needle here\n")
	both := SearchProgram{Steps: []StepSpec{
		{Op: "scan_sessions", Args: map[string]string{"query": "needle", "scope": "all"}},
		{Op: "scan_files", Args: map[string]string{"pattern": "needle"}},
	}}
	res = executeSessions(&State{RepoDirs: []string{repo}}, sessions, statsOf(sessions), both, t0)
	if res.ScannedFiles != 1 || len(res.Hits) != 4 {
		t.Fatalf("session + file hits: scanned=%d hits=%d", res.ScannedFiles, len(res.Hits))
	}
	var fileHits int
	for _, h := range res.Hits {
		if h.SourceKind == "file" {
			fileHits++
		}
	}
	if fileHits != 1 {
		t.Fatalf("file hits = %d", fileHits)
	}

	// A canceled context stops the pipeline before any step runs.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	canceled := executeSessionsContext(ctx, &State{RepoDirs: []string{repo}}, sessions, statsOf(sessions), both, t0)
	if len(canceled.StepTraces) != 0 || len(canceled.Hits) != 0 || canceled.TotalMatches != 0 || canceled.ScannedFiles != 0 {
		t.Fatalf("canceled pipeline = %+v", canceled)
	}
	if canceled.TotalDurationMs < 1 || canceled.RanAt != t0.UTC() {
		t.Fatalf("canceled pipeline metadata = %+v", canceled)
	}

	// A step with no hits leaves groups empty.
	empty := executeSessions(nil, sessions, statsOf(sessions), scanProg(map[string]string{"query": "no-such-term-xyz"}), t0)
	if len(empty.Hits) != 0 || len(empty.Groups) != 0 || empty.TotalMatches != 0 {
		t.Fatalf("empty result = %+v", empty)
	}

	// A malformed scan_sessions step still records a trace and does not panic.
	odd := executeSessions(nil, sessions, statsOf(sessions), SearchProgram{Steps: []StepSpec{
		{Op: "scan_sessions", Args: map[string]string{"query": "needle", "scope": "not-a-scope"}},
	}}, t0)
	if len(odd.StepTraces) != 1 {
		t.Fatalf("odd scope trace = %+v", odd.StepTraces)
	}

	// An invalid regex in match_regex is ignored at runtime and keeps the working set.
	badRegex := SearchProgram{Steps: []StepSpec{
		{Op: "scan_sessions", Args: map[string]string{"query": "needle", "scope": "all"}},
		{Op: "match_regex", Args: map[string]string{"pattern": "("}},
	}}
	if res := executeSessions(nil, sessions, statsOf(sessions), badRegex, t0); len(res.Hits) != 3 {
		t.Fatalf("invalid runtime regex dropped hits: %d", len(res.Hits))
	}

}
