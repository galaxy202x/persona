package relay

import (
	"context"
	"errors"
	"testing"
)

func TestCommitRouteAppendsAndSaves(t *testing.T) {
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "old"}}}})
	restored := 0
	ok, err := CommitRoute(context.Background(), p, p,
		func(map[string][]note) (string, note, bool) { return "a", note{id: "new"}, true },
		func() { restored++ })
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	p.want(t, "a:old() a:new()", "a:old() a:new()")
	if restored != 0 {
		t.Fatal("restore ran after a successful save")
	}
}

func TestCommitRouteSaveFailureRestoresQueueAndRoute(t *testing.T) {
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "old"}}}})
	p.fault = refused
	restored := 0
	ok, err := CommitRoute(context.Background(), p, p,
		func(map[string][]note) (string, note, bool) { return "a", note{id: "new"}, true },
		func() { restored++ })
	if !errors.Is(err, errWrite) || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	p.want(t, "a:old()", "a:old()")
	if restored != 1 {
		t.Fatalf("restore ran %d times, want 1", restored)
	}
}

func TestCommitRouteAnswerLostRestoresMemory(t *testing.T) {
	// The write reached disk but the answer was lost: the operation reports the error and puts memory back, so the
	// caller retries; the stored copy is the same append and a retry does not duplicate it.
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "old"}}}})
	p.fault = unheard
	ok, err := CommitRoute(context.Background(), p, p,
		func(map[string][]note) (string, note, bool) { return "a", note{id: "new"}, true }, nil)
	if err == nil || ok {
		t.Fatalf("ok=%v err=%v, want the lost answer reported", ok, err)
	}
	if got := p.now.String(); got != "a:old()" {
		t.Fatalf("memory after a lost answer %q, want the pre-commit queue", got)
	}
	if got := p.disk.String(); got != "a:old() a:new()" {
		t.Fatalf("the write that reached disk is %q", got)
	}
}

func TestCommitRouteDeclinedChangesNothing(t *testing.T) {
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "old"}}}})
	restored := 0
	ok, err := CommitRoute(context.Background(), p, p,
		func(map[string][]note) (string, note, bool) { return "a", note{}, false },
		func() { restored++ })
	if err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	p.want(t, "a:old()", "a:old()")
	if restored != 0 || p.saves != 0 {
		t.Fatalf("declined restore=%d saves=%d", restored, p.saves)
	}
}

func TestCommitRouteUnreadable(t *testing.T) {
	p := newPost(&mail{})
	p.unread = true
	called := false
	if _, err := CommitRoute(context.Background(), p, p,
		func(map[string][]note) (string, note, bool) { called = true; return "a", note{}, true }, nil); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("err=%v", err)
	}
	if called {
		t.Fatal("choice ran on an unreadable state")
	}
}

func TestDropRemovesMatchesBestEffort(t *testing.T) {
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "keep"}, {id: "gone"}, {id: "also"}}}})
	Drop(context.Background(), p, p, "a", func(n note) bool { return n.id == "gone" })
	p.want(t, "a:keep() a:also()", "a:keep() a:also()")
	if p.later != 0 {
		t.Fatal("a successful best-effort save scheduled a later write")
	}
}

func TestDropSaveFailureKeepsInMemoryAndSchedulesLater(t *testing.T) {
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "gone"}, {id: "keep"}}}})
	p.fault = refused
	Drop(context.Background(), p, p, "a", func(n note) bool { return n.id == "gone" })
	if got := p.now.String(); got != "a:keep()" {
		t.Fatalf("in memory %q", got)
	}
	if p.later != 1 {
		t.Fatalf("later saves=%d want 1", p.later)
	}
}

func TestCommitRouteLeavesSendingHeadUntouched(t *testing.T) {
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "head", says: "x"}, {id: "wait"}}}})
	p.sending["a"] = true
	ok, err := CommitRoute(context.Background(), p, p,
		func(q map[string][]note) (string, note, bool) { return "a", note{id: "new"}, true }, nil)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	got := p.now.queues["a"]
	if len(got) != 3 || got[0].id != "head" || got[1].id != "wait" || got[2].id != "new" {
		t.Fatalf("the sending head and its order changed: %+v", got)
	}
}

func TestDropNoMatchWritesNothing(t *testing.T) {
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "keep"}}}})
	Drop(context.Background(), p, p, "a", func(n note) bool { return false })
	if p.saves != 0 || p.later != 0 {
		t.Fatalf("saves=%d later=%d", p.saves, p.later)
	}
}
