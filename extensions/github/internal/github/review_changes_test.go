package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
	"github.com/nwverse/persona-extensions/extensions/github/internal/readtools"
)

const (
	comparisonArgs = `{"repo":"example-org/example-repo","number":17}`
	comparisonRepo = "/repos/example-org/example-repo"
	comparisonPull = comparisonRepo + "/pulls/17"
)

func serveReviewComparison(t *testing.T, interrupt func(*Connector, int) int) (*Connector, *machine, *atomic.Int32) {
	t.Helper()
	m := &machine{tokens: []string{oldToken, newToken}}
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Computer", m.fetch)
	c.scopesKnown = true
	c.scopes = []string{"notifications"}
	var calls atomic.Int32
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+oldToken {
			t.Error("unexpected method or credential")
			w.WriteHeader(403)
			return
		}
		n := int(calls.Add(1))
		if interrupt != nil {
			if code := interrupt(c, n); code != 0 {
				w.WriteHeader(code)
				fmt.Fprint(w, `{"message":"private response body"}`)
				return
			}
		}
		switch r.URL.RequestURI() {
		case "/user":
			fmt.Fprint(w, `{"id":81,"login":"private-login"}`)
		case comparisonPull:
			fmt.Fprintf(w, `{"id":109,"number":17,"head":{"sha":%q},"base":{"repo":{"full_name":"example-org/example-repo"}},"body":"private description"}`, head)
		case comparisonPull + "/reviews?per_page=100&page=1":
			fmt.Fprintf(w, `[{"id":32,"user":{"id":81},"commit_id":%q,"state":"COMMENTED","submitted_at":"2026-06-16T14:52:01Z","body":"private feedback"}]`, base)
		case comparisonRepo + "/compare/" + base + "..." + head + "?per_page=1&page=1":
			fmt.Fprintf(w, `{"status":"ahead","base_commit":{"sha":%q},"merge_base_commit":{"sha":%q},"ahead_by":1,"behind_by":0,"files":[
    {"filename":"src/new.go","previous_filename":"src/old.go","status":"renamed","additions":4,"deletions":3,"patch":"@@ private patch @@"}]}`, base, base)
		default:
			t.Errorf("unexpected API path %q", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	c.api = srv.URL
	return c, m, &calls
}

func runComparison(ctx context.Context, c *Connector, catalog bool, raw string) (string, error) {
	if catalog {
		return c.CatalogCall(ctx, "review_changes", json.RawMessage(raw))
	}
	return c.Call(ctx, readtools.ReviewChangesTool, json.RawMessage(raw))
}

func TestReviewComparisonModelAndCatalogUseIdenticalReads(t *testing.T) {
	c, _, calls := serveReviewComparison(t, nil)
	if len(c.Actions()) != 0 {
		t.Fatal("read-only fixture gained write access")
	}
	for _, query := range []string{
		comparisonArgs,
		fmt.Sprintf(`{"repo":"example-org/example-repo","number":17,"path":"src/old.go","review_id":32,"head":%q}`, strings.Repeat("b", 40)),
	} {
		text, err := runComparison(t.Context(), c, false, query)
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := runComparison(t.Context(), c, true, query)
		if err != nil || catalog != text || !json.Valid([]byte(catalog)) {
			t.Fatalf("different catalog response %v", err)
		}
		for _, private := range []string{"private description", "private-login", "private feedback", oldToken, newToken} {
			if strings.Contains(text, private) {
				t.Fatal("unrequested field in comparison")
			}
		}
		if strings.Contains(text, "private patch") != (query != comparisonArgs) {
			t.Fatal("wrong patch selection")
		}
		mustContain(t, text, `"outcome":"changes"`, `"review_id":32`, `"previous_path":"src/old.go"`)
	}
	if calls.Load() != 28 {
		t.Fatal(calls.Load())
	}
	for _, name := range []string{"review", "review_changes/../review", "review_changes_v2", "github_review_changes"} {
		_, err := c.CatalogCall(t.Context(), name, json.RawMessage(comparisonArgs))
		if !errors.Is(err, connector.ErrUnknownCatalogTool) {
			t.Fatal(name, err)
		}
	}
	if calls.Load() != 28 {
		t.Fatal("unrecognized tool was sent")
	}
}

func TestReviewComparisonFencesEveryIdentityTransition(t *testing.T) {
	for _, catalog := range []bool{false, true} {
		for step := 1; step <= 7; step++ {
			for _, change := range []string{"epoch", "credential", "unauthorized"} {
				c, m, calls := serveReviewComparison(t, func(c *Connector, n int) int {
					if n != step {
						return 0
					}
					switch change {
					case "epoch":
						c.resetAuthState()
					case "credential":
						c.mu.Lock()
						c.token = newToken
						c.mu.Unlock()
					case "unauthorized":
						return 401
					}
					return 0
				})
				out, err := runComparison(t.Context(), c, catalog, comparisonArgs)
				if out != "" || !errors.Is(err, ErrAccountChanged) || int(calls.Load()) != step {
					t.Fatalf("step %d %s catalog=%t, err=%v returned=%d calls=%d", step, change, catalog, err, len(out), calls.Load())
				}
				if change == "unauthorized" && m.fetched != 2 {
					t.Fatal("new sign-in was not fetched")
				}
			}
		}
	}
}

func TestReviewComparisonRejectsStaleEpochAndInvalidInputWithoutAnAPIRequest(t *testing.T) {
	for _, catalog := range []bool{false, true} {
		c, m, calls := serveReviewComparison(t, nil)
		stale := WithAuthEpoch(t.Context(), c.AuthEpoch())
		c.resetAuthState()
		if out, err := runComparison(stale, c, catalog, comparisonArgs); !errors.Is(err, ErrAccountChanged) || out != "" {
			t.Fatal(err)
		}
		for _, args := range []string{
			`{"repo":"../protected","number":17}`, `{"repo":"sample/repo","number":17,"path":"secret"}`,
			`{"repo":"sample/repo","number":17,"review_id":32}`, `{"repo":"sample/repo","number":17,"path":null}`,
		} {
			if got, err := runComparison(t.Context(), c, catalog, args); err == nil || got != "" || strings.Contains(err.Error(), "secret") {
				t.Fatal(err)
			}
		}
		if m.fetched != 0 || calls.Load() != 0 {
			t.Fatal("read before validation")
		}
	}
}

func TestComparisonDenialNeverExposesRemoteMessage(t *testing.T) {
	c, _, _ := serveReviewComparison(t, func(_ *Connector, n int) int {
		if n == 4 {
			return 403
		}
		return 0
	})
	out, err := runComparison(t.Context(), c, false, comparisonArgs)
	if err == nil || out != "" || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "example-repo") {
		t.Fatal(err)
	}
}
