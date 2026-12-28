package github

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

// Every inbox thing carries the user's rules and a fallback tier: the rules' own, fyi where they leave it to the model.
func TestCollectStampsRulesAndFallback(t *testing.T) {
	c := New(Config{}, "", nil).WithRules("机器人的 PR 都算噪音")
	c.inbox.things = map[string]*connector.InboxThing{
		"o/r#1": {Thread: "o/r#1", Kind: "review_requested", Tier: connector.TierAction},
		"o/r#2": {Thread: "o/r#2", Kind: "author"},
	}
	things, _ := c.Collect(context.Background())
	got := map[string]string{}
	for _, th := range things {
		if th.Rules != "机器人的 PR 都算噪音" || th.Extra == nil {
			t.Fatalf("%+v", th)
		}
		got[th.Thread] = th.Extra.RuleTier
	}
	if got["o/r#1"] != "action" || got["o/r#2"] != "fyi" {
		t.Fatalf("fallback tiers %v", got)
	}
	if c.inbox.things["o/r#2"].Extra != nil {
		t.Fatal("stamping changed what the connector keeps")
	}
}

// Equal timestamps must have a stable order even though the inbox is a map.
func TestCollectOrdersEqualTimestampsByThread(t *testing.T) {
	c := New(Config{}, "", nil)
	c.inbox.things = map[string]*connector.InboxThing{}
	at := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	threads := []string{"o/r#10", "o/r#2", "o/r#1", "o/r#9"}
	for _, thread := range threads {
		c.inbox.things[thread] = &connector.InboxThing{Thread: thread, At: at}
	}
	want := []string{"o/r#1", "o/r#10", "o/r#2", "o/r#9"}
	for range 200 {
		things, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(things) != len(want) {
			t.Fatalf("got %d things, want %d", len(things), len(want))
		}
		for i, thread := range want {
			if things[i].Thread != thread {
				got := make([]string, len(things))
				for j := range things {
					got[j] = things[j].Thread
				}
				t.Fatalf("order = %v, want %v", got, want)
			}
		}
	}
}
