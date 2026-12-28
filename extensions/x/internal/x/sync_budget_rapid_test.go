package x

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type closeHookBody struct {
	io.Reader
	onClose func()
}

func (b *closeHookBody) Close() error {
	if b.onClose != nil {
		b.onClose()
	}
	return nil
}

// TestSyncListSettlesBudgetAtomically reproduces the unlocked window in syncList where
// c.reserved was decremented before c.spendLocked recorded the page cost, allowing a
// concurrent read tool to overspend daily_post_budget.
func TestSyncListSettlesBudgetAtomically(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	listBody := `{"data":[{"id":"100","author_id":"1","text":"hi","created_at":"2026-12-18T11:00:00Z"}],"includes":{"tweets":[{"id":"101","author_id":"2","text":"ref","created_at":"2026-12-18T10:00:00Z"}],"users":[{"id":"1","username":"a","name":"A"},{"id":"2","username":"b","name":"B"},{"id":"3","username":"c","name":"C"}]},"meta":{"newest_id":"100","oldest_id":"100","result_count":1}}`
	postBody := `{"data":{"id":"999","author_id":"9","text":"one","created_at":"2026-12-18T11:30:00Z"},"includes":{"users":[{"id":"9","username":"z","name":"Z"}]}}`

	for trial := range 200 {
		budget := perPostWorst // fits one list page, leaving no room for a second paid read
		c := New(Settings{DailyPostBudget: &budget}, Options{
			Base:    "https://api.test",
			DataDir: t.TempDir(),
			Now:     func() time.Time { return now },
		})
		k := Keys{APIKey: "k", APISecret: "s", AccessToken: "t", AccessTokenSecret: "ts"}
		c.keys = k
		c.me = Account{ID: "42", Username: "me", Name: "Me"}

		var postCalls atomic.Int32
		ready := make(chan struct{})
		var closeOnce sync.Once

		c.api.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hdr := http.Header{"Content-Type": []string{"application/json"}}
			if strings.HasPrefix(r.URL.Path, "/2/lists/") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     hdr,
					Body: &closeHookBody{
						Reader: strings.NewReader(listBody),
						onClose: func() {
							// Runs at api.getOnce return, immediately before syncList settles the reservation.
							closeOnce.Do(func() { close(ready) })
							runtime.Gosched()
						},
					},
				}, nil
			}
			postCalls.Add(1)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader(postBody)),
			}, nil
		})}

		var wg sync.WaitGroup
		const racers = 6
		wg.Add(racers)
		for range racers {
			go func() {
				defer wg.Done()
				<-ready
				_, _ = c.Call(context.Background(), "x_post", json.RawMessage(`{"id":"999"}`))
			}()
		}

		if err := c.syncList(context.Background(), k, "777", c.gen); err != nil {
			t.Fatalf("trial %d: syncList failed: %v", trial, err)
		}
		wg.Wait()

		used, limit := c.Budget()
		if used > limit || postCalls.Load() > 0 {
			t.Fatalf("trial %d: budget overspent across syncList settlement: used=%d limit=%d extra_post_calls=%d", trial, used, limit, postCalls.Load())
		}
		c.mu.Lock()
		reserved := c.reserved
		c.mu.Unlock()
		if reserved != 0 {
			t.Fatalf("trial %d: leaked reservation %d", trial, reserved)
		}
	}
}

// TestSyncListBudgetInvariantRapid checks that concurrent syncList pages (including
// errors and sign-out generation bumps) and x_post calls never exceed daily_post_budget
// or leave reservations negative/leaked.
func TestSyncListBudgetInvariantRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
		budget := rapid.IntRange(perPostWorst, 4*perPostWorst).Draw(rt, "budget")
		listFails := rapid.Bool().Draw(rt, "listFails")
		signOutDuring := rapid.Bool().Draw(rt, "signOutDuring")
		extraUsers := rapid.IntRange(0, 3).Draw(rt, "extraUsers")
		racerCount := rapid.IntRange(1, 4).Draw(rt, "racerCount")

		var usersJSON []string
		usersJSON = append(usersJSON, `{"id":"1","username":"a","name":"A"}`)
		for i := range extraUsers {
			usersJSON = append(usersJSON, fmt.Sprintf(`{"id":"%d","username":"u%d","name":"U%d"}`, i+2, i+2, i+2))
		}
		listBody := fmt.Sprintf(
			`{"data":[{"id":"100","author_id":"1","text":"hi","created_at":"2026-12-18T11:00:00Z"}],"includes":{"users":[%s]},"meta":{"newest_id":"100","oldest_id":"100","result_count":1}}`,
			strings.Join(usersJSON, ","),
		)
		postBody := `{"data":{"id":"999","author_id":"9","text":"one","created_at":"2026-12-18T11:30:00Z"},"includes":{"users":[{"id":"9","username":"z","name":"Z"}]}}`

		c := New(Settings{DailyPostBudget: &budget}, Options{
			Base:    "https://api.test",
			DataDir: t.TempDir(),
			Now:     func() time.Time { return now },
		})
		k := Keys{APIKey: "k", APISecret: "s", AccessToken: "t", AccessTokenSecret: "ts"}
		c.keys = k
		c.me = Account{ID: "42", Username: "me", Name: "Me"}

		ready := make(chan struct{})
		var closeOnce sync.Once
		c.api.http = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hdr := http.Header{"Content-Type": []string{"application/json"}}
			if strings.HasPrefix(r.URL.Path, "/2/lists/") {
				if listFails {
					closeOnce.Do(func() { close(ready) })
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     hdr,
						Body:       io.NopCloser(strings.NewReader(`{"title":"err"}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     hdr,
					Body: &closeHookBody{
						Reader: strings.NewReader(listBody),
						onClose: func() {
							if signOutDuring {
								c.mu.Lock()
								c.gen++
								c.mu.Unlock()
							}
							closeOnce.Do(func() { close(ready) })
							runtime.Gosched()
						},
					},
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader(postBody)),
			}, nil
		})}

		var wg sync.WaitGroup
		wg.Add(racerCount)
		for range racerCount {
			go func() {
				defer wg.Done()
				<-ready
				_, _ = c.Call(context.Background(), "x_post", json.RawMessage(`{"id":"999"}`))
			}()
		}

		gen := c.gen
		err := c.syncList(context.Background(), k, "777", gen)
		closeOnce.Do(func() { close(ready) })
		wg.Wait()

		if signOutDuring && !listFails && err != errSignedOut {
			rt.Fatalf("expected errSignedOut when generation bumped mid-sync, got %v", err)
		}
		used, limit := c.Budget()
		if used > limit {
			rt.Fatalf("budget exceeded: used=%d limit=%d", used, limit)
		}
		c.mu.Lock()
		reserved := c.reserved
		c.mu.Unlock()
		if reserved != 0 {
			rt.Fatalf("reservation leaked or negative: reserved=%d", reserved)
		}
	})
}
