package todolist_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestConcurrentPageReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		version := projectionVersion("a")
		source := todolist.NewSource(&version, false, time.Now, func() todolist.Version {
			return todolist.NewVersion(1, 1, 1, "")
		})
		var projection todolist.Projection[string]
		ctx := i18n.With(context.Background(), i18n.En)
		token := projection.PinCursor(ctx, source, "owner", "old", "old", 3)
		release := make(chan struct{})
		var builds atomic.Int32
		read := func(ctx context.Context, query, label string, match func(string) bool) <-chan string {
			result := make(chan string, 1)
			go func() {
				val, _, _, err := projection.ReadOrCursor(ctx, source, "", query, match, func(v string) string { return v }, lenString, func(ctx context.Context) (string, error) {
					builds.Add(1)
					todolist.RejectInput(ctx) // This snapshot must never survive the flight.
					<-release
					return label, nil
				})
				if err != nil {
					result <- err.Error()
					return
				}
				result <- val
			}()
			if label == "first" || label == "duplicate" || label == "detail" {
				synctest.Wait()
			}
			return result
		}
		first := read(ctx, "owner", "first", nil)
		duplicate := read(ctx, "owner", "duplicate", nil)
		cursor := make(chan string, 1)
		go func() { val, _ := projection.ReadCursor(ctx, source, token, "owner", nil); cursor <- val }()
		synctest.Wait()
		select {
		case v := <-cursor:
			if v != "old" {
				t.Errorf("pinned value %q", v)
			}
		default:
			t.Error("cursor blocked behind page build")
		}
		detailed := read(ctx, "owner", "detail", func(s string) bool { return s == "detail" })
		version = "b"
		other := read(ctx, "public", "other", nil)
		newer := read(ctx, "owner", "newer", nil)
		close(release)
		synctest.Wait()
		for ch, want := range map[<-chan string]string{first: "first", duplicate: "first", other: "other", detailed: "detail", newer: "newer", read(ctx, "owner", "fresh", nil): "fresh"} {
			if v := <-ch; v != want {
				t.Errorf("got %q, want %q", v, want)
			}
		}
		if builds.Load() != 5 {
			t.Errorf("got %d builds, want 5", builds.Load())
		}
	})
}

func lenString(s string) int { return len(s) }

func TestPageBuildsSeparateScopesAndBoundWork(t *testing.T) {
	version := projectionVersion("a")
	source := todolist.NewSource(&version, false, time.Now, func() todolist.Version { return todolist.NewVersion(1, 1, 1, "") })
	var cache todolist.Projection[string]
	started := make(chan string, 4)
	stop := make(chan struct{})
	defer close(stop)
	run := func(ctx context.Context, key string) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, _, _, err := cache.ReadOrCursor(ctx, source, "", key, nil, func(v string) string { return v }, lenString, func(ctx context.Context) (string, error) {
				started <- key
				select {
				case <-stop:
					return key, nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			})
			done <- err
		}()
		return done
	}
	for _, k := range []string{"owner", "conversation"} {
		run(t.Context(), k)
		select {
		case got := <-started:
			if got != k {
				t.Fatalf("building %q, want %q", got, k)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s blocked behind an unrelated rebuild", k)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	third := run(ctx, "other")
	select {
	case k := <-started:
		t.Fatalf("started a third build: %s", k)
	case <-time.After(30 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-third:
		if err != context.Canceled {
			t.Fatalf("canceled page returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled page still waiting for a slot")
	}
}
