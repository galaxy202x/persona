package readtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testRepo   = "example-org/example-repo"
	reviewBase = "/repos/" + testRepo + "/pulls/17"
	reviewArgs = `{"repo":"example-org/example-repo","number":17}`
	testUser   = 107
)

var (
	reviewed = strings.Repeat("a", 40)
	current  = strings.Repeat("b", 40)
	ancestor = strings.Repeat("c", 40)
)

func ptrInt(i int) *int { return &i }

func reviewAt(id, owner int64, state, commit string, when int64) reviewRecord {
	at := time.Unix(when, 0).UTC()
	return reviewRecord{ID: id, User: &reviewAuthor{ID: owner}, State: state, Commit: commit, Submitted: &at}
}

type reviewAPI struct {
	t        *testing.T
	me       int64
	pr       reviewPull
	records  []reviewRecord
	compare  comparisonWire
	calls    []string
	before   func(string, int)
	override func(string) (int, error)
	links    func(page int) string
}

func comparisonAPI(t *testing.T) *reviewAPI {
	a := &reviewAPI{t: t, me: testUser,
		records: []reviewRecord{reviewAt(27, testUser, "APPROVED", reviewed, 20000)},
		compare: comparisonWire{Base: reviewCommit{reviewed}, Common: reviewCommit{reviewed}, Status: "ahead",
			Ahead: ptrInt(3), Behind: ptrInt(0), Files: []reviewFileWire{
				{Name: "new.go", Previous: "old.go", Status: "renamed", Additions: ptrInt(2), Deletions: ptrInt(1), Patch: "@@ one @@\n+change"},
			}},
	}
	a.pr.ID = 601
	a.pr.Number = 17
	a.pr.Head.SHA = current
	a.pr.Base.Repo.FullName = testRepo
	return a
}

func (a *reviewAPI) request(ctx context.Context, method, path string, h http.Header, out any) (int, http.Header, error) {
	a.t.Helper()
	if method != http.MethodGet || len(h) > 0 {
		a.t.Fatalf("unexpected request %q %s", method, path)
	}
	if _, ok := ctx.Deadline(); !ok {
		a.t.Fatal("missing time bound")
	}
	a.calls = append(a.calls, path)
	if a.before != nil {
		a.before(path, len(a.calls))
	}
	if a.override != nil {
		if code, err := a.override(path); code != 0 || err != nil {
			return code, nil, err
		}
	}
	header := http.Header{}
	var result any
	switch path {
	case "/user":
		result = reviewAuthor{a.me}
	case reviewBase:
		result = a.pr
	case "/repos/" + testRepo + "/compare/" + reviewed + "..." + current + "?per_page=1&page=1":
		result = a.compare
	default:
		var page int
		format := reviewBase + "/reviews?per_page=100&page=%d"
		if _, err := fmt.Sscanf(path, format, &page); err != nil || page < 1 || page > maxReviewPages || path != fmt.Sprintf(format, page) {
			a.t.Fatalf("unexpected endpoint %s", path)
		}
		start := (page - 1) * reviewPageSize
		if start > len(a.records) {
			a.t.Fatal("pagination read too far")
		}
		result = a.records[start:min(start+reviewPageSize, len(a.records))]
		if a.links != nil {
			header.Set("Link", a.links(page))
		} else if last := (len(a.records) + reviewPageSize - 1) / reviewPageSize; page < last {
			// The reader must not send credentials to either URL.
			header.Set("Link", fmt.Sprintf(`<https://example.invalid/?page=%d>; rel="next", <https://example.invalid/?page=%d>; rel="last"`, page+1, last))
		} else if page > 1 {
			header.Set("Link", `<https://example.invalid/?page=1>; rel="first"`)
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		a.t.Fatal(err)
	}
	if err = json.Unmarshal(data, out); err != nil {
		a.t.Fatal(err)
	}
	return 200, header, nil
}

func validTestRepo(s string) bool { return s == testRepo }

func (a *reviewAPI) run(raw string) reviewResult {
	a.t.Helper()
	data, err := Request(a.request).reviewChanges(a.t.Context(), json.RawMessage(raw), validTestRepo)
	if err != nil {
		a.t.Fatal(err)
	}
	if len(data.text()) > maxReviewAnswerBytes || !json.Valid([]byte(data.text())) {
		a.t.Fatal("unsafe answer size or encoding")
	}
	return data.data().(reviewResult)
}

func (a *reviewAPI) reject(raw string, want error) {
	a.t.Helper()
	data, err := Request(a.request).reviewChanges(a.t.Context(), json.RawMessage(raw), validTestRepo)
	if data != nil || !errors.Is(err, want) {
		a.t.Fatalf("returned %T, %v, want no result and %v", data, err, want)
	}
}

func pinned(fields string) string {
	return fmt.Sprintf(`{"repo":"%s","number":17,"review_id":27,"head":%q,%s}`, testRepo, current, fields)
}

func TestReviewArgumentsAreLiteralAndValidatedBeforeRequests(t *testing.T) {
	for _, raw := range []string{
		"", `null`, `[]`, `{}`, reviewArgs + " {}", strings.Repeat(" ", 8193),
		`{"repo":"../secret","number":17}`, `{"repo":"example-org/example-repo","number":0}`,
		`{"repo":"example-org/example-repo","number":2.5}`,
		pinned(`"number":19`), pinned(`"review\u005fid":13`), pinned(`"HEAD":"abc"`),
		pinned(`"path":null`), pinned(`"path":""`), pinned(`"path":"/file"`), pinned(`"path":"dir/../file"`),
		pinned(`"path":"bad\u202ename"`), pinned(`"path":"bad\nname"`), pinned(`"path":"file","offset":0`),
		pinned(`"offset":300`), pinned(`"offset":-1`), pinned(`"offset":false`), pinned(`"ref":"branch"`),
		strings.Replace(pinned(`"path":"file"`), current, "abc", 1),
		strings.Replace(pinned(`"offset":1`), current, strings.ToUpper(current), 1),
		strings.Replace(pinned(`"offset":1`), `"review_id":27,`, "", 1),
		reviewArgs[:len(reviewArgs)-1] + `,"path":"file"}`,
		reviewArgs[:len(reviewArgs)-1] + `,"offset":1}`,
	} {
		a := comparisonAPI(t)
		a.reject(raw, errReviewArgs)
		if len(a.calls) != 0 {
			t.Fatal("invalid input made an API request")
		}
	}
}

func TestReviewChoiceUsesSubmissionTimeAndOnlyTheVerifiedReviewer(t *testing.T) {
	a := comparisonAPI(t)
	a.records = []reviewRecord{
		reviewAt(60, 457, "APPROVED", current, 30000),
		reviewAt(45, testUser, "CHANGES_REQUESTED", reviewed, 25000),
		reviewAt(44, testUser, "COMMENTED", current, 25000),
		reviewAt(99, testUser, "DISMISSED", current, 22000),
		{ID: 123, State: "APPROVED"},
		{ID: 124, State: "PENDING", User: &reviewAuthor{testUser}},
	}
	got := a.run(reviewArgs)
	if got.Review == nil || got.Review.ID != 45 || got.Review.Commit != reviewed || got.Scanned != 6 || !got.ReviewCoverage || got.Outcome != forwardChanges {
		t.Fatal(got)
	}
	if len(a.calls) != 7 || a.calls[0] != "/user" || a.calls[6] != "/user" || a.calls[1] != reviewBase || a.calls[5] != reviewBase || a.calls[2] != a.calls[4] {
		t.Fatal(a.calls)
	}
	if strings.Contains(got.text(), "change\\n") || strings.Contains(got.text(), "@@ one") {
		t.Fatal("a list leaked a patch")
	}
}

func TestReviewNegativeOutcomesAreRechecked(t *testing.T) {
	for _, tc := range []struct {
		records []reviewRecord
		want    reviewOutcome
	}{
		{[]reviewRecord{}, noSubmission},
		{[]reviewRecord{reviewAt(1, 5, "APPROVED", current, 1000)}, noSubmission},
		{[]reviewRecord{{ID: 1, State: "PENDING", User: &reviewAuthor{testUser}}}, noSubmission},
		{[]reviewRecord{reviewAt(2, testUser, "DISMISSED", current, 30000)}, sameHead},
	} {
		a := comparisonAPI(t)
		a.records = tc.records
		r := a.run(reviewArgs)
		if r.Outcome != tc.want || len(a.calls) != 6 || r.Comparison != nil || !r.ReviewCoverage {
			t.Fatal(r, a.calls)
		}
	}
	a := comparisonAPI(t)
	a.records[0].Commit = current
	a.before = func(path string, n int) {
		if n == 5 {
			a.pr.Head.SHA = reviewed
		}
	}
	a.reject(reviewArgs, errReviewChanged)
}

func TestReviewReadRejectsStaleInputsAndMidFlightChanges(t *testing.T) {
	for _, tc := range []struct {
		step   int
		mutate func(*reviewAPI)
	}{
		{5, func(a *reviewAPI) { a.records[0].State = "DISMISSED" }},
		{5, func(a *reviewAPI) { a.records[0].Commit = current }},
		{5, func(a *reviewAPI) { a.records = append(a.records, reviewAt(88, testUser, "COMMENTED", current, 48000)) }},
		{6, func(a *reviewAPI) { a.pr.Head.SHA = ancestor }},
		{6, func(a *reviewAPI) { a.pr.ID++ }},
		{7, func(a *reviewAPI) { a.me++ }},
	} {
		a := comparisonAPI(t)
		a.before = func(_ string, n int) {
			if n == tc.step {
				tc.mutate(a)
			}
		}
		a.reject(reviewArgs, errReviewChanged)
		if len(a.calls) != tc.step {
			t.Fatal(a.calls)
		}
	}
	for _, raw := range []string{strings.Replace(pinned(`"offset":0`), current, ancestor, 1), strings.Replace(pinned(`"offset":0`), "27", "28", 1)} {
		a := comparisonAPI(t)
		a.reject(raw, errReviewPin)
		if len(a.calls) > 3 {
			t.Fatal(a.calls)
		}
	}
}

func TestReviewRejectsMalformedHistoryHeadAndPagination(t *testing.T) {
	for _, mutate := range []func(*reviewAPI){
		func(a *reviewAPI) { a.me = 0 }, func(a *reviewAPI) { a.pr.ID = 0 },
		func(a *reviewAPI) { a.pr.Base.Repo.FullName = "other-org/sample" },
		func(a *reviewAPI) { a.pr.Number++ }, func(a *reviewAPI) { a.pr.Head.SHA = "main" },
		func(a *reviewAPI) { a.records = nil }, func(a *reviewAPI) { a.records[0].User.ID = 0 },
		func(a *reviewAPI) { a.records[0].Submitted = nil }, func(a *reviewAPI) { a.records[0].State = "UNKNOWN" },
		func(a *reviewAPI) { a.records[0].Commit = "not-a-commit" }, func(a *reviewAPI) { a.records = append(a.records, a.records[0]) },
		func(a *reviewAPI) {
			a.links = func(int) string { return `<https://example.invalid/?page=2>; rel="next"` }
		},
		func(a *reviewAPI) {
			a.links = func(int) string { return `<https://example.invalid/?page=2>; rel="last"` }
		},
		func(a *reviewAPI) { a.links = func(int) string { return "invalid" } },
	} {
		a := comparisonAPI(t)
		mutate(a)
		a.reject(reviewArgs, errReviewData)
	}
}

func TestReviewCallsRespectCancellationAndHideProviderErrors(t *testing.T) {
	for step := 1; step <= 7; step++ {
		a := comparisonAPI(t)
		a.override = func(string) (int, error) {
			if len(a.calls) == step {
				return 403, errors.New("private provider detail")
			}
			return 0, nil
		}
		a.reject(reviewArgs, errReviewRead)
		if len(a.calls) != step {
			t.Fatal(a.calls)
		}
		a = comparisonAPI(t)
		ctx, cancel := context.WithCancel(t.Context())
		a.before = func(_ string, i int) {
			if i == step {
				cancel()
			}
		}
		got, err := Request(a.request).reviewChanges(ctx, json.RawMessage(reviewArgs), validTestRepo)
		cancel()
		if !errors.Is(err, context.Canceled) || got != nil || len(a.calls) != step {
			t.Fatal(got, err, a.calls)
		}
	}
}

// Compare the reader with a simple oracle that sorts a complete population
// of submitted reviews. Permuting creation order must preserve the answer.
func TestSubmittedReviewSelectionProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(42487, 543))
	states := []string{"APPROVED", "CHANGES_REQUESTED", "COMMENTED", "DISMISSED", "PENDING"}
	sizes := []int{0, 1, 30, 99, 100, 101, 201, 399, 500, 501, 621}
	observed := map[reviewOutcome]bool{}
	for round := range 44 {
		n := sizes[round%len(sizes)]
		records := make([]reviewRecord, 0, n)
		var eligible []reviewRecord
		for i := range n {
			owner := int64(testUser + rng.IntN(3))
			state := states[rng.IntN(len(states))]
			row := reviewAt(int64(i+1), owner, state, reviewed, int64(10000+rng.IntN(35)))
			if state == "PENDING" {
				row.Submitted = nil
			}
			if owner == testUser && row.Submitted != nil {
				eligible = append(eligible, row)
			}
			records = append(records, row)
		}
		slices.SortFunc(eligible, func(a, b reviewRecord) int {
			if !a.Submitted.Equal(*b.Submitted) {
				return b.Submitted.Compare(*a.Submitted)
			}
			return int(b.ID - a.ID)
		})
		for range 2 {
			rng.Shuffle(n, func(i, j int) { records[i], records[j] = records[j], records[i] })
			a := comparisonAPI(t)
			a.records = records
			r := a.run(reviewArgs)
			observed[r.Outcome] = true
			if len(a.calls) > 15 {
				t.Fatalf("unbounded read %d", len(a.calls))
			}
			switch {
			case n > 500:
				if r.Outcome != historyLimited || r.ReviewCoverage || r.Review != nil || r.Comparison != nil || len(a.calls) != 6 {
					t.Fatal(round, r)
				}
			case len(eligible) == 0:
				if r.Outcome != noSubmission || !r.ReviewCoverage || r.Review != nil || r.Scanned != n {
					t.Fatal(round, r)
				}
			default:
				if r.Outcome != forwardChanges || !r.ReviewCoverage || r.Review == nil || r.Review.ID != eligible[0].ID || r.Scanned != n {
					t.Fatal(round, r)
				}
			}
		}
	}
	for _, key := range []reviewOutcome{historyLimited, noSubmission, forwardChanges} {
		if !observed[key] {
			t.Fatal("missing outcome", key)
		}
	}
}
