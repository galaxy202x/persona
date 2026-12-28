package relay

import (
	"context"
	"errors"
	"maps"
	"testing"
)

func enqueue(p *post, to string, n note, must bool) (int, error) {
	r, b := p.receiver(to)
	return Enqueue(context.Background(), r, b, arriving(n), must)
}

// What a failed save leaves is the caller's choice: must gives the message back, best effort keeps it for a later save.
func TestEnqueueFailedSave(t *testing.T) {
	const before, with = "a:first(x) k=told", "a:first(x) a:new(k)"
	for _, tc := range []struct {
		name, fault  string
		must         bool
		memory, disk string
		waiting      int
		failed       bool
	}{
		{"saved", "", true, with, with, 2, false},
		{"saved, best effort", "", false, with, with, 2, false},
		{"refused", refused, true, before, before, 0, true},
		{"refused, best effort", refused, false, with, before, 2, false},
		{"stored, answer lost", unheard, true, before, with, 0, true},
		{"stored, answer lost, best effort", unheard, false, with, with, 2, false},
		{"stopped before", gone, true, before, before, 0, true},
		{"stopped after", after, true, before, with, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPost(&mail{queues: map[string][]note{"a": {{id: "first", says: "x"}}}, entries: map[string]string{"k": "told"}})
			p.fault = tc.fault
			waiting, err := enqueue(p, "a", note{id: "new", says: "k"}, tc.must)
			if waiting != tc.waiting || (err != nil) != tc.failed {
				t.Errorf("%d wait, %v", waiting, err)
			}
			p.want(t, tc.memory, tc.disk)
			if later := tc.fault != "" && !tc.must; (p.later == 1) != later {
				t.Errorf("%d later saves", p.later)
			}
			// The message and its entry change together: never both, never neither.
			if next := p.restarted(); (next.disk.String() == with) == (next.disk.String() == before) {
				t.Errorf("a new process finds %q", next.disk)
			}
		})
	}
	p := newPost(&mail{})
	p.unread = true
	if _, err := enqueue(p, "a", note{id: "new"}, false); !errors.Is(err, ErrUnreadable) || p.saves != 0 {
		t.Errorf("with an unreadable state: %v, %d saves", err, p.saves)
	}
}

func TestEnqueuePlace(t *testing.T) {
	for _, tc := range []struct {
		name    string
		queue   []note
		sending bool
		in      note
		want    string
	}{
		{"joins one of the same reason", []note{{id: "a", says: "x"}, {id: "b", says: "y"}}, false, note{id: "n", says: "x"}, "a+n b"},
		{"not the one being sent", []note{{id: "a", says: "x"}}, true, note{id: "n", says: "x"}, "a n"},
		{"the next one instead", []note{{id: "a", says: "x"}, {id: "b", says: "x"}}, true, note{id: "n", says: "x"}, "a b+n"},
		{"not a tried one", []note{{id: "a", says: "x", tried: true}}, false, note{id: "n", says: "x"}, "a n"},
		{"apart from its own ID", []note{{id: "n"}}, false, note{id: "n"}, "n n'"},
		{"ahead of a lower tier", []note{{id: "a", tier: 2}, {id: "b", tier: 2}}, false, note{id: "n", tier: 1}, "n a b"},
		{"behind the one being sent", []note{{id: "a", tier: 2}, {id: "b", tier: 2}}, true, note{id: "n", tier: 1}, "a n b"},
		{"behind a tried one", []note{{id: "a", tier: 2, tried: true}}, false, note{id: "n", tier: 1}, "a n"},
		{"last of its tier", []note{{id: "a", tier: 1}, {id: "b", tier: 2}}, false, note{id: "n", tier: 1}, "a n b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPost(&mail{queues: map[string][]note{"to": tc.queue}})
			p.sending["to"] = tc.sending
			if n, err := enqueue(p, "to", tc.in, true); err != nil || n != len(p.disk.queues["to"]) {
				t.Fatalf("%d wait, %v", n, err)
			}
			if got := ids(p.disk.queues["to"]); got != tc.want {
				t.Errorf("queue %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEnqueueOnce(t *testing.T) {
	once := func(p *post, n note) (saved, added bool) {
		r, _ := p.receiver("a")
		return r.EnqueueOnce(context.Background(), n)
	}
	p := newPost(&mail{queues: map[string][]note{"a": {{id: "sent", tier: 2}, {id: "low", tier: 2}}}})
	p.sending["a"] = true
	if saved, added := once(p, note{id: "n", tier: 1}); !saved || !added {
		t.Fatalf("saved %v, added %v", saved, added)
	}
	p.want(t, "a:sent() a:n() a:low()", "a:sent() a:n() a:low()")
	if saved, added := once(p, note{id: "n"}); !saved || added || p.saves != 1 {
		t.Errorf("a second time: saved %v, added %v, %d saves", saved, added, p.saves)
	}
	for _, fault := range []string{refused, gone} {
		p := newPost(&mail{})
		p.fault = fault
		if saved, added := once(p, note{id: "n"}); saved || added {
			t.Errorf("%s: saved %v, added %v", fault, saved, added)
		}
		p.want(t, "", "")
	}
	// The answer to the save is lost: the caller tries again and there is still one.
	p = newPost(&mail{})
	p.fault = unheard
	if saved, _ := once(p, note{id: "n"}); saved {
		t.Error("an unknown save counts as saved")
	}
	if saved, _ := once(p, note{id: "n"}); !saved || p.disk.String() != "a:n()" {
		t.Errorf("tried again: saved %v, stored %q", saved, p.disk)
	}
	if saved, added := once(p.restarted(), note{id: "n"}); !saved || added {
		t.Errorf("in the next process: saved %v, added %v", saved, added)
	}
	p = newPost(&mail{})
	p.unread = true
	if saved, _ := once(p, note{id: "n"}); saved {
		t.Error("saved into a state nobody can read")
	}
}

// A message and the note its feature makes of it are saved together, or neither is.
func TestEnqueueNoted(t *testing.T) {
	noted := func(p *post) (bool, error) {
		r, _ := p.receiver("a")
		return EnqueueNoted(context.Background(), r, Record[string](p), func(entries map[string]string, _ []note) (map[string]string, note, bool, bool) {
			if entries["seen"] != "" {
				return nil, note{}, false, false
			}
			next := maps.Clone(entries)
			next["seen"] = "once"
			delete(entries, "old") // what it is given is its own
			return next, note{id: "n"}, true, true
		})
	}
	const before, with = "a:first() old=1", "a:first() a:n() old=1 seen=once"
	start := func() *post {
		return newPost(&mail{queues: map[string][]note{"a": {{id: "first"}}}, entries: map[string]string{"old": "1"}})
	}
	for fault, disk := range map[string]string{refused: before, gone: before, unheard: with, after: with} {
		p := start()
		p.fault = fault
		if ok, err := noted(p); ok || err == nil {
			t.Errorf("%s: %v, %v", fault, ok, err)
		}
		p.want(t, before, disk)
		ok, err := noted(p.restarted())
		if err != nil || ok != (disk == before) || p.disk.String() != with {
			t.Errorf("%s: the next process: %v, %v, stored %q", fault, ok, err, p.disk)
		}
	}
	p := start()
	if ok, err := noted(p); !ok || err != nil || p.saves != 1 {
		t.Errorf("%v, %v, %d saves", ok, err, p.saves)
	}
	p.want(t, with, with)
	if ok, err := noted(p); ok || err != nil || p.saves != 1 {
		t.Errorf("a second time: %v, %v, %d saves", ok, err, p.saves)
	}
	p.unread, p.loaded = true, false
	if _, err := noted(p); !errors.Is(err, ErrUnreadable) {
		t.Errorf("with an unreadable state: %v", err)
	}
}
