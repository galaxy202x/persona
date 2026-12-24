package phonetools

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var idleSendCheck = assistantwire.MCPToolsQuery{SessionID: "chat", Assistant: true, CatalogOnly: true, IdleSendCheck: true}

// phoneHub answers phone.tools: every request counts, those it fails included.
type phoneHub struct {
	asked int
	down  bool
	tools []string
	hold  chan struct{} // when set, an answer waits for it
}

// list is one listing for q, its tools by name.
func (h *phoneHub) list(k *Cache, q assistantwire.MCPToolsQuery) []string {
	tools := k.List(ForQuery(context.Background(), q), 3, 500*time.Millisecond, func(_ context.Context, out any) error {
		h.asked++
		tools, down, hold := h.tools, h.down, h.hold
		if hold != nil {
			<-hold
		}
		if down {
			return errors.New("the hub's link is down")
		}
		listed := []proto.Tool{}
		for _, name := range tools {
			listed = append(listed, proto.Tool{Name: name})
		}
		raw, err := json.Marshal(map[string]any{"tools": listed})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}, func(tools []proto.Tool) []proto.Tool { return tools }, func(string, ...any) {})
	if tools == nil {
		return nil
	}
	names := []string{}
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

// wantList lists for q and checks the tools and how often the hub was asked for them.
func (h *phoneHub) wantList(t *testing.T, k *Cache, q assistantwire.MCPToolsQuery, asked int, tools ...string) {
	t.Helper()
	before := h.asked
	if got := h.list(k, q); got == nil || !slices.Equal(got, tools) {
		t.Fatalf("listed %#v, want %v", got, tools)
	}
	if n := h.asked - before; n != asked {
		t.Fatalf("asked the hub %d times, want %d", n, asked)
	}
}

func TestIdleSendCheckTakesARecentList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
		h.wantList(t, k, idleSendCheck, 1, "phone_notify") // cold
		h.tools = []string{"phone_notify", "phone_reminders_create"}
		for range 10 {
			time.Sleep(recentFor / 10) // sleep-ok: the bubble's clock
			h.wantList(t, k, idleSendCheck, 0, "phone_notify")
		}
		time.Sleep(time.Nanosecond) // sleep-ok: the bubble's clock, taking the list did not renew it
		h.wantList(t, k, idleSendCheck, 1, "phone_notify", "phone_reminders_create")
		h.wantList(t, k, idleSendCheck, 0, "phone_notify", "phone_reminders_create")
	})
}

// Only the check before an idle send skips the hub: no other query does, though each one's answer is kept for it.
func TestOtherQueriesAlwaysAskTheHub(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*assistantwire.MCPToolsQuery)
	}{
		{"unmarked catalog check", func(q *assistantwire.MCPToolsQuery) { q.IdleSendCheck = false }},
		{"marked full list", func(q *assistantwire.MCPToolsQuery) { q.CatalogOnly = false }},
		{"marked watch", func(q *assistantwire.MCPToolsQuery) { q.Revision = "revision" }},
		{"tool watch", func(q *assistantwire.MCPToolsQuery) {
			q.IdleSendCheck, q.CatalogOnly, q.Revision = false, false, "revision"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k, h, q := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}, idleSendCheck
				tc.edit(&q)
				h.wantList(t, k, idleSendCheck, 1, "phone_notify")
				time.Sleep(recentFor - time.Second) // sleep-ok: the bubble's clock
				h.tools = nil
				h.wantList(t, k, q, 1)
				time.Sleep(recentFor - time.Second) // sleep-ok: the bubble's clock
				h.wantList(t, k, idleSendCheck, 0)
			})
		})
	}
}

func TestReconnectMakesTheKeptListOld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
		k.Reconnected() // the manager's first connection
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
		h.wantList(t, k, idleSendCheck, 0, "phone_notify")
		k.Reconnected()
		h.tools = []string{"phone_reminders_create"}
		h.wantList(t, k, idleSendCheck, 1, "phone_reminders_create")
		h.wantList(t, k, idleSendCheck, 0, "phone_reminders_create")

		k.Reconnected() // still the list for a hub that can't answer (#6422)
		h.down = true
		h.wantList(t, k, idleSendCheck, 3, "phone_reminders_create")
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 3, "phone_reminders_create")
	})
}

// A hub that can't answer is asked as often as before and does not make the list it last gave any newer.
func TestFailuresDoNotRenewTheKeptList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{down: true}
		if got := h.list(k, idleSendCheck); got != nil || h.asked != 3 {
			t.Fatalf("a hub that never answered: listed %v after %d requests, want none after 3", got, h.asked)
		}
		h.down, h.tools = false, []string{"phone_notify"}
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
		h.down = true
		time.Sleep(recentFor - time.Second) // sleep-ok: the bubble's clock, the failed listing takes the last second
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 3, "phone_notify")
		h.wantList(t, k, idleSendCheck, 0, "phone_notify")
		time.Sleep(time.Nanosecond) // sleep-ok: the bubble's clock
		h.wantList(t, k, idleSendCheck, 3, "phone_notify")
	})
}

func TestARecentEmptyListIsAList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
		h.tools = nil // every source was turned off
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 1)
		h.wantList(t, k, idleSendCheck, 0)
	})
}

// held starts a listing whose answer, tools, waits for the returned function.
func (h *phoneHub) held(k *Cache, tools ...string) (answer func()) {
	h.tools, h.hold = tools, make(chan struct{})
	hold, done := h.hold, make(chan struct{})
	go func() {
		defer close(done)
		h.list(k, assistantwire.MCPToolsQuery{})
	}()
	synctest.Wait()
	h.hold = nil
	return func() { close(hold); <-done }
}

func TestLateAnswerKeepsTheNewerList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{}
		answer := h.held(k, "phone_notify")
		h.tools = []string{"phone_reminders_create"}
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 1, "phone_reminders_create")
		answer()
		h.wantList(t, k, idleSendCheck, 0, "phone_reminders_create")
		h.down = true
		h.wantList(t, k, assistantwire.MCPToolsQuery{}, 3, "phone_reminders_create")
	})
}

// An answer to a request from before a reconnect is the best list there is while the hub can't answer, but not recent.
func TestLateAnswerOfAnEarlierConnectionIsNotRecent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{}
		answer := h.held(k, "phone_notify")
		k.Reconnected()
		answer()
		h.down = true
		h.wantList(t, k, idleSendCheck, 3, "phone_notify")
		h.down, h.tools = false, []string{"phone_reminders_create"}
		h.wantList(t, k, idleSendCheck, 1, "phone_reminders_create")
	})
}

// A list is as old as its request: the hub may have made it any time since.
func TestSlowAnswerAgesFromItsRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{}
		answer := h.held(k, "phone_notify")
		time.Sleep(recentFor) // sleep-ok: the bubble's clock
		answer()
		h.wantList(t, k, idleSendCheck, 0, "phone_notify")
		time.Sleep(time.Nanosecond) // sleep-ok: the bubble's clock
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
	})
}

// The list ages by the clock that says more: the monotonic one stands still while the computer sleeps, and the wall
// clock can be set back. synctest has no monotonic clock, so this runs on the real ones.
func TestKeptListAgesByBothClocks(t *testing.T) {
	k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
	h.wantList(t, k, idleSendCheck, 1, "phone_notify")
	h.wantList(t, k, idleSendCheck, 0, "phone_notify")
	if k.at == k.at.Round(0) || k.wall != k.wall.Round(0) { // Round strips the monotonic reading
		t.Fatalf("want a monotonic and a wall clock time, got %v and %v", k.at, k.wall)
	}

	k.wall = k.wall.Add(-time.Hour) // asleep for an hour
	h.wantList(t, k, idleSendCheck, 1, "phone_notify")
	h.wantList(t, k, idleSendCheck, 0, "phone_notify")

	k.at, k.wall = k.at.Add(-time.Minute), k.wall.Add(-time.Second) // a minute later, the clock set back meanwhile
	h.wantList(t, k, idleSendCheck, 1, "phone_notify")
}

func TestRecentListIsACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k, h := &Cache{}, &phoneHub{tools: []string{"phone_notify"}}
		h.wantList(t, k, idleSendCheck, 1, "phone_notify")
		tools, ok := k.recent()
		if !ok {
			t.Fatal("the list just fetched is not recent")
		}
		tools[0].Name = "changed"
		h.wantList(t, k, idleSendCheck, 0, "phone_notify")
	})
}
