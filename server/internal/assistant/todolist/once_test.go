package todolist_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
)

// A list whose rows changed was checked first: what the check worked out is given to the build, and worked out again at
// the next read. Nothing is given on after a write of this process, nor of work that failed or is incomplete. That holds
// for both kinds of kept list.
func TestCheckAndBuildShareWhatIsWorkedOutOnce(t *testing.T) {
	for _, kind := range []string{"projection", "reply"} {
		t.Run(kind, func(t *testing.T) {
			version := projectionVersion("1")
			writes := uint64(1)
			source := todolist.NewSource(&version, false, time.Now, func() todolist.Version { return todolist.NewVersion(writes, 1, 1, "") })
			offer, worked, incomplete, failed, written := "first", 0, false, false, false
			ask := func(ctx context.Context) string {
				return todolist.Once(ctx, "offer", func() (string, bool) {
					worked++
					if incomplete {
						todolist.RejectInput(ctx)
					}
					if written { // while the first work goes on
						writes, written = writes+1, false
					}
					return offer, !failed
				})
			}
			build := func(ctx context.Context) string {
				answer := ask(ctx)
				todolist.ObserveInput(ctx, answer, ask)
				return answer
			}
			var projection todolist.Projection[string]
			var replies todolist.FlightCache[string]
			read := func() string {
				if kind == "projection" {
					answer, err := projection.Read(t.Context(), source, "all", func(ctx context.Context) (string, error) { return build(ctx), nil })
					if err != nil {
						t.Fatal(err)
					}
					return answer
				}
				w := httptest.NewRecorder()
				source.Serve(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), "full", false, replies.Stats(), t.Logf,
					func(ctx context.Context) (*todolist.Reply, func(*todolist.Reply)) { return replies.Begin(ctx, "all") },
					func(w http.ResponseWriter, ctx context.Context) { _, _ = w.Write([]byte(build(ctx))) })
				return w.Body.String()
			}
			for _, step := range []struct {
				what   string
				before func()
				answer string
				worked int
			}{
				{"nothing kept", func() {}, "first", 1},
				{"checked, and it holds", func() {}, "first", 1},
				{"checked, and a row changed", func() { version = "2" }, "first", 1},
				{"checked, and the offer changed", func() { offer = "second" }, "second", 1},
				{"checked, and both changed", func() { offer, version = "third", "3" }, "third", 1},
				{"checked again, and it holds", func() {}, "third", 1},
				{"checked, and this process wrote meanwhile", func() { written = true }, "third", 2},
				{"checked after it, and it holds", func() {}, "third", 1},
				{"checked, which failed, and a row changed", func() { failed, version = true, "4" }, "third", 2},
				{"checked, incomplete", func() { failed, incomplete = false, true }, "third", 2},
				{"complete again, nothing kept", func() { incomplete = false }, "third", 1},
				{"checked at last, and it holds", func() {}, "third", 1},
			} {
				step.before()
				worked = 0
				if answer := read(); answer != step.answer || worked != step.worked {
					t.Errorf("%s: %q worked out %d times, want %q and %d", step.what, answer, worked, step.answer, step.worked)
				}
			}
		})
	}
}

// Outside a read of a kept list, and under another name, the work is done each time.
func TestOnceElsewhereIsTheWork(t *testing.T) {
	var done []string
	for _, name := range []string{"one", "one", "two"} {
		todolist.Once(t.Context(), name, func() (*string, bool) { done = append(done, name); return nil, true })
	}
	if !reflect.DeepEqual(done, []string{"one", "one", "two"}) {
		t.Errorf("done %q", done)
	}
	version := projectionVersion("1")
	var projection todolist.Projection[int]
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version { return todolist.NewVersion(1, 1, 1, "") })
	count := 0
	got, err := projection.Read(t.Context(), source, "", func(ctx context.Context) (int, error) {
		for _, name := range []string{"one", "two", "one"} {
			if v := todolist.Once(ctx, name, func() (*string, bool) { count++; return nil, true }); v != nil {
				t.Errorf("%s answers %v, want nil", name, v)
			}
		}
		return count, nil
	})
	if err != nil || got != 2 {
		t.Errorf("two names worked out %d times, %v", got, err)
	}
}

func TestOversizedListRevalidatesWithinCacheBudget(t *testing.T) {
	version := projectionVersion("1")
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version { return todolist.NewVersion(1, 1, 1, "") })
	var replies todolist.FlightCache[string]
	body := bytes.Repeat([]byte("x"), todolist.MaxResponseBytes+1)
	builds := 0
	read := func(tag string, want int) string {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		if tag != "" {
			r.Header.Set("If-None-Match", tag)
		}
		w := httptest.NewRecorder()
		source.Serve(w, r, "full", true, replies.Stats(), t.Logf,
			func(ctx context.Context) (*todolist.Reply, func(*todolist.Reply)) { return replies.Begin(ctx, "all") },
			func(w http.ResponseWriter, _ context.Context) { builds++; _, _ = w.Write(body) })
		if w.Code != want || (want == 200 && !bytes.Equal(body, w.Body.Bytes())) || (want == 304 && w.Body.Len() != 0) {
			t.Fatalf("response %d, %d bytes", w.Code, w.Body.Len())
		}
		return w.Header().Get("ETag")
	}
	tag := read("", 200)
	if tag != todolist.ETag(body) {
		t.Fatal("missing validator for compressible list")
	}
	read("", 200)
	read(tag, 304)
	if builds != 1 {
		t.Fatalf("built %d times", builds)
	}
	version = "2"
	body[0] = 'y'
	if read(tag, 200) == tag || builds != 2 {
		t.Fatal("stale oversized reply")
	}
}
