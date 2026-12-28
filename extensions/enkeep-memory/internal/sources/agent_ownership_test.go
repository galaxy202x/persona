package sources

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestAgentDaysReadLogicalConversationAtRoot(t *testing.T) {
	var mu sync.Mutex
	var reads []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/sessions":
			if r.URL.Query().Get("include_inactive") == "1" {
				fmt.Fprint(w, `{"history":{"complete":true},"sessions":[
					{"machine_id":"execution","session_id":"old-segment","started_at":"2026-11-03T08:00:00Z","active_at":"2026-11-04T10:00:00Z"}
				]}`)
			} else {
				fmt.Fprint(w, `{"sessions":[{"machine_id":"home","session_id":"root","execution_machine_id":"execution","started_at":"2026-11-04T09:00:00Z","updated_at":"2026-11-04T10:00:00Z"}]}`)
			}
		case "/api/v1/sessions/home/root/items":
			mu.Lock()
			reads = append(reads, r.URL.Path)
			mu.Unlock()
			if r.URL.Query().Get("after_seq") == "2" {
				fmt.Fprint(w, `{"history":"root-history","items":[]}`)
				return
			}
			fmt.Fprint(w, `{"history":"root-history","items":[
				{"seq":1,"ts":"2026-11-03T08:00:00Z","role":"user","kind":"text","text":"From the earlier segment."},
				{"seq":2,"ts":"2026-11-04T10:00:00Z","role":"user","kind":"text","text":"From the active segment."}
			]}`)
		default:
			if strings.HasSuffix(r.URL.Path, "/items") {
				t.Errorf("unexpected items read at %s", r.URL.Path)
				w.WriteHeader(http.StatusConflict)
			}
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()
	h := &hubapi.HTTP{
		Base: srv.URL, Client: srv.Client(),
		LookupRoots: func(_ context.Context, ids []string) (map[string]string, error) {
			if !slices.Contains(ids, "old-segment") {
				t.Errorf("lookup did not include historical segment: %v", ids)
			}
			return map[string]string{"old-segment": "root", "remembered-segment": "root"}, nil
		},
	}
	const root = "agents/home/root"
	st := &store.State{SeenSessions: map[string]*store.SeenSession{
		"execution/remembered-segment": {Last: "2026-11-04"},
	}}
	s := With(&kb{}, h, time.UTC)
	if _, err := s.Segment(context.Background(), "agents/execution/old-segment", 1, 2); !errors.Is(err, kbsrc.ErrNotFound) {
		t.Fatalf("unfolded read at an old address before listing = %v", err)
	}
	for _, tc := range []struct{ day, text string }{
		{"2026-11-03", "From the earlier segment."},
		{"2026-11-04", "From the active segment."},
	} {
		if got := agentRefs(t, s, st, tc.day); len(got) != 1 || !got[root] {
			t.Fatalf("%s listed %v, want %s only", tc.day, got, root)
		}
		if got := dayLines(t, s, root, tc.day); len(got) != 1 || !strings.Contains(got[0], tc.text) {
			t.Fatalf("%s got %v, want %q", tc.day, got, tc.text)
		}
		for _, id := range []string{"agents/execution/old-segment", "agents/execution/remembered-segment"} {
			if _, err := s.Day(context.Background(), id, tc.day); !errors.Is(err, kbsrc.ErrNotFound) {
				t.Fatalf("%s still readable under a physical address: %v", id, err)
			}
			if _, err := s.Segment(context.Background(), id, 1, 2); !errors.Is(err, kbsrc.ErrNotFound) {
				t.Fatalf("%s still readable as an unfolded segment: %v", id, err)
			}
		}
		s.End(st, tc.day, 1)
	}
	if got := st.Cursors[cursorKey("home/root")]; got != "2|2026-11-04" || len(st.Cursors) != 1 {
		t.Fatalf("cursors = %v", st.Cursors)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reads) != 2 {
		t.Fatalf("days required %d root item requests, want 2", len(reads))
	}
}

type rootedHistoryHub struct {
	*histHub
	roots map[string]string
	reads []string
}

func (h *rootedHistoryHub) SessionRoots(context.Context, []string) (map[string]string, error) {
	return h.roots, nil
}

func (h *rootedHistoryHub) Items(ctx context.Context, machine, session string, q hubapi.ItemsQuery) ([]hubapi.Item, error) {
	h.reads = append(h.reads, machine+"/"+session)
	return h.histHub.Items(ctx, machine, session, q)
}

func TestAgentDaysKeepSegmentsWithoutUniqueRoot(t *testing.T) {
	const day = "2026-11-03"
	root := hubapi.Session{Machine: "home", ID: "root", Started: at(3, 8), Updated: at(3, 10)}
	otherRoot := root
	otherRoot.Machine = "other"
	historical := hubapi.Session{Machine: "worker", ID: "historical", Started: at(3, 7), Updated: at(3, 9)}
	const remembered = "worker/remembered"
	for _, tc := range []struct {
		name string
		live []hubapi.Session
	}{
		{name: "missing root", live: []hubapi.Session{}},
		{name: "duplicate bare root ID", live: []hubapi.Session{root, otherRoot}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &rootedHistoryHub{
				histHub: &histHub{
					hub: &hub{sessions: []hubapi.Session{root}, items: []hubapi.Item{
						{Seq: 1, Kind: hubapi.KindUser, At: at(3, 9), Text: "A message from the earlier segment."},
					}},
					history: hubapi.History{Offered: true, Complete: true, Sessions: []hubapi.Session{historical}},
				},
				roots: map[string]string{historical.ID: root.ID, "remembered": root.ID},
			}
			st := &store.State{SeenSessions: map[string]*store.SeenSession{
				remembered: {Last: day},
			}}
			s := With(&kb{}, h, time.UTC)
			if listed := agentRefs(t, s, st, day); len(listed) != 1 || !listed["agents/"+root.Ref()] {
				t.Fatalf("with a unique root, listed %v", listed)
			}

			// The next listing in the same pass no longer has a unique root.
			h.sessions = tc.live
			es, err := s.RecentForKinds(context.Background(), at(3, 0), time.Time{}, []string{KindAgents})
			if err != nil {
				t.Fatal(err)
			}
			listed := refs(es)
			if len(es) != len(tc.live)+2 || !listed["agents/"+historical.Ref()] || !listed["agents/"+remembered] {
				t.Fatalf("without a unique root, listed %v", listed)
			}
			for _, ref := range []string{historical.Ref(), remembered} {
				if lines := dayLines(t, s, "agents/"+ref, day); len(lines) != 1 || !strings.Contains(lines[0], "A message from the earlier segment.") {
					t.Errorf("%s read %v", ref, lines)
				}
			}
			if want := []string{historical.Ref(), remembered}; !slices.Equal(h.reads, want) {
				t.Errorf("items read at %v, want %v", h.reads, want)
			}
		})
	}
}

func TestHistoricalAgentOwnershipRefusalPersistsAcrossDays(t *testing.T) {
	const ref = "agents/machine/segment"
	var mu sync.Mutex
	var reads, history, attempt int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/sessions":
			if r.URL.Query().Get("include_inactive") != "1" {
				fmt.Fprint(w, `{}`)
				return
			}
			history++
			manager := "manager"
			if attempt == 2 {
				manager = "new-manager"
			}
			fmt.Fprintf(w, `{"history":{"complete":true},"sessions":[{"machine_id":"machine","session_id":"segment","manager":%q,"rev":%d,"active_at":"2026-11-04T1%d:00:00Z"}]}`, manager, attempt, attempt)
		case "/api/v1/sessions/machine/segment/items":
			reads++
			if attempt < 2 {
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"code":"bad_request","error":"Open this message through its conversation."}`)
				return
			}
			fmt.Fprint(w, `{"items":[{"seq":1,"ts":"2026-11-04T09:00:00Z","role":"user","kind":"text","text":"Readable again."}]}`)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()
	st := &store.State{}
	dir := t.TempDir()
	logs := 0
	for i, day := range []string{"2026-11-03", "2026-11-04", "2026-11-04"} {
		mu.Lock()
		attempt = i
		mu.Unlock()
		h := &hubapi.HTTP{Base: srv.URL, Client: srv.Client(), ItemsBackoff: hubapi.OpenItemsBackoff(dir, t.Logf)}
		s := With(&kb{}, h, time.UTC)
		s.Logf = func(format string, _ ...any) {
			if strings.HasPrefix(format, "agent session %s not read") {
				logs++
			}
		}
		if got := agentRefs(t, s, st, day); !got[ref] {
			t.Fatalf("unmapped historical source missing on %s: %v", day, got)
		}
		if i < 2 {
			if _, err := s.Day(context.Background(), ref, day); !errors.Is(err, kbsrc.ErrNotFound) {
				t.Fatalf("refused source got %v", err)
			}
			s.End(st, day, 0)
			if len(st.Cursors) != 0 || len(st.ActiveDays) != 0 {
				t.Fatalf("refusal advanced state: %v, %v", st.Cursors, st.ActiveDays)
			}
			continue
		}
		if got := dayLines(t, s, ref, day); len(got) != 1 || !strings.Contains(got[0], "Readable again.") {
			t.Fatalf("read after source change = %v", got)
		}
		s.End(st, day, 1)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads != 2 || history != 3 || logs != 1 {
		t.Fatalf("items reads %d, history listings %d, logs %d, want 2, 3, 1", reads, history, logs)
	}
}

func TestItemsCacheRechecksOwnershipAfterSourceChanges(t *testing.T) {
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch reads.Add(1) {
		case 1:
			fmt.Fprint(w, `{"items":[{"seq":1,"role":"user","kind":"text","text":"Original item."}]}`)
		case 2:
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"code":"private_segment"}`)
		default:
			fmt.Fprint(w, `{"items":[{"seq":1,"role":"user","kind":"text","text":"Recovered item."}]}`)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	h := &hubapi.HTTP{Base: srv.URL, Client: srv.Client(), ItemsBackoff: hubapi.OpenItemsBackoff(t.TempDir(), t.Logf)}
	c := NewItemsCache()
	q := ItemsRead{By: ReadDaily, Machine: "machine", Session: "session", Updated: at(3, 8),
		Origin: hubapi.ItemsOrigin{Manager: "original"}}
	if _, err := c.Read(ctx, h, q); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Items(hubapi.WithItemsOrigin(ctx, q.Origin), q.Machine, q.Session, hubapi.ItemsQuery{From: 1, Through: 1}); err == nil {
		t.Fatal("unfolded items read should be refused")
	}
	q.Origin.Manager = "current"
	p, err := c.Read(ctx, h, q)
	if err != nil || len(p.Items) != 1 || p.Items[0].Text != "Recovered item." || reads.Load() != 3 {
		t.Fatalf("read after source change = %+v, %v after %d requests", p.Items, err, reads.Load())
	}
}
