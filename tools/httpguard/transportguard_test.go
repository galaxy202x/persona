package httpguard

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// transportScanCase is one scanner fixture and the number of findings expected.
type transportScanCase struct {
	name string
	src  string
	want int
}

func TestScanTransportFile(t *testing.T) {
	cases := []transportScanCase{
		{
			name: "default import missing timeout",
			src: `package p

import "net/http"

func f() {
	_ = &http.Transport{}
}
`,
			want: 1,
		},
		{
			name: "explicit zero duration",
			src: `package p

import "net/http"

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: 0}
}
`,
			want: 1,
		},
		{
			name: "explicit negative integer",
			src: `package p

import "net/http"

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: -1}
}
`,
			want: 1,
		},
		{
			name: "explicit negative duration constant",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: -time.Second}
}
`,
			want: 1,
		},
		{
			name: "positive literal allowed",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: 10 * time.Second}
}
`,
			want: 0,
		},
		{
			name: "positive unit duration allowed",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: time.Second}
}
`,
			want: 0,
		},
		{
			name: "duration conversion allowed",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: time.Duration(15) * time.Second}
}
`,
			want: 0,
		},
		{
			name: "explicit alias import",
			src: `package p

import httpx "net/http"

func f() {
	_ = &httpx.Transport{}
}
`,
			want: 1,
		},
		{
			name: "alias import with positive timeout",
			src: `package p

import (
	httpx "net/http"
	"time"
)

func f() {
	_ = &httpx.Transport{TLSHandshakeTimeout: 10 * time.Second}
}
`,
			want: 0,
		},
		{
			name: "dot import bare type",
			src: `package p

import . "net/http"

func f() {
	_ = &Transport{}
}
`,
			want: 1,
		},
		{
			name: "dot import positive timeout",
			src: `package p

import (
	. "net/http"
	"time"
)

func f() {
	_ = &Transport{TLSHandshakeTimeout: 10 * time.Second}
}
`,
			want: 0,
		},
		{
			name: "later same-block assignment clears",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	tr.TLSHandshakeTimeout = 10 * time.Second
}
`,
			want: 0,
		},
		{
			name: "later same-block zero assignment still flags",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	tr.TLSHandshakeTimeout = time.Duration(0)
}
`,
			want: 1,
		},
		{
			name: "assignment inside branch does not clear outer literal",
			src: `package p

import (
	"net/http"
	"time"
)

func f(cond bool) {
	tr := &http.Transport{}
	if cond {
		tr.TLSHandshakeTimeout = 10 * time.Second
	}
	_ = tr
}
`,
			want: 1,
		},
		{
			name: "assignment inside its own branch clears branch literal",
			src: `package p

import (
	"net/http"
	"time"
)

func f(cond bool) {
	if cond {
		tr := &http.Transport{}
		tr.TLSHandshakeTimeout = 10 * time.Second
		_ = tr
	}
}
`,
			want: 0,
		},
		{
			name: "literal nested in client literal is reported",
			src: `package p

import "net/http"

func f() {
	_ = &http.Client{Transport: &http.Transport{}}
}
`,
			want: 1,
		},
		{
			name: "package-level client literal is reported",
			src: `package p

import "net/http"

var client = &http.Client{Transport: &http.Transport{}}
`,
			want: 1,
		},
		{
			name: "clone is not a composite literal",
			src: `package p

import "net/http"

func f() {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	_ = tr
}
`,
			want: 0,
		},
		{
			name: "non-http qualifier same name ignored",
			src: `package p

import other "example.com/other"

func f() {
	_ = &other.Transport{}
}
`,
			want: 0,
		},
		{
			name: "package-level same-name type shadows dot import",
			src: `package p

import . "net/http"

type Transport struct{}

func f() {
	_ = Transport{}
}
`,
			want: 0,
		},
		{
			name: "parameter named http shadows import",
			src: `package p

import "net/http"

func f(http int) {
	_ = &http.Transport{}
}
`,
			want: 0,
		},
		{
			name: "method receiver shadows only its own method",
			src: `package p

import "net/http"

type worker struct{}

func (w worker) one() {
	_ = &http.Transport{}
}

func (http worker) two() {
	_ = &http.Transport{}
}
`,
			want: 1,
		},
		{
			name: "non-constant timeout fails closed",
			src: `package p

import "net/http"

func f(cfg struct{ Timeout int }) {
	_ = &http.Transport{TLSHandshakeTimeout: cfg.Timeout}
}
`,
			want: 1,
		},
		{
			name: "switch case bound variable is detected",
			src: `package p

import "net/http"

func f(cond bool) {
	switch cond {
	case true:
		tr := &http.Transport{}
		_ = tr
	}
}
`,
			want: 1,
		},
		{
			name: "select case bound variable is detected",
			src: `package p

import "net/http"

func f(ch chan struct{}) {
	select {
	case <-ch:
		tr := &http.Transport{}
		_ = tr
	default:
	}
}
`,
			want: 1,
		},
		{
			name: "select comm variable is scoped to its clause and does not leak into default",
			src: `package p

import "net/http"

func f(ch chan struct{}) {
	select {
	case http := <-ch:
		_ = http
	default:
		_ = &http.Transport{}
	}
}
`,
			want: 1,
		},
		{
			name: "select comm variable does not leak into a sibling case",
			src: `package p

import "net/http"

func f(ch, other chan struct{}) {
	select {
	case http := <-ch:
		_ = http
	case <-other:
		_ = &http.Transport{}
	}
}
`,
			want: 1,
		},
		{
			name: "short declaration shadows http qualifier",
			src: `package p

import "net/http"

func f() {
	http := helper{}
	_ = &http.Transport{}
}
`,
			want: 0,
		},
		{
			name: "short declaration shadows dot imported Transport",
			src: `package p

import . "net/http"

func f() {
	Transport := helper{}
	_ = Transport{}
}
`,
			want: 0,
		},
		{
			name: "nested transport in closure inside valid literal is detected",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{
		TLSHandshakeTimeout: 10 * time.Second,
		DialContext: func() {
			_ = &http.Transport{}
		},
	}
}
`,
			want: 1,
		},
		{
			name: "nested closure transport is found even when outer is invalid",
			src: `package p

import "net/http"

func f() {
	_ = &http.Transport{
		DialContext: func() {
			_ = &http.Transport{}
		},
	}
}
`,
			want: 2,
		},
		{
			name: "ambiguous subtraction of same signs fails closed",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: 10*time.Second - 5*time.Second}
}
`,
			want: 1,
		},
		{
			name: "opposite sign subtraction is positive",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: time.Second - -time.Second}
}
`,
			want: 0,
		},
		{
			name: "negative minus positive is negative",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: -time.Second - time.Second}
}
`,
			want: 1,
		},
		{
			name: "hexadecimal integer literal is positive",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: 0xA * time.Second}
}
`,
			want: 0,
		},
		{
			name: "hexadecimal zero literal is flagged",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: 0x0 * time.Second}
}
`,
			want: 1,
		},
		{
			name: "time import alias is honored",
			src: `package p

import (
	"net/http"
	t "time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: 10 * t.Second}
}
`,
			want: 0,
		},
		{
			name: "dot imported time unit is honored",
			src: `package p

import (
	"net/http"
	. "time"
)

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: Second}
}
`,
			want: 0,
		},
		{
			name: "local time shadow fails closed",
			src: `package p

import "net/http"

func f() {
	time := helper{}
	_ = &http.Transport{TLSHandshakeTimeout: time.Second}
}
`,
			want: 1,
		},
		{
			name: "early return before timeout assignment keeps finding",
			src: `package p

import (
	"net/http"
	"time"
)

func f(cond bool) {
	tr := &http.Transport{}
	if cond {
		return
	}
	tr.TLSHandshakeTimeout = 10 * time.Second
}
`,
			want: 1,
		},
		{
			name: "transport passed out before timeout keeps finding",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	use(tr)
	tr.TLSHandshakeTimeout = 10 * time.Second
}
`,
			want: 1,
		},
		{
			name: "reassignment overwrites transport keeps finding",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	tr = other
	tr.TLSHandshakeTimeout = 10 * time.Second
}
`,
			want: 1,
		},
		{
			name: "reassigning to a bounded literal still reports the previous unbounded literal",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	tr = &http.Transport{TLSHandshakeTimeout: 5 * time.Second}
}
`,
			want: 1,
		},
		{
			name: "transport used by a client then replaced by a bounded literal is reported once",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	_ = &http.Client{Transport: tr}
	tr = &http.Transport{TLSHandshakeTimeout: 5 * time.Second}
}
`,
			want: 1,
		},
		{
			name: "later zero overwrite keeps finding",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	tr.TLSHandshakeTimeout = 10 * time.Second
	tr.TLSHandshakeTimeout = 0
}
`,
			want: 1,
		},
		{
			name: "later negative overwrite keeps finding",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	tr.TLSHandshakeTimeout = 10 * time.Second
	tr.TLSHandshakeTimeout = -time.Second
}
`,
			want: 1,
		},
		{
			name: "later unknown overwrite keeps finding",
			src: `package p

import "net/http"

func f(timeoutVar time.Duration) {
	tr := &http.Transport{}
	tr.TLSHandshakeTimeout = timeoutVar
}
`,
			want: 1,
		},
		{
			name: "use after positive same-block assignment is safe",
			src: `package p

import (
	"net/http"
	"time"
)

func f() {
	tr := &http.Transport{}
	tr.TLSHandshakeTimeout = 10 * time.Second
	use(tr)
}
`,
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := ScanTransportFile("extensions/x.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanTransportFile: %v", err)
			}
			if len(findings) != tc.want {
				var got []string
				for _, f := range findings {
					got = append(got, f.String())
				}
				t.Fatalf("findings = %d (%v), want %d", len(findings), got, tc.want)
			}
			for _, f := range findings {
				if f.Kind != KindUnboundedTransportHandshake {
					t.Fatalf("unexpected kind %q", f.Kind)
				}
			}
		})
	}
}

func TestEvaluateTransportBaselineOnlyARise(t *testing.T) {
	findings := []Finding{
		{File: "extensions/a.go", Line: 1, Kind: KindUnboundedTransportHandshake},
		{File: "extensions/a.go", Line: 2, Kind: KindUnboundedTransportHandshake},
		{File: "extensions/b.go", Line: 3, Kind: KindUnboundedTransportHandshake},
	}

	// a.go rises 2 > 1: blocking; b.go is unlisted (limit 0): blocking.
	problems, notices := EvaluateTransportBaseline(findings, map[string]int{"extensions/a.go": 1})
	if len(problems) != 2 {
		t.Fatalf("problems = %d (%v), want 2", len(problems), problems)
	}
	if len(notices) != 0 {
		t.Fatalf("notices = %v, want none on a rise", notices)
	}

	// a.go improved below its baseline: non-blocking notice, no problem.
	problems, notices = EvaluateTransportBaseline(
		[]Finding{{File: "extensions/a.go", Line: 1, Kind: KindUnboundedTransportHandshake}},
		map[string]int{"extensions/a.go": 2},
	)
	if len(problems) != 0 {
		t.Fatalf("problems = %v, want none below baseline", problems)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "improved below baseline") {
		t.Fatalf("notices = %v, want one improvement notice", notices)
	}

	// Equal counts: nothing.
	problems, notices = EvaluateTransportBaseline(findings[:2], map[string]int{"extensions/a.go": 2})
	if len(problems) != 0 || len(notices) != 0 {
		t.Fatalf("equal baseline: problems=%v notices=%v, want none", problems, notices)
	}
}

func TestTransportProblemDetailDistinguishesUnknownFromZero(t *testing.T) {
	unknown := `package p

import "net/http"

func f(timeoutVar time.Duration) {
	_ = &http.Transport{TLSHandshakeTimeout: timeoutVar}
}
`
	findings, err := ScanTransportFile("extensions/x.go", []byte(unknown))
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 {
		t.Fatalf("findings = %d, want 1", len(findings))
	}
	if !strings.Contains(findings[0].Detail, "cannot be proven positive") {
		t.Fatalf("unknown value detail = %q, want cannot-be-proven-positive", findings[0].Detail)
	}
	if strings.Contains(findings[0].Detail, "zero duration") {
		t.Fatalf("unknown value must not be reported as zero duration: %q", findings[0].Detail)
	}

	zero := `package p

import "net/http"

func f() {
	_ = &http.Transport{TLSHandshakeTimeout: 0}
}
`
	findings, err = ScanTransportFile("extensions/x.go", []byte(zero))
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0].Detail, "zero duration") {
		t.Fatalf("zero detail = %+v, want zero duration", findings)
	}
}

// TestExtensionsNoNewUnboundedTransport scans the real extensions/ tree and
// enforces the shrink-only baseline. Set UPDATE_TRANSPORTGUARD_BASELINE=1 to
// regenerate; new files and raised counts are refused.
func TestExtensionsNoNewUnboundedTransport(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	findings, checked, err := ScanTransportExtensionsDir(repoRoot)
	if err != nil {
		t.Fatalf("ScanTransportExtensionsDir: %v", err)
	}
	if checked == 0 {
		t.Fatal("no Go files under extensions/ were checked")
	}

	var baseline Baseline
	if os.Getenv("UPDATE_TRANSPORTGUARD_BASELINE") == "1" {
		actual := CountByFile(findings)
		baseline = Baseline{Description: transportBaselineDescription, Files: actual}
		if prev, err := LoadBaseline(TransportBaselineFilename); err == nil {
			// Shrink-only update: refuse to add unlisted files or raise counts.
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
		if err := os.WriteFile(TransportBaselineFilename, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		baseline, err = LoadBaseline(TransportBaselineFilename)
		if err != nil {
			t.Fatalf("LoadBaseline: %v", err)
		}
	}

	t.Logf("checked %d non-test Go files under extensions/: %d unbounded transport(s) across %d file(s)",
		checked, len(findings), len(CountByFile(findings)))

	// If a git base ref already carries the baseline, verify it only shrank.
	if prev, ok := loadTransportBaselineAtBase(t, repoRoot); ok {
		for _, problem := range EvaluateBaselineDelta(prev.Files, baseline.Files) {
			t.Error(problem)
		}
	}

	problems, notices := EvaluateTransportBaseline(findings, baseline.Files)
	for _, notice := range notices {
		t.Logf("notice: %s", notice)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

// readTransportBaselineAtBase reads the baseline from the full repository path
// at baseRef. A missing base commit, a git failure, a present-but-unreadable
// file or invalid JSON all return an error so the caller fails closed; only a
// base tree confirmed not to contain the file yields ok=false (the PR
// introducing the ratchet).
func readTransportBaselineAtBase(repoRoot, baseRef string) (Baseline, bool, error) {
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		return Baseline{}, false, nil
	}

	// The base commit must resolve; an unknown ref must not be mistaken for an
	// absent baseline.
	if err := exec.Command("git", "-C", repoRoot, "cat-file", "-e", baseRef+"^{commit}").Run(); err != nil {
		return Baseline{}, false, fmt.Errorf("base ref %q does not resolve to a commit: %w", baseRef, err)
	}

	// Decide presence from the tree so a partial clone (blob:none) does not
	// need to fetch the blob just to answer "does the path exist".
	tree := exec.Command("git", "-C", repoRoot, "ls-tree", baseRef, "--", TransportBaselinePath)
	listing, err := tree.Output()
	if err != nil {
		return Baseline{}, false, fmt.Errorf("git ls-tree %s -- %s failed: %w", baseRef, TransportBaselinePath, err)
	}
	if len(strings.TrimSpace(string(listing))) == 0 {
		// Confirmed absent from the base tree (e.g. the PR introducing the ratchet).
		return Baseline{}, false, nil
	}

	raw, err := exec.Command("git", "-C", repoRoot, "show", baseRef+":"+TransportBaselinePath).Output()
	if err != nil {
		return Baseline{}, false, fmt.Errorf("baseline exists at %s:%s but cannot be read: %w", baseRef, TransportBaselinePath, err)
	}
	var b Baseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return Baseline{}, false, fmt.Errorf("parse baseline at %s:%s: %w", baseRef, TransportBaselinePath, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	return b, true, nil
}

func loadTransportBaselineAtBase(t *testing.T, repoRoot string) (Baseline, bool) {
	t.Helper()
	b, ok, err := readTransportBaselineAtBase(repoRoot, os.Getenv("CI_BASE_SHA"))
	if err != nil {
		t.Fatalf("read base baseline: %v", err)
	}
	return b, ok
}

// initTransportBaseRepo builds a throwaway git repository with one commit
// containing the given files and disables hooks so the test is hermetic.
func initTransportBaseRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.name", "test")
	run("config", "user.email", "test@example.com")
	run("config", "core.hooksPath", "/dev/null")
	for path, content := range files {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", "--", path)
	}
	run("commit", "-q", "-m", "base")
	return dir
}

func TestReadTransportBaselineAtBase(t *testing.T) {
	validBaseline := `{"description":"d","files":{"extensions/a.go":1}}`
	dir := initTransportBaseRepo(t, map[string]string{
		TransportBaselinePath: validBaseline,
		"README.md":           "readme",
	})

	b, ok, err := readTransportBaselineAtBase(dir, "HEAD")
	if err != nil || !ok {
		t.Fatalf("valid base read: ok=%v err=%v", ok, err)
	}
	if got := b.Files["extensions/a.go"]; got != 1 {
		t.Fatalf("parsed count = %d, want 1", got)
	}

	// A base tree confirmed not to contain the file is a benign introduction.
	absent := initTransportBaseRepo(t, map[string]string{"README.md": "readme"})
	if _, ok, err := readTransportBaselineAtBase(absent, "HEAD"); err != nil || ok {
		t.Fatalf("absent baseline: ok=%v err=%v, want ok=false err=nil", ok, err)
	}

	// A base ref that does not resolve must fail closed.
	if _, _, err := readTransportBaselineAtBase(dir, "no-such-ref"); err == nil {
		t.Fatal("unknown base ref must fail closed")
	}

	// Invalid JSON in a present baseline must fail closed.
	invalid := initTransportBaseRepo(t, map[string]string{
		TransportBaselinePath: "{not valid json",
	})
	if _, _, err := readTransportBaselineAtBase(invalid, "HEAD"); err == nil ||
		!strings.Contains(err.Error(), "parse baseline") {
		t.Fatalf("invalid baseline JSON must fail closed, got %v", err)
	}

	// A non-git directory is a git error and must fail closed.
	if _, _, err := readTransportBaselineAtBase(t.TempDir(), "HEAD"); err == nil {
		t.Fatal("non-git directory must fail closed")
	}

	// An empty ref means "no base requested" and is skipped quietly.
	if _, ok, err := readTransportBaselineAtBase(dir, "  "); err != nil || ok {
		t.Fatalf("empty ref: ok=%v err=%v", ok, err)
	}
}

func TestLoadTransportBaselineAtBaseWrapper(t *testing.T) {
	dir := initTransportBaseRepo(t, map[string]string{
		TransportBaselinePath: `{"files":{"extensions/a.go":2}}`,
	})
	t.Setenv("CI_BASE_SHA", "HEAD")
	b, ok := loadTransportBaselineAtBase(t, dir)
	if !ok || b.Files["extensions/a.go"] != 2 {
		t.Fatalf("wrapper valid read: ok=%v files=%v", ok, b.Files)
	}

	absent := initTransportBaseRepo(t, map[string]string{"README.md": "x"})
	t.Setenv("CI_BASE_SHA", "HEAD")
	if _, ok := loadTransportBaselineAtBase(t, absent); ok {
		t.Fatal("wrapper must report absent baseline without failing")
	}
}

// TestLoadTransportBaselineAtBaseFailClosed runs the wrapper in a subprocess
// against a malformed base baseline, because t.Fatalf cannot be caught in-process.
func TestLoadTransportBaselineAtBaseFailClosed(t *testing.T) {
	if os.Getenv("TRANSPORTGUARD_BASE_HELPER") == "1" {
		dir := os.Getenv("TRANSPORTGUARD_BASE_REPO")
		loadTransportBaselineAtBase(t, dir)
		return
	}

	dir := initTransportBaseRepo(t, map[string]string{
		TransportBaselinePath: "{broken",
	})
	cmd := exec.Command(os.Args[0], "-test.run=^TestLoadTransportBaselineAtBaseFailClosed$")
	cmd.Env = append(os.Environ(),
		"TRANSPORTGUARD_BASE_HELPER=1",
		"TRANSPORTGUARD_BASE_REPO="+dir,
		"CI_BASE_SHA=HEAD",
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected wrapper to fail closed on invalid JSON; output:\n%s", out)
	}
	if !strings.Contains(string(out), "parse baseline") {
		t.Fatalf("expected parse-baseline failure, got:\n%s", out)
	}
}
