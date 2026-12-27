package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// sqlGuardTestRoot locates the repository root from the package working
// directory. It mirrors the production guard's os.Getwd-based lookup and
// stays correct under -trimpath.
func sqlGuardTestRoot(t *testing.T) string {
	t.Helper()
	return sqlGuardFindRepoRoot(t)
}

// TestExtensionsNoNewSQLInjection scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_SQLGUARD_BASELINE=1 to
// regenerate tools/httpguard/sql_injection_baseline.json; the regeneration
// never raises an existing count.
func TestExtensionsNoNewSQLInjection(t *testing.T) {
	repoRoot := sqlGuardTestRoot(t)
	findings, checked, err := sqlGuardScanExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("sqlGuardScanExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no non-test Go files under extensions/ were checked")
	}

	baselinePath := filepath.Join(repoRoot, sqlGuardBaselinePath)

	var baseline Baseline
	if os.Getenv("UPDATE_SQLGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)

		// Refuse to raise counts above the baseline currently on disk.
		if prev, err := LoadBaseline(baselinePath); err == nil {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
		}

		// Also refuse to raise relative to the base branch baseline.
		if prev, ok := sqlGuardLoadBaselineAtBase(t, repoRoot); ok {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d) vs base", file, prev.Files[file], got)
				}
			}
		}

		baseline = Baseline{Description: sqlGuardBaselineDescription, Files: actual}
		if raw, err := json.MarshalIndent(baseline, "", "  "); err != nil {
			t.Fatal(err)
		} else if err := os.WriteFile(baselinePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s with %d finding(s) across %d file(s)", sqlGuardBaselineFilename, len(findings), len(actual))
		return
	}

	baseline, err = LoadBaseline(baselinePath)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}

	t.Logf("checked %d non-test Go files under extensions/: %d dynamic SQL finding(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// The baseline file itself is held to the shrink-only delta versus base.
	if prev, ok := sqlGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := sqlGuardEvaluateBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Log(notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

// sqlGuardLoadBaselineAtBase reads the baseline at a base ref. CI_BASE_SHA and
// BASE_REF take precedence; upstream/main and origin/main are local fallbacks.
// A missing file means this is the introducing PR.
func sqlGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	var refs []string
	if sha := strings.TrimSpace(os.Getenv("CI_BASE_SHA")); sha != "" {
		refs = append(refs, sha)
	}
	if ref := strings.TrimSpace(os.Getenv("BASE_REF")); ref != "" {
		refs = append(refs, ref)
	}
	refs = append(refs, "upstream/main", "origin/main")

	for _, ref := range refs {
		out, err := exec.Command("git", "-C", repoRoot, "show", ref+":"+sqlGuardBaselinePath).Output()
		if err != nil {
			continue
		}
		var b Baseline
		if err := json.Unmarshal(out, &b); err != nil {
			t.Fatalf("parse base baseline at %s: %v", ref, err)
		}
		if b.Files == nil {
			b.Files = map[string]int{}
		}
		return b, true
	}
	return Baseline{}, false
}

func sqlGuardScanSrc(t *testing.T, src string) []Finding {
	t.Helper()
	findings, err := sqlGuardScanFile("extensions/p/x.go", []byte(src))
	if err != nil {
		t.Fatalf("sqlGuardScanFile: %v\nsrc:\n%s", err, src)
	}
	return findings
}

func sqlGuardFindingLines(findings []Finding) []int {
	lines := make([]int, 0, len(findings))
	for _, f := range findings {
		lines = append(lines, f.Line)
	}
	return lines
}

// TestSQLGuardStaticQueriesAreSafe locks in the expressions that must be
// treated as compile-time static SQL.
func TestSQLGuardStaticQueriesAreSafe(t *testing.T) {
	cases := map[string]string{
		"double quoted literal": `package p
import "database/sql"
func f(db *sql.DB) { db.Query("SELECT 1") }`,
		"raw literal with placeholder": `package p
import "database/sql"
func f(db *sql.DB, id string) { db.Exec(` + "`UPDATE t SET a=? WHERE id=?`" + `, id) }`,
		"same file const": `package p
import "database/sql"
const q = "SELECT ?"
func f(db *sql.DB) { db.Query(q, 1) }`,
		"static plus concat": `package p
import "database/sql"
const c = "SELECT "
func f(db *sql.DB) { db.Query(c + "x FROM t") }`,
		"static plus-equals concat": `package p
import "database/sql"
func f(db *sql.DB) {
	q := "SELECT "
	q += "1"
	db.Query(q)
}`,
		"strings.Repeat placeholders": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, n int) {
	q := "SELECT * FROM t WHERE id IN (?" + strings.Repeat(",?", n-1) + ")"
	db.Query(q)
}`,
		"strings.Join literal slice": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	in := strings.Join([]string{"?", "?"}, ",")
	db.Query("SELECT * FROM t WHERE id IN (" + in + ")")
}`,
		"strings.Join loop-filled placeholders": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, keys []string) {
	ph := make([]string, len(keys))
	for i := range keys {
		ph[i] = "?"
	}
	in := strings.Join(ph, ",")
	db.Query("SELECT * FROM t WHERE id IN (" + in + ")")
}`,
		"TrimSpace on literal": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) { db.Query(strings.TrimSpace("SELECT 1")) }`,
		"fmt.Sprintf with static args": `package p
import (
	"database/sql"
	"fmt"
)
func f(db *sql.DB) { db.Query(fmt.Sprintf("SELECT %s", "a")) }`,
		"static value across branches": `package p
import "database/sql"
func f(db *sql.DB, mode bool) {
	var q string
	if mode {
		q = "SELECT 1"
	} else {
		q = "SELECT 2"
	}
	db.Query(q)
}`,
		"range over literal slice": `package p
import "database/sql"
func f(db *sql.DB) {
	for _, stmt := range []string{"DELETE FROM a", "DELETE FROM b"} {
		db.Exec(stmt)
	}
}`,
		"multi assignment swap keeps static": `package p
import "database/sql"
func f(db *sql.DB) {
	a := "SELECT 1"
	b := "SELECT 2"
	a, b = b, a
	db.Query(a)
}`,
		"static query on inferred sql.Open receiver": `package p
import "database/sql"
func f() {
	db, err := sql.Open("sqlite", ":memory:")
	_ = err
	db.Query("SELECT 1")
}`,
		"prepare context static": `package p
import (
	"context"
	"database/sql"
)
func f(db *sql.DB, ctx context.Context) { db.PrepareContext(ctx, "SELECT 1") }`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %d at lines %v: %+v",
					len(findings), sqlGuardFindingLines(findings), findings)
			}
		})
	}
}

// TestSQLGuardDynamicQueriesAreReported covers every fail-closed dataflow
// case the gate must catch.
func TestSQLGuardDynamicQueriesAreReported(t *testing.T) {
	cases := map[string]string{
		"fmt.Sprintf dynamic variable": `package p
import (
	"database/sql"
	"fmt"
)
func f(db *sql.DB, col string) { db.Query(fmt.Sprintf("SELECT %s FROM t", col)) }`,
		"dynamic plus concat": `package p
import "database/sql"
func f(db *sql.DB, col string) { db.Query("SELECT " + col + " FROM t") }`,
		"dynamic plus-equals concat": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT "
	q += col
	db.Query(q)
}`,
		"builder dynamic write": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	var b strings.Builder
	b.WriteString("SELECT ")
	b.WriteString(col)
	db.Query(b.String())
}`,
		"builder unknown input": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	var b strings.Builder
	b.WriteString("SELECT ")
	b.WriteString(strings.ToLower(col))
	db.Query(b.String())
}`,
		"branch with dynamic path": `package p
import "database/sql"
func f(db *sql.DB, col string, mode bool) {
	q := "SELECT 1"
	if mode {
		q = "SELECT " + col
	}
	db.Query(q)
}`,
		"same-block define reassign invalidates": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	q, n := "SELECT " + col, 1
	_ = n
	db.Query(q)
}`,
		"closure writes outer query": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	g := func() { q = "SELECT " + col }
	_ = g
	db.Query(q)
}`,
		"TrimSpace of dynamic input": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) { db.Query(strings.TrimSpace(col)) }`,
		"context method checks argument 1": `package p
import (
	"context"
	"database/sql"
)
func f(db *sql.DB, ctx context.Context, col string) { db.QueryContext(ctx, "SELECT " + col) }`,
		"query row non-context checks argument 0": `package p
import "database/sql"
func f(db *sql.DB, col string) { db.QueryRow("SELECT " + col) }`,
		"exec on tx": `package p
import "database/sql"
func f(tx *sql.Tx, col string) { tx.Exec("DELETE FROM t WHERE " + col) }`,
		"range over dynamic slice": `package p
import "database/sql"
func f(db *sql.DB, cols []string) {
	for _, c := range cols {
		db.Query("SELECT " + c)
	}
}`,
		"multi assignment dynamic rhs": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	a := "SELECT 1"
	a, n := "SELECT " + col, 1
	_ = n
	db.Query(a)
}`,
		"unknown helper result is opaque": `package p
import "database/sql"
func buildCond(cols []string) string { return "" }
func f(db *sql.DB, cols []string) {
	cond := buildCond(cols)
	db.Query("SELECT * FROM t WHERE " + cond)
}`,
		"loop appended where fragment is still dynamic element": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	var where []string
	where = append(where, "x = ?")
	where = append(where, col)
	db.Query("SELECT * FROM t WHERE " + strings.Join(where, " AND "))
}`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			findings := sqlGuardScanSrc(t, src)
			if len(findings) == 0 {
				t.Fatalf("expected a dynamic SQL finding, got none")
			}
			for _, f := range findings {
				if f.Kind != sqlGuardKindDynamicQuery {
					t.Fatalf("unexpected kind %q", f.Kind)
				}
			}
		})
	}
}

// TestSQLGuardReceiverPrecision ensures same-named non-SQL methods and
// os/exec are never treated as SQL execution.
func TestSQLGuardReceiverPrecision(t *testing.T) {
	cases := map[string]string{
		"url values Query": `package p
import "net/url"
func f(u url.Values, col string) { _ = u.Query().Get(col) }`,
		"custom struct Query": `package p
type Store struct{ col string }
func (s *Store) Query(q string) string { return q }
func f(s *Store, col string) { s.Query("SELECT " + col) }`,
		"custom helper Prepare": `package p
type Imports struct{}
func (i *Imports) Prepare(h, d, today string) error { return nil }
func f(i *Imports, h, d, today string) { i.Prepare(h, d, today) }`,
		"os exec command": `package p
import (
	"context"
	"os/exec"
)
func f(ctx context.Context, col string) { exec.CommandContext(ctx, "sh", "-c", col).Run() }`,
		"http client Query-shaped call": `package p
import "net/http"
func f(c *http.Client, col string) { c.Get("https://example.com/q?" + col) }`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings for non-SQL receiver, got %+v", findings)
			}
		})
	}
}

// TestSQLGuardDeclPositionPreventsLaterShadow checks that a later local
// declaration does not shadow an earlier use of the outer static variable.
func TestSQLGuardDeclPositionPreventsLaterShadow(t *testing.T) {
	src := `package p
import "database/sql"
func f(db *sql.DB) {
	q := "SELECT 1"
	{
		db.Query(q)
		q := "SELECT 2"
		_ = q
	}
}
`
	if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
		t.Fatalf("earlier use must resolve to outer static const, got %+v", findings)
	}
}

// TestSQLGuardPackageWideStructField resolves s.db across files of the same
// package, mirroring extensions/<id>/internal/wa.
func TestSQLGuardPackageWideStructField(t *testing.T) {
	dir := t.TempDir()
	ext := filepath.Join(dir, "extensions", "pkg")
	if err := os.MkdirAll(ext, 0o755); err != nil {
		t.Fatal(err)
	}
	a := `package pkg
import "database/sql"
type Store struct{ db *sql.DB }
`
	b := `package pkg
import "database/sql"
func (s *Store) bad(col string) { s.db.Query("SELECT " + col) }
func (s *Store) good() { s.db.Query("SELECT 1") }
`
	if err := os.WriteFile(filepath.Join(ext, "a.go"), []byte(a), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "b.go"), []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, checked, err := sqlGuardScanExtensionsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 {
		t.Fatalf("checked = %d, want 2", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("want exactly one dynamic finding, got %+v", findings)
	}
}

// TestSQLGuardEvaluateBaseline covers over-limit problems and stale notices.
func TestSQLGuardEvaluateBaseline(t *testing.T) {
	findings := []Finding{
		{File: "extensions/a/x.go", Line: 1, Kind: sqlGuardKindDynamicQuery},
		{File: "extensions/a/x.go", Line: 2, Kind: sqlGuardKindDynamicQuery},
	}
	problems, notices := sqlGuardEvaluateBaseline(findings, map[string]int{
		"extensions/a/x.go": 1,
		"extensions/b/y.go": 3,
	})
	if len(problems) != 1 || !strings.Contains(problems[0], "extensions/a/x.go") {
		t.Fatalf("want one over-limit problem, got %v", problems)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "extensions/b/y.go") {
		t.Fatalf("want one stale notice for b/y.go, got %v", notices)
	}

	// Within limit and no stale entries: no output.
	problems, notices = sqlGuardEvaluateBaseline(findings, map[string]int{
		"extensions/a/x.go": 2,
	})
	if len(problems) != 0 || len(notices) != 0 {
		t.Fatalf("expected clean evaluation, got problems=%v notices=%v", problems, notices)
	}
}

// TestSQLGuardBaselineDeltaDoesNotRise exercises the shared shrink-only delta.
func TestSQLGuardBaselineDeltaDoesNotRise(t *testing.T) {
	prev := map[string]int{"extensions/a/x.go": 2, "extensions/b/y.go": 1}
	next := map[string]int{"extensions/a/x.go": 1, "extensions/c/z.go": 0}
	if problems := EvaluateBaselineDelta(prev, next); len(problems) != 0 {
		t.Fatalf("lowering/removing entries must pass, got %v", problems)
	}
	raised := map[string]int{"extensions/a/x.go": 3}
	if problems := EvaluateBaselineDelta(prev, raised); len(problems) != 1 {
		t.Fatalf("rising an existing count must fail, got %v", problems)
	}
}

// TestSQLGuardScanExtensionsSkipsTestsAndTestdata ensures only non-test Go
// files outside skipped dirs are counted.
func TestSQLGuardScanExtensionsSkipsTestsAndTestdata(t *testing.T) {
	dir := t.TempDir()
	ext := filepath.Join(dir, "extensions", "pkg")
	if err := os.MkdirAll(filepath.Join(ext, "testdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	good := `package pkg
import "database/sql"
func f(db *sql.DB) { db.Query("SELECT 1") }
`
	badTest := `package pkg
import "database/sql"
func f(db *sql.DB, col string) { db.Query("SELECT "+col) }
`
	if err := os.WriteFile(filepath.Join(ext, "x.go"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "x_test.go"), []byte(badTest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "testdata", "z.go"), []byte(badTest), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, checked, err := sqlGuardScanExtensionsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 1 {
		t.Fatalf("checked = %d, want only x.go", checked)
	}
	if len(findings) != 0 {
		t.Fatalf("test/testdata files must be excluded, got %+v", findings)
	}
}

func TestSQLGuardKindConstantValue(t *testing.T) {
	if sqlGuardKindDynamicQuery != FindingKind("sql_dynamic_query") {
		t.Fatalf("unexpected kind %q", sqlGuardKindDynamicQuery)
	}
	if sqlGuardQueryArgIndex("QueryContext") != 1 || sqlGuardQueryArgIndex("Exec") != 0 {
		t.Fatal("unexpected argument index mapping")
	}
}

// TestSQLGuardReviewRoundOne locks in the fixes from the first review round:
// prepared statements, builder escape/writers, branch coverage, loop back
// edges, slice type restrictions, package globals and embedded receivers.
func TestSQLGuardReviewRoundOne(t *testing.T) {
	safe := map[string]string{
		"prepared stmt binds parameters": `package p
import "database/sql"
func f(db *sql.DB, id string) {
	stmt, _ := db.Prepare("SELECT ?")
	stmt.Query(id)
	stmt.QueryContext(nil, id)
	stmt.Exec(id)
}`,
		"explicit stmt parameter binds parameters": `package p
import "database/sql"
func f(stmt *sql.Stmt, id string) { stmt.Query(id) }`,
		"builder pointer literal static": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	b := &strings.Builder{}
	b.WriteString("SELECT 1")
	db.Query(b.String())
}`,
		"fmt.Fprintf static content": `package p
import (
	"database/sql"
	"fmt"
	"strings"
)
func f(db *sql.DB) {
	b := &strings.Builder{}
	fmt.Fprintf(b, "SELECT %s", "x")
	db.Query(b.String())
}`,
		"if else both static despite unknown baseline": `package p
import "database/sql"
func opaque() string { return "" }
func f(db *sql.DB, c bool) {
	q := opaque()
	if c {
		q = "SELECT 1"
	} else {
		q = "SELECT 2"
	}
	db.Query(q)
}`,
		"switch default covers static assignments": `package p
import "database/sql"
func opaque() string { return "" }
func f(db *sql.DB, c int) {
	q := opaque()
	switch c {
	case 1:
		q = "SELECT 1"
	default:
		q = "SELECT 2"
	}
	db.Query(q)
}`,
		"if else static where fragments": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, c bool) {
	where := []string{}
	if c {
		where = append(where, "a = ?")
	} else {
		where = append(where, "b = ?")
	}
	in := strings.Join(where, ", ")
	db.Query("SELECT * FROM t WHERE " + in)
}`,
		"if without else keeps empty baseline": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, c bool) {
	where := []string{}
	if c {
		where = append(where, "a = ?")
	}
	in := strings.Join(where, ", ")
	db.Query("SELECT * FROM t WHERE " + in)
}`,
		"integer index into static placeholder slice": `package p
import "database/sql"
func f(db *sql.DB) {
	ph := make([]string, 2)
	ph[0] = "?"
	db.Query(ph[0])
}`,
		"const forward reference": `package p
import "database/sql"
const a = b
const b = "SELECT 1"
func f(db *sql.DB) { db.Query(a) }`,
		"embedded sql db static": `package p
import "database/sql"
type Store struct{ *sql.DB }
func (s *Store) f() { s.Query("SELECT 1") }`,
		"shadowed sql package is not a constructor": `package p
func f(col string) {
	sql := struct{}{}
	db, err := sql.Open()
	_ = err
	db.Query("SELECT " + col)
}`,
	}
	for name, src := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %+v", findings)
			}
		})
	}

	dynamic := map[string]string{
		"fmt.Fprintf dynamic": `package p
import (
	"database/sql"
	"fmt"
	"strings"
)
func f(db *sql.DB, col string) {
	var b strings.Builder
	fmt.Fprintf(&b, "SELECT %s", col)
	db.Query(b.String())
}`,
		"fmt.Fprint dynamic": `package p
import (
	"database/sql"
	"fmt"
	"strings"
)
func f(db *sql.DB, col string) {
	var b strings.Builder
	fmt.Fprint(b, "SELECT ", col)
	db.Query(b.String())
}`,
		"io.WriteString dynamic": `package p
import (
	"database/sql"
	"io"
	"strings"
)
func f(db *sql.DB, col string) {
	var b strings.Builder
	io.WriteString(b, col)
	db.Query(b.String())
}`,
		"builder address escape": `package p
import (
	"database/sql"
	"strings"
)
func mutate(*strings.Builder) {}
func f(db *sql.DB) {
	var b strings.Builder
	b.WriteString("SELECT 1")
	mutate(&b)
	db.Query(b.String())
}`,
		"loop back edge use before write": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 1; i++ {
		db.Query(q)
		q = "SELECT " + col
	}
}`,
		"make []byte is not placeholder slice": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	b := make([]byte, 2)
	db.Query(strings.Join(b, ","))
}`,
		"int composite is not placeholder slice": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) { db.Query(strings.Join([]int{1, 2}, ",")) }`,
		"join with one arg does not panic": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	ph := make([]string, 1)
	db.Query(strings.Join(ph))
}`,
		"package level var string is unknown": `package p
import "database/sql"
var q = "SELECT 1"
func f(db *sql.DB) { db.Query(q) }`,
		"embedded sql db promoted dynamic": `package p
import "database/sql"
type Store struct{ *sql.DB }
func (s *Store) f(col string) { s.Query("SELECT " + col) }`,
	}
	for name, src := range dynamic {
		t.Run("dynamic/"+name, func(t *testing.T) {
			findings := sqlGuardScanSrc(t, src)
			if len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
		})
	}
}

// TestSQLGuardCrossFilePackageVar resolves a package-level SQL receiver
// declared in another file of the same package.
func TestSQLGuardCrossFilePackageVar(t *testing.T) {
	dir := t.TempDir()
	ext := filepath.Join(dir, "extensions", "pkg")
	if err := os.MkdirAll(ext, 0o755); err != nil {
		t.Fatal(err)
	}
	a := `package pkg
import "database/sql"
var DB *sql.DB
`
	b := `package pkg
func f(col string) { DB.Query("SELECT " + col) }
`
	if err := os.WriteFile(filepath.Join(ext, "a.go"), []byte(a), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "b.go"), []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, checked, err := sqlGuardScanExtensionsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 {
		t.Fatalf("checked = %d, want 2", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("want one finding for cross-file global receiver, got %+v", findings)
	}
}

// TestSQLGuardReviewRoundTwo locks in the second review-round fixes.
func TestSQLGuardReviewRoundTwo(t *testing.T) {
	safe := map[string]string{
		"pgx conn query reads sql at arg1": `package p
import (
	"context"
	"github.com/jackc/pgx/v5"
)
func f(ctx context.Context) {
	conn, _ := pgx.Connect(ctx, "dsn")
	conn.Query(ctx, "SELECT 1")
	conn.QueryRow(ctx, "SELECT 1")
	conn.Exec(ctx, "SELECT 1")
}`,
		"pgx conn prepare reads sql at arg2": `package p
import (
	"context"
	"github.com/jackc/pgx/v5"
)
func f(ctx context.Context, name string) {
	conn, _ := pgx.Connect(ctx, "dsn")
	conn.Prepare(ctx, name, "SELECT 1")
}`,
		"pgxpool query reads sql at arg1": `package p
import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
)
func f(ctx context.Context) {
	pool, _ := pgxpool.New(ctx, "dsn")
	pool.Query(ctx, "SELECT 1")
	pool.Exec(ctx, "SELECT 1")
}`,
		"database sql QueryContext still arg1": `package p
import (
	"context"
	"database/sql"
)
func f(db *sql.DB, ctx context.Context) { db.QueryContext(ctx, "SELECT 1") }`,
		"sql.OpenDB single return is a receiver": `package p
import "database/sql"
func f() {
	db := sql.OpenDB(nil)
	db.Query("SELECT 1")
}`,
		"Fprintf with pointer builder is a safe writer": `package p
import (
	"database/sql"
	"fmt"
	"strings"
)
func f(db *sql.DB) {
	b := &strings.Builder{}
	fmt.Fprintf(b, "SELECT %s", "x")
	db.Query(b.String())
}`,
		"Fprint with address builder is a safe writer": `package p
import (
	"database/sql"
	"fmt"
	"strings"
)
func f(db *sql.DB) {
	var b strings.Builder
	fmt.Fprint(&b, "SELECT 1")
	db.Query(b.String())
}`,
		"io.WriteString with address builder is a safe writer": `package p
import (
	"database/sql"
	"io"
	"strings"
)
func f(db *sql.DB) {
	var b strings.Builder
	io.WriteString(&b, "SELECT 1")
	db.Query(b.String())
}`,
		"append spread of local static slice": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	ph := []string{}
	more := []string{"?"}
	ph = append(ph, more...)
	db.Query(strings.Join(ph, ", "))
}`,
		"make and append placeholder list": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	ph := make([]string, 0)
	ph = append(ph, "?")
	db.Query(strings.Join(ph, ", "))
}`,
	}
	for name, src := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %+v", findings)
			}
		})
	}

	dynamic := map[string]string{
		"strings.Split reassignment taints placeholder slice": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	ph := []string{"?"}
	ph = strings.Split(col, ",")
	db.Query(strings.Join(ph, ", "))
}`,
		"if init taint survives implicit path": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string, c bool) {
	ph := []string{"?"}
	if ph = strings.Split(col, ","); c {
		ph = []string{"?"}
	}
	db.Query(strings.Join(ph, ", "))
}`,
		"switch init taint survives implicit path": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string, c bool) {
	ph := []string{"?"}
	switch ph = strings.Split(col, ","); c {
	case true:
		ph = []string{"?"}
	}
	db.Query(strings.Join(ph, ", "))
}`,
		"type switch init taint survives implicit path": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	ph := []string{"?"}
	var x any
	switch ph = strings.Split(col, ","); x.(type) {
	case int:
		ph = []string{"?"}
	}
	db.Query(strings.Join(ph, ", "))
}`,
		"append spread of non-local slice taints": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	more := strings.Split(col, ",")
	ph := []string{}
	ph = append(ph, more...)
	db.Query(strings.Join(ph, ", "))
}`,
		"shadowed make is not the builtin": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	make := func(n int) []string { return strings.Split(col, ",") }
	ph := make(2)
	db.Query(strings.Join(ph, ", "))
}`,
		"pgx conn dynamic query at arg1": `package p
import (
	"context"
	"github.com/jackc/pgx/v5"
)
func f(ctx context.Context, col string) {
	conn, _ := pgx.Connect(ctx, "dsn")
	conn.Query(ctx, "SELECT " + col)
}`,
		"pgx conn dynamic prepare at arg2": `package p
import (
	"context"
	"github.com/jackc/pgx/v5"
)
func f(ctx context.Context, col string) {
	conn, _ := pgx.Connect(ctx, "dsn")
	conn.Prepare(ctx, "name", "SELECT " + col)
}`,
		"pgxpool dynamic query at arg1": `package p
import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
)
func f(ctx context.Context, col string) {
	pool, _ := pgxpool.New(ctx, "dsn")
	pool.Query(ctx, "SELECT " + col)
}`,
		"sql.OpenDB dynamic query": `package p
import "database/sql"
func f(col string) {
	db := sql.OpenDB(nil)
	db.Query("SELECT " + col)
}`,
		"fmt.Sprint is not a static sprintf builder": `package p
import (
	"database/sql"
	"fmt"
)
func f(db *sql.DB) { db.Query(fmt.Sprint("SELECT 1")) }`,
		"fmt.Sprintf dynamic argument reported": `package p
import (
	"database/sql"
	"fmt"
)
func f(db *sql.DB, col string) { db.Query(fmt.Sprintf("SELECT %s", col)) }`,
		"pointer builder escapes to unknown function": `package p
import (
	"database/sql"
	"strings"
)
func mutatePtr(*strings.Builder) {}
func f(db *sql.DB) {
	b := &strings.Builder{}
	mutatePtr(b)
	db.Query(b.String())
}`,
		"Fprintf dynamic content taints pointer builder": `package p
import (
	"database/sql"
	"fmt"
	"strings"
)
func f(db *sql.DB, col string) {
	b := &strings.Builder{}
	fmt.Fprintf(b, "SELECT %s", col)
	db.Query(b.String())
}`,
	}
	for name, src := range dynamic {
		t.Run("dynamic/"+name, func(t *testing.T) {
			findings := sqlGuardScanSrc(t, src)
			if len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
		})
	}
}

// TestSQLGuardReviewRoundTwoCrossFileConsts ensures constants from every
// file in a package survive the package index merge.
func TestSQLGuardReviewRoundTwoCrossFileConsts(t *testing.T) {
	dir := t.TempDir()
	ext := filepath.Join(dir, "extensions", "pkg")
	if err := os.MkdirAll(ext, 0o755); err != nil {
		t.Fatal(err)
	}
	a := `package pkg
import "database/sql"
const queryA = "SELECT 1"
func fA(db *sql.DB) { db.Query(queryA) }
`
	b := `package pkg
import "database/sql"
const queryB = "SELECT 2"
func fB(db *sql.DB) { db.Query(queryB) }
`
	if err := os.WriteFile(filepath.Join(ext, "a.go"), []byte(a), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "b.go"), []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, checked, err := sqlGuardScanExtensionsDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if checked != 2 {
		t.Fatalf("checked = %d, want 2", checked)
	}
	if len(findings) != 0 {
		t.Fatalf("expected no findings for package constants, got %+v", findings)
	}
}

// TestSQLGuardReviewRoundThree locks in the third review-round fixes.
func TestSQLGuardReviewRoundThree(t *testing.T) {
	safe := map[string]string{
		"append ellipsis with static middle element": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	ph := []string{"?"}
	more := []string{"?"}
	ph = append(ph, "?", more...)
	db.Query(strings.Join(ph, ", "))
}`,
		"break in switch skips unreachable dynamic code": `package p
import "database/sql"
func f(db *sql.DB, col string, c int) {
	q := "SELECT 1"
	switch c {
	case 1:
		break
		q = "SELECT " + col
	}
	db.Query(q)
}`,
		"break in loop skips unreachable dynamic code": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 1; i++ {
		q = "SELECT 2"
		break
		q = "SELECT " + col
	}
	db.Query(q)
}`,
		"continue keeps every exit static": `package p
import "database/sql"
func f(db *sql.DB, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; i++ {
		if c && i == 0 {
			continue
		}
		q = "SELECT 2"
	}
	db.Query(q)
}`,
		"local slice passed to len stays static": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	ph := []string{"?"}
	_ = len(ph)
	db.Query(strings.Join(ph, ", "))
}`,
		"dot import pgx typed receiver static": `package p
import (
	"context"
	. "github.com/jackc/pgx/v5"
)
func f(ctx context.Context) {
	var conn *Conn
	conn.Query(ctx, "SELECT 1")
}`,
		"strings.Replace ignores dynamic count": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, n int) {
	db.Query(strings.Replace("SELECT 1", "1", "2", n))
}`,
		"range assignment to existing static slice value": `package p
import "database/sql"
func f(db *sql.DB) {
	parts := []string{"a", "b"}
	var q string
	for _, q = range parts {
		_ = q
	}
	db.Query(q)
}`,
		"WriteRune and WriteByte accept literals": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	b := &strings.Builder{}
	b.WriteRune('a')
	b.WriteByte('b')
	db.Query(b.String())
}`,
	}
	for name, src := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %+v", findings)
			}
		})
	}

	dynamic := map[string]string{
		"append ellipsis validates middle element": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	ph := []string{"?"}
	more := []string{"?"}
	ph = append(ph, col, more...)
	db.Query(strings.Join(ph, ", "))
}`,
		"package var static write does not leak to next function": `package p
import "database/sql"
var q string
func f1(db *sql.DB) { q = "SELECT 1" }
func f2(db *sql.DB) { db.Query(q) }`,
		"break path with dynamic assignment is reported": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for {
		q = "SELECT " + col
		break
	}
	db.Query(q)
}`,
		"switch break path with dynamic assignment reported": `package p
import "database/sql"
func f(db *sql.DB, col string, c int) {
	q := "SELECT 1"
	switch c {
	case 1:
		q = "SELECT " + col
		break
	}
	db.Query(q)
}`,
		"continue path with dynamic assignment reported": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; i++ {
		if c && i == 0 {
			continue
		}
		q = "SELECT " + col
	}
	db.Query(q)
}`,
		"local slice passed to unknown callee invalidated": `package p
import (
	"database/sql"
	"strings"
)
func mutate([]string) {}
func f(db *sql.DB) {
	ph := []string{"?"}
	mutate(ph)
	db.Query(strings.Join(ph, ", "))
}`,
		"dot import pgx bare constructor dynamic": `package p
import (
	"context"
	. "github.com/jackc/pgx/v5"
)
func f(ctx context.Context, col string) {
	conn, _ := Connect(ctx, "dsn")
	conn.Query(ctx, "SELECT " + col)
}`,
		"strings.Replace still checks replacement text": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	db.Query(strings.Replace("SELECT 1", "1", col, 1))
}`,
		"range assignment from dynamic slice is unknown": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	parts := strings.Split(col, ",")
	var q string
	for _, q = range parts {
		_ = q
	}
	db.Query(q)
}`,
		"WriteRune with variable is dynamic": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, r rune) {
	b := &strings.Builder{}
	b.WriteRune(r)
	db.Query(b.String())
}`,
	}
	for name, src := range dynamic {
		t.Run("dynamic/"+name, func(t *testing.T) {
			findings := sqlGuardScanSrc(t, src)
			if len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
		})
	}
}

// TestSQLGuardReviewRoundFour locks in the fourth review-round fixes.
func TestSQLGuardReviewRoundFour(t *testing.T) {
	safe := map[string]string{
		"loop with static baseline and static assignment stays static": `package p
import "database/sql"
func f(db *sql.DB, n int) {
	q := "SELECT 1"
	for i := 0; i < n; i++ {
		q = "SELECT 2"
	}
	db.Query(q)
}`,
		"break plus return arms skip unreachable tail": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 1; i++ {
		if c {
			break
		} else {
			return
		}
		q = "SELECT " + col
	}
	db.Query(q)
}`,
		"range assignment to slice index over static slice stays static": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	ph := []string{"?"}
	parts := []string{"a"}
	for _, ph[0] = range parts {
		_ = ph[0]
	}
	db.Query(strings.Join(ph, ", "))
}`,
	}
	for name, src := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %+v", findings)
			}
		})
	}

	dynamic := map[string]string{
		"loop break path dynamic even if tail resets static": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 1; i++ {
		if c {
			q = "SELECT " + col
			break
		}
		q = "SELECT 2"
	}
	db.Query(q)
}`,
		"loop zero iterations keeps dynamic baseline": `package p
import "database/sql"
func f(db *sql.DB, col string, n int) {
	q := col
	for i := 0; i < n; i++ {
		q = "SELECT 1"
	}
	db.Query(q)
}`,
		"loop break path taints slice even if tail resets": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string, c bool) {
	ph := []string{"?"}
	more := strings.Split(col, ",")
	for i := 0; i < 1; i++ {
		if c {
			ph = append(ph, more...)
			break
		}
		ph = append(ph, "?")
	}
	db.Query(strings.Join(ph, ", "))
}`,
		"package var assignment inside first function stays unknown": `package p
import "database/sql"
var q string
func f(db *sql.DB) {
	q = "SELECT 1"
	db.Query(q)
}`,
		"range assignment to slice index from dynamic slice taints": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	ph := []string{"?"}
	parts := strings.Split(col, ",")
	for _, ph[0] = range parts {
		_ = ph[0]
	}
	db.Query(strings.Join(ph, ", "))
}`,
		"range assignment keeps dynamic prior value": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := col
	parts := []string{"a"}
	for _, q = range parts {
		_ = q
	}
	db.Query(q)
}`,
		"address of slice passed to unknown callee taints": `package p
import (
	"database/sql"
	"strings"
)
func mutatePtr(*[]string) {}
func f(db *sql.DB) {
	ph := []string{"?"}
	mutatePtr(&ph)
	db.Query(strings.Join(ph, ", "))
}`,
		"full slice expression passed to unknown callee taints": `package p
import (
	"database/sql"
	"strings"
)
func mutate([]string) {}
func f(db *sql.DB) {
	ph := []string{"?"}
	mutate(ph[:])
	db.Query(strings.Join(ph, ", "))
}`,
		"shadowed len is not the builtin": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	len := func(s []string) int { return 0 }
	ph := []string{"?"}
	_ = len(ph)
	db.Query(strings.Join(ph, ", "))
}`,
	}
	for name, src := range dynamic {
		t.Run("dynamic/"+name, func(t *testing.T) {
			findings := sqlGuardScanSrc(t, src)
			if len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
		})
	}
}

// TestSQLGuardReviewRoundFive locks in the fifth review-round fixes.
func TestSQLGuardReviewRoundFive(t *testing.T) {
	safe := map[string]string{
		"loop post with static assignment stays static": `package p
import "database/sql"
func f(db *sql.DB) {
	q := "SELECT 1"
	for i := 0; i < 2; q = "SELECT 2" {
		db.Query(q)
	}
}`,
		"continue plus break with static post stays static": `package p
import "database/sql"
func f(db *sql.DB, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; q = "SELECT 2" {
		if c {
			continue
		}
		break
	}
	db.Query(q)
}`,
	}
	for name, src := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %+v", findings)
			}
		})
	}

	dynamic := map[string]string{
		"loop post assignment is pre-tainted for back edge": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		db.Query(q)
	}
}`,
		"continue path still runs dynamic post statement": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		if c {
			continue
		}
		break
	}
	db.Query(q)
}`,
		"break and continue arms still run dynamic post": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		if c {
			break
		} else {
			continue
		}
	}
	db.Query(q)
}`,
		"range key index target taints slice": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB) {
	ph := []string{"?"}
	for ph[0], _ = range []string{"a"} {
		_ = ph[0]
	}
	db.Query(strings.Join(ph, ", "))
}`,
		"nested range assign is pre-tainted across outer iterations": `package p
import (
	"database/sql"
	"strings"
)
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	parts := strings.Split(col, ",")
	for i := 0; i < 2; i++ {
		db.Query(q)
		for _, q = range parts {
			_ = q
		}
	}
}`,
		"goto does not skip conservative pre-taint of later write": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 2; i++ {
		db.Query(q)
		goto done
		q = "SELECT " + col
	done:
		_ = i
	}
}`,
		"fallthrough does not skip conservative pre-taint": `package p
import "database/sql"
func f(db *sql.DB, col string, c int) {
	q := "SELECT 1"
	switch c {
	case 1:
		q = "SELECT 2"
		fallthrough
	case 2:
		q = "SELECT " + col
	}
	db.Query(q)
}`,
	}
	for name, src := range dynamic {
		t.Run("dynamic/"+name, func(t *testing.T) {
			findings := sqlGuardScanSrc(t, src)
			if len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
		})
	}
}

// TestSQLGuardReviewRoundSix locks in the sixth review-round fixes around
// whether a for-loop Post statement can execute.
func TestSQLGuardReviewRoundSix(t *testing.T) {
	safe := map[string]string{
		"pure break skips dynamic post": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		break
	}
	db.Query(q)
}`,
		"break plus return arms skip dynamic post": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		if c {
			break
		} else {
			return
		}
	}
	db.Query(q)
}`,
		"pure return skips dynamic post": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		return
	}
	db.Query(q)
}`,
		"inner continue does not leak to outer post": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		for j := 0; j < 1; j++ {
			if c {
				continue
			}
		}
		break
	}
	db.Query(q)
}`,
		"dead write after inner break is skipped": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		for j := 0; j < 2; j++ {
			break
			q = col
		}
		break
	}
	db.Query(q)
}`,
		"dead labeled continue after inner break does not leak": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
loop:
	for i := 0; i < 2; q = col {
		for j := 0; j < 2; j++ {
			break
			continue loop
		}
		break
	}
	db.Query(q)
}`,
	}
	for name, src := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %+v", findings)
			}
		})
	}

	dynamic := map[string]string{
		"labeled continue reaches outer dynamic post": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
loop:
	for i := 0; i < 2; q = col {
		if c {
			continue loop
		}
		break
	}
	db.Query(q)
}`,
	}
	for name, src := range dynamic {
		t.Run("dynamic/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
		})
	}
}

// TestSQLGuardReviewRoundSeven covers goto reachability and nested loop Post
// gating flagged after the previous follow-up merged.
func TestSQLGuardReviewRoundSeven(t *testing.T) {
	safe := map[string]string{
		"inner for post skipped when inner body breaks": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 2; i++ {
		for j := 0; j < 2; q = col {
			break
		}
	}
	db.Query(q)
}`,
	}
	for name, src := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %+v", findings)
			}
		})
	}

	dynamic := map[string]string{
		"goto to labeled continue reaches dynamic post": `package p
import "database/sql"
func f(db *sql.DB, col string) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
		goto next
		return
	next:
		continue
	}
	db.Query(q)
}`,
	}
	for name, src := range dynamic {
		t.Run("dynamic/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
		})
	}
}

// TestSQLGuardReviewRoundEight locks in label-precise continue matching for
// nested loops: a labeled continue only reaches the loop carrying that label,
// and the label is consumed there instead of leaking to enclosing loops.
func TestSQLGuardReviewRoundEight(t *testing.T) {
	safe := map[string]string{
		"continue inner does not reach outer dead post": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
	inner:
		for j := 0; j < 2; j++ {
			if c {
				continue inner
			}
			break
		}
		break
	}
	db.Query(q)
}`,
		"continue outer does not reach inner dead post": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
outer:
		for i := 0; i < 2; i++ {
		inner:
			for j := 0; j < 2; q = col {
				if c {
					continue outer
				}
				break
			}
		}
		db.Query(q)
}`,
		"continue inner over range stays local": `package p
import "database/sql"
func f(db *sql.DB, col string, items []string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; q = col {
	inner:
		for _, j := range items {
			if c {
				continue inner
			}
			break
		}
		break
	}
	db.Query(q)
}`,
	}
	for name, src := range safe {
		t.Run("safe/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) != 0 {
				t.Fatalf("expected no findings, got %+v", findings)
			}
		})
	}

	dynamic := map[string]string{
		"continue inner reaches inner post and outer next query": `package p
import "database/sql"
func f(db *sql.DB, col string, c bool) {
	q := "SELECT 1"
	for i := 0; i < 2; i++ {
		db.Query(q)
	inner:
		for j := 0; j < 2; q = col {
			if c {
				continue inner
			}
			break
		}
	}
}`,
	}
	for name, src := range dynamic {
		t.Run("dynamic/"+name, func(t *testing.T) {
			if findings := sqlGuardScanSrc(t, src); len(findings) == 0 {
				t.Fatalf("expected a finding, got none")
			}
		})
	}
}
