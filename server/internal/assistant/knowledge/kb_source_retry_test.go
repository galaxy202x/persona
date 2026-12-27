package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestKBRetryFailedSourceOnly(t *testing.T) {
	f := newFakeHub()
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		return assistantwire.Archives{Archives: []assistantwire.ArchiveSource{{ID: "a"}, {ID: "b"}}, Items: []string{"a", "b"}}, nil
	})
	s := newKBService(t, f)
	e := kbEng(t, s)
	ctx := context.Background()
	var chats, items []string
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsChanges, func(raw json.RawMessage) (any, error) {
		var p struct{ ID, Cursor string }
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		chats = append(chats, p.ID+":"+p.Cursor)
		if p.ID == "a" && p.Cursor == "" {
			return assistantwire.ChangesResult{Next: "partial", ReadError: "failed"}, nil
		}
		return assistantwire.ChangesResult{Next: "ok"}, nil
	})
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsItems, func(raw json.RawMessage) (any, error) {
		var p struct{ ID string }
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		items = append(items, p.ID)
		if p.ID == "b" && len(items) <= 3 {
			return nil, errors.New("temporarily offline")
		}
		return assistantwire.KBItems{}, nil
	})
	synctest.Test(t, func(t *testing.T) {
		r := &Rounds{}
		step := func(wait time.Duration) {
			<-time.After(wait)
			s.kbArchiveLane(ctx, e, r)
		}
		step(0)
		step(30 * time.Second)
		step(30 * time.Second)
		if !slices.Equal(chats, []string{"a:", "b:", "a:partial"}) || !slices.Equal(items, []string{"a", "b", "b"}) {
			t.Fatalf("first retry: chats=%v items=%v", chats, items)
		}
		step(time.Minute)
		if len(items) != 3 {
			t.Fatalf("unthrottled retry: %v", items)
		}
		step(time.Minute)
		step(4 * time.Minute)
		if len(chats) != 3 || !slices.Equal(items, []string{"a", "b", "b", "b"}) {
			t.Fatalf("after recovery: chats=%v items=%v", chats, items)
		}
	})
}

func TestKBItemRetryDiscoveryAndInFlightChange(t *testing.T) {
	f := newFakeHub()
	s := newKBService(t, f)
	e := kbEng(t, s)
	discoveries, reads := 0, 0
	changed := func() { s.kbNoteKick(assistantwire.KBKick{Connector: "example", Scope: "items"}) }
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
		discoveries++
		switch discoveries {
		case 1:
			return nil, errors.New("catalog unavailable")
		case 4:
			return assistantwire.Archives{}, nil // the source was disabled while awaiting retry
		}
		return assistantwire.Archives{Items: []string{"example"}}, nil
	})
	f.answerApp(assistantwire.AppConnectors, assistantwire.ConnectorsItems, func(json.RawMessage) (any, error) {
		reads++
		if reads == 1 {
			changed()
			return assistantwire.KBItems{}, nil
		}
		return nil, errors.New("offline")
	})
	synctest.Test(t, func(t *testing.T) {
		r := &Rounds{items: time.Now().Add(-5 * time.Minute)}
		changed()
		for range 5 {
			s.collectDueItems(context.Background(), e, r)
			<-time.After(time.Minute)
		}
		if discoveries != 4 || reads != 2 {
			t.Fatalf("catalog reads=%d, source reads=%d; want recovery, new change and then removal", discoveries, reads)
		}
	})
}
