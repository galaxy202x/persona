package httpguard

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// dbCloseGuardTestRoot is the repository root as seen from tools/httpguard.
func dbCloseGuardTestRoot() string {
	return filepath.Join("..", "..")
}

func dbCloseGuardScan(t *testing.T, src string) []DBCloseGuardFinding {
	t.Helper()
	findings, err := ScanDBCloseGuardFile("extensions/example/client.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanDBCloseGuardFile: %v", err)
	}
	return findings
}

func dbCloseGuardAssertNoFinding(t *testing.T, name, src string) {
	t.Helper()
	findings := dbCloseGuardScan(t, src)
	if len(findings) != 0 {
		t.Fatalf("%s: expected no findings, got %d: %+v", name, len(findings), findings)
	}
}

func dbCloseGuardAssertCount(t *testing.T, name, src string, want int, wantKind DBCloseGuardFindingKind) []DBCloseGuardFinding {
	t.Helper()
	findings := dbCloseGuardScan(t, src)
	if len(findings) != want {
		t.Fatalf("%s: expected %d finding(s), got %d: %+v", name, want, len(findings), findings)
	}
	if wantKind != "" {
		for _, f := range findings {
			if f.Kind != wantKind {
				t.Fatalf("%s: expected kind %q, got %q (%s)", name, wantKind, f.Kind, f.Detail)
			}
		}
	}
	return findings
}

const dbCloseGuardPreamble = `package example

import (
	"context"
	"database/sql"
)

`

func dbCloseGuardRowsFunc(body string) string {
	return dbCloseGuardPreamble + `func f(db *sql.DB) error {
	rows, err := db.Query("SELECT 1")
	if err != nil {
		return err
	}
` + body + `
	return nil
}
`
}

func TestDBCloseGuardRowsPlainLeak(t *testing.T) {
	f := dbCloseGuardAssertCount(t, "rows never closed",
		dbCloseGuardRowsFunc(`_ = rows`), 1, DBCloseGuardKindRowsLeak)[0]
	if f.Line == 0 {
		t.Fatal("finding must carry the producer line")
	}
}

func TestDBCloseGuardRowsDeferCloseClean(t *testing.T) {
	dbCloseGuardAssertNoFinding(t, "defer close",
		dbCloseGuardRowsFunc(`defer rows.Close()`))
}

func TestDBCloseGuardRowsManualCloseClean(t *testing.T) {
	dbCloseGuardAssertNoFinding(t, "manual close on normal path",
		dbCloseGuardRowsFunc(`for rows.Next() {}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}`))
}

func TestDBCloseGuardRowsInvertedErrorGuardClean(t *testing.T) {
	// Real-world shape: close only on the success branch of `if err == nil`.
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	rows, err := db.Query("SELECT 1")
	if err == nil {
		for rows.Next() {}
		rows.Close()
	}
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "close inside err == nil branch", src)
}

func TestDBCloseGuardRowsInvertedGuardWithElseClean(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	rows, err := db.Query("SELECT 1")
	if err == nil {
		rows.Close()
	} else {
		return err
	}
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "err == nil with else return", src)
}

func TestDBCloseGuardRowsEarlyReturnWithoutClose(t *testing.T) {
	src := dbCloseGuardRowsFunc(`if missing {
		return nil
	}
	rows.Close()`)
	findings := dbCloseGuardAssertCount(t, "early return before close", src, 1, DBCloseGuardKindRowsLeak)
	if !strings.Contains(findings[0].Detail, "return path") {
		t.Fatalf("expected return-path detail, got %q", findings[0].Detail)
	}
}

func TestDBCloseGuardRowsDeferredInLoop(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	for i := 0; i < 3; i++ {
		rows, err := db.Query("SELECT 1")
		if err != nil {
			return err
		}
		defer rows.Close()
		_ = rows
	}
	return nil
}
`
	findings := dbCloseGuardAssertCount(t, "defer in loop", src, 1, DBCloseGuardKindLoopDefer)
	if !strings.Contains(findings[0].Detail, "loop") {
		t.Fatalf("expected loop detail, got %q", findings[0].Detail)
	}
}

func TestDBCloseGuardRowsExplicitCloseInLoopClean(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	for {
		rows, err := db.Query("SELECT 1")
		if err != nil {
			return err
		}
		for rows.Next() {}
		rows.Close()
	}
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "explicit close each iteration", src)
}

func TestDBCloseGuardRowsReturnTransfer(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) (*sql.Rows, error) {
	rows, err := db.Query("SELECT 1")
	if err != nil {
		return nil, err
	}
	return rows, nil
}
`
	dbCloseGuardAssertNoFinding(t, "return rows transfers ownership", src)
}

func TestDBCloseGuardStmtFieldTransfer(t *testing.T) {
	src := dbCloseGuardPreamble + `type Store struct {
	stmt *sql.Stmt
}

func (s *Store) prepare(db *sql.DB) error {
	stmt, err := db.Prepare("SELECT 1")
	if err != nil {
		return err
	}
	s.stmt = stmt
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "stmt stored in struct field", src)
}

func TestDBCloseGuardTxDeferRollbackClean(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return tx.Commit()
}
`
	dbCloseGuardAssertNoFinding(t, "deferred rollback", src)
}

func TestDBCloseGuardTxBeginTxContextClean(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB, ctx context.Context) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return tx.Commit()
}
`
	dbCloseGuardAssertNoFinding(t, "BeginTx with deferred closure rollback", src)
}

func TestDBCloseGuardTxMissingRollbackOnEarlyReturn(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if missing {
		return nil
	}
	return tx.Commit()
}
`
	findings := dbCloseGuardAssertCount(t, "tx early return without rollback", src, 1, DBCloseGuardKindTxLeak)
	if !strings.Contains(findings[0].Detail, "rolled back or committed") {
		t.Fatalf("expected tx rollback detail, got %q", findings[0].Detail)
	}
}

func TestDBCloseGuardTxManualRollbackOnErrorPathClean(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE t SET x = 1"); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
`
	dbCloseGuardAssertNoFinding(t, "manual rollback on error path", src)
}

func TestDBCloseGuardStmtLeak(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	stmt, err := db.Prepare("SELECT 1")
	if err != nil {
		return err
	}
	_ = stmt
	return nil
}
`
	dbCloseGuardAssertCount(t, "stmt not closed", src, 1, DBCloseGuardKindStmtLeak)
}

func TestDBCloseGuardStmtCloseClean(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	stmt, err := db.PrepareContext(context.Background(), "SELECT 1")
	if err != nil {
		return err
	}
	defer stmt.Close()
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "prepared statement closed", src)
}

func TestDBCloseGuardShadowing(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	rows, err := db.Query("SELECT 1")
	if err != nil {
		return err
	}
	defer rows.Close()
	if true {
		rows, err := db.Query("SELECT 2")
		if err != nil {
			return err
		}
		_ = rows
	}
	return nil
}
`
	findings := dbCloseGuardAssertCount(t, "inner shadow leaks while outer is closed", src, 1, DBCloseGuardKindRowsLeak)
	if findings[0].Line == 0 {
		t.Fatal("expected inner producer line")
	}
}

func TestDBCloseGuardAliasCloseSharesValue(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	rows, err := db.Query("SELECT 1")
	if err != nil {
		return err
	}
	alias := rows
	defer alias.Close()
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "alias close", src)
}

func TestDBCloseGuardQueryRowNotTracked(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	var n int
	if err := db.QueryRow("SELECT 1").Scan(&n); err != nil {
		return err
	}
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "QueryRow returns *sql.Row without Close", src)
}

func TestDBCloseGuardDBHandleNotTracked(t *testing.T) {
	src := dbCloseGuardPreamble + `func f() error {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	_ = db
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "sql.DB is a long-lived pool, not a per-call resource", src)
}

func TestDBCloseGuardURLEQueryIgnored(t *testing.T) {
	src := `package example

import "net/http"

func f(r *http.Request) string {
	return r.URL.Query().Get("x")
}
`
	dbCloseGuardAssertNoFinding(t, "http URL query is not SQL", src)
}

func TestDBCloseGuardReassignWithoutClose(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	rows, err := db.Query("SELECT 1")
	if err != nil {
		return err
	}
	rows, err = db.Query("SELECT 2")
	if err != nil {
		return err
	}
	defer rows.Close()
	return nil
}
`
	findings := dbCloseGuardAssertCount(t, "reassign leaks previous rows", src, 1, DBCloseGuardKindRowsLeak)
	if !strings.Contains(findings[0].Detail, "reassigned") {
		t.Fatalf("expected reassignment detail, got %q", findings[0].Detail)
	}
}

func TestDBCloseGuardCloseOnBothBranches(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB, cond bool) error {
	rows, err := db.Query("SELECT 1")
	if err != nil {
		return err
	}
	if cond {
		rows.Close()
	} else {
		rows.Close()
	}
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "closed on both branches", src)
}

func TestDBCloseGuardDeferredClosureClose(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	rows, err := db.Query("SELECT 1")
	if err != nil {
		return err
	}
	defer func() {
		rows.Close()
	}()
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "deferred closure closes", src)
}

func TestDBCloseGuardDeferredClosureInLoop(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	for {
		rows, err := db.Query("SELECT 1")
		if err != nil {
			return err
		}
		defer func() { rows.Close() }()
	}
	return nil
}
`
	dbCloseGuardAssertCount(t, "deferred closure in loop", src, 1, DBCloseGuardKindLoopDefer)
}

func TestDBCloseGuardUncalledClosureDoesNotClose(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	rows, err := db.Query("SELECT 1")
	if err != nil {
		return err
	}
	closer := func() {
		rows.Close()
	}
	_ = closer
	return nil
}
`
	dbCloseGuardAssertCount(t, "stored closure never runs", src, 1, DBCloseGuardKindRowsLeak)
}

func TestDBCloseGuardHelperOwnership(t *testing.T) {
	src := dbCloseGuardPreamble + `func closeRows(rows *sql.Rows) {
	rows.Close()
}

func f(db *sql.DB) error {
	rows, _ := db.Query("SELECT 1")
	closeRows(rows)
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "helper synchronously closes", src)
}

func TestDBCloseGuardHelperDeferredOwnership(t *testing.T) {
	src := dbCloseGuardPreamble + `func closeRows(rows *sql.Rows) {
	defer rows.Close()
}

func f(db *sql.DB) error {
	rows, _ := db.Query("SELECT 1")
	closeRows(rows)
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "helper defers close", src)
}

func TestDBCloseGuardDiscardedBlankResult(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) error {
	_, err := db.Query("SELECT 1")
	return err
}
`
	dbCloseGuardAssertCount(t, "blank rows result", src, 1, DBCloseGuardKindRowsLeak)
}

func TestDBCloseGuardPgxPoolRows(t *testing.T) {
	src := `package example

import "github.com/jackc/pgx/v5/pgxpool"

func f(p *pgxpool.Pool) error {
	rows, err := p.Query("SELECT 1")
	if err != nil {
		return err
	}
	defer rows.Close()
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "pgxpool Query rows closed", src)
}

func TestDBCloseGuardTxReturnTransfer(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(db *sql.DB) (*sql.Tx, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	return tx, nil
}
`
	dbCloseGuardAssertNoFinding(t, "return tx transfers ownership", src)
}

func TestDBCloseGuardStmtQueryRows(t *testing.T) {
	src := dbCloseGuardPreamble + `func f(stmt *sql.Stmt) error {
	rows, err := stmt.Query("x")
	if err != nil {
		return err
	}
	defer rows.Close()
	return nil
}
`
	dbCloseGuardAssertNoFinding(t, "rows from stmt.Query closed", src)
}

func TestDBCloseGuardCrossFileFieldResolution(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "extensions", "wa")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := `package wa

import "database/sql"

type Store struct {
	db *sql.DB
}
`
	user := `package wa

func (s *Store) run() error {
	rows, err := s.db.Query("SELECT 1")
	if err != nil {
		return err
	}
	_ = rows
	return nil
}
`
	if err := os.WriteFile(filepath.Join(dir, "store.go"), []byte(store), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "user.go"), []byte(user), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, checked, err := ScanDBCloseGuardExtensionsDir(root)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if checked != 2 {
		t.Fatalf("checked=%d want 2", checked)
	}
	if len(findings) != 1 {
		t.Fatalf("expected cross-file field finding, got %+v", findings)
	}
	if findings[0].File != "extensions/wa/user.go" {
		t.Fatalf("finding file=%s want user.go", findings[0].File)
	}
}

// ---- baseline ratchet -------------------------------------------------------

func TestDBCloseGuardBaselineEvaluation(t *testing.T) {
	findings := []DBCloseGuardFinding{
		{File: "extensions/a/x.go", Line: 1, Kind: DBCloseGuardKindRowsLeak},
		{File: "extensions/b/y.go", Line: 2, Kind: DBCloseGuardKindTxLeak},
	}
	if problems := EvaluateDBCloseGuardBaseline(findings, map[string]int{
		"extensions/a/x.go": 1,
	}); len(problems) != 1 || !strings.Contains(problems[0], "extensions/b/y.go") {
		t.Fatalf("unlisted file must block: %v", problems)
	}

	// At limit is fine; improvement below baseline is reported as stale.
	if problems := EvaluateDBCloseGuardBaseline(findings[:1], map[string]int{
		"extensions/a/x.go": 2,
	}); len(problems) != 1 || !strings.Contains(problems[0], "improved below baseline") {
		t.Fatalf("stale baseline entry must block: %v", problems)
	}

	delta := EvaluateDBCloseGuardBaselineDelta(
		map[string]int{"extensions/a/x.go": 1},
		map[string]int{"extensions/a/x.go": 2},
	)
	if len(delta) != 1 {
		t.Fatalf("baseline rise must be rejected: %v", delta)
	}
	if len(EvaluateDBCloseGuardBaselineDelta(
		map[string]int{"extensions/a/x.go": 2},
		map[string]int{"extensions/a/x.go": 1},
	)) != 0 {
		t.Fatal("baseline decrease must be allowed")
	}
}

// TestExtensionsNoNewUnclosedSQL scans the real extensions/ tree and enforces
// the shrink-only baseline. Set UPDATE_DBCLOSE_BASELINE=1 to regenerate it;
// raising a count is refused.
func TestExtensionsNoNewUnclosedSQL(t *testing.T) {
	repoRoot := dbCloseGuardTestRoot()
	findings, checked, err := ScanDBCloseGuardExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanDBCloseGuardExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline DBCloseGuardBaseline
	if os.Getenv("UPDATE_DBCLOSE_BASELINE") == "1" {
		actual := CountDBCloseGuardByFile(findings)
		baseline = DBCloseGuardBaseline{Description: dbCloseGuardBaselineDescription, Files: actual}
		if prev, perr := LoadDBCloseGuardBaseline(DBCloseGuardBaselineFilename); perr == nil {
			for file, got := range actual {
				if got > prev.Files[file] {
					t.Fatalf("refusing to raise baseline for %s (%d -> %d)", file, prev.Files[file], got)
				}
			}
			baseline.Description = prev.Description
		}
		raw, err := json.MarshalIndent(baseline, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(DBCloseGuardBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadDBCloseGuardBaseline(DBCloseGuardBaselineFilename)
		if err != nil {
			t.Fatalf("LoadDBCloseGuardBaseline: %v", err)
		}
	}

	actual := CountDBCloseGuardByFile(findings)
	t.Logf("checked %d non-test Go files under extensions/: %d SQL resource finding(s) across %d file(s)",
		checked, len(findings), len(actual))

	for file, limit := range baseline.Files {
		if actual[file] == 0 {
			t.Errorf("stale baseline entry %q (%d) has no findings; remove it from %s",
				file, limit, DBCloseGuardBaselineFilename)
		}
		if actual[file] > limit {
			t.Errorf("%s: %d finding(s) exceed baseline %d", file, actual[file], limit)
		}
	}

	if prev, ok := dbCloseGuardLoadBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateDBCloseGuardBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	for _, problem := range EvaluateDBCloseGuardBaseline(findings, baseline.Files) {
		t.Error(problem)
	}
}

func dbCloseGuardLoadBaselineAtBase(t *testing.T, repoRoot string) (DBCloseGuardBaseline, bool) {
	t.Helper()
	baseRef := strings.TrimSpace(os.Getenv("CI_BASE_SHA"))
	if baseRef == "" {
		return DBCloseGuardBaseline{}, false
	}
	cmd := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+DBCloseGuardBaselinePath)
	out, err := cmd.Output()
	if err != nil {
		// The baseline did not exist at baseRef (the PR introducing the gate).
		return DBCloseGuardBaseline{}, false
	}
	var b DBCloseGuardBaseline
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("parse base baseline at %s: %v", baseRef, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true
}
