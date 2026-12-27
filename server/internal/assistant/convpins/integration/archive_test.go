package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// archivedRow is the stored book of archived conversations. The tests below read and seed its bytes: other managers,
// older versions and the database's own queries read the same row.
const archivedRow = "assistant.archived"

const olderArchive = `"older":{"machine_id":"mac","at":"2026-01-02T03:04:05Z","by":"assistant"}`

var archivedAt = regexp.MustCompile(`"at":"[^"]+"`)

// storedArchive is the row's bytes with every time but olderArchive's blanked.
func storedArchive(t *testing.T, store *memTodoStore) string {
	t.Helper()
	raw, _ := store.Raw(archivedRow)
	return archivedAt.ReplaceAllStringFunc(string(raw), func(at string) string {
		if at == `"at":"2026-01-02T03:04:05Z"` {
			return at
		}
		return `"at":"-"`
	})
}

// archiveHub keeps the last snapshot the manager gave the hub, which is where the apps learn what is archived.
type archiveHub struct {
	*handoffNode
	last w.Snapshot
}

func (h *archiveHub) Snapshot(ctx context.Context, s w.Snapshot) (w.SnapshotResult, error) {
	h.mu.Lock()
	h.last = s
	h.mu.Unlock()
	return h.handoffNode.Snapshot(ctx, s)
}

func archiveService(t *testing.T, store *memTodoStore, ids ...string) (*assistant.Service, *archiveHub) {
	t.Helper()
	hub := &archiveHub{handoffNode: &handoffNode{Node: g.Inventory("mac", ids...)}}
	return assistant.New(assistant.Options{Store: func() assistant.Store { return store }, Hub: hub,
		Devices: &handoffDevices{node: hub.handoffNode}, Modules: []modapi.Module{}}), hub
}

func wantShownArchived(t *testing.T, svc *assistant.Service, hub *archiveHub, when string, want ...string) {
	t.Helper()
	svc.Resync(t.Context())
	hub.mu.Lock()
	defer hub.mu.Unlock()
	var got []string
	for _, row := range hub.last.Sessions {
		if row.Archived {
			got = append(got, row.SessionID)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: archived = %q, want %q", when, got, want)
	}
}

// wantLeaders checks the directions' leaders as stored and as the manager answers them.
func wantLeaders(t *testing.T, svc http.Handler, store *memTodoStore, want ...string) {
	t.Helper()
	var view map[string]json.RawMessage
	var shown []string
	if err := json.Unmarshal(doJSON(t, svc, http.MethodGet, g.Root, "", http.StatusOK).Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(view["leaders"], &shown); err != nil {
		t.Fatal(err)
	}
	if stored := readLeaderIDs(t, store); !slices.Equal(stored, want) || !slices.Equal(shown, want) {
		t.Fatalf("leaders = %q stored, %q shown, want %q", stored, shown, want)
	}
}

func archiveStore(t *testing.T, leaders ...string) *memTodoStore {
	t.Helper()
	store := newMemTodoStore()
	seedProfileRaw(t, store, "main-0001", leaders)
	directions := map[string]any{}
	for _, id := range leaders {
		directions[id] = map[string]any{"machine_id": "mac", "by": "user", "at": "2026-01-01T00:00:00Z", "name": id}
	}
	g.Put(t, store, settings.DirectionsKey, directions)
	g.Put(t, store, archivedRow, json.RawMessage("{"+olderArchive+"}"))
	return store
}

const conversationsPath = g.Root + "/conversations/"

func TestArchiveStoresTheSameBytes(t *testing.T) {
	store := archiveStore(t, "dir-a")
	svc, hub := archiveService(t, store, "main-0001", "dir-a", "conv-b", "side")
	doJSON(t, svc, http.MethodPost, conversationsPath+"side/archive", "", http.StatusOK)
	const side = `"side":{"machine_id":"mac","at":"-","by":"user"}`
	if got, want := storedArchive(t, store), "{"+olderArchive+","+side+"}"; got != want {
		t.Fatalf("archive stored %s, want %s", got, want)
	}
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "conv-b"}, http.StatusOK)
	const replaced = `"dir-a":{"machine_id":"mac","at":"-","by":"user"}`
	if got, want := storedArchive(t, store), "{"+replaced+","+olderArchive+","+side+"}"; got != want {
		t.Fatalf("a direction's replacement stored %s, want %s", got, want)
	}
	doJSON(t, svc, http.MethodPost, conversationsPath+"side/unarchive", "", http.StatusOK)
	if got, want := storedArchive(t, store), "{"+replaced+","+olderArchive+"}"; got != want {
		t.Fatalf("restore stored %s, want %s", got, want)
	}
	wantShownArchived(t, svc, hub, "after a restore", "dir-a", "older")
}

func TestAnUnreadableArchiveIsNotAnEmptyOne(t *testing.T) {
	store := archiveStore(t, "dir-a")
	store.FailKey(archivedRow, errors.New("archive unavailable"))
	svc, hub := archiveService(t, store, "main-0001", "dir-a", "conv-b", "side")
	before, puts := store.RawPrefix(""), store.Puts()
	doJSON(t, svc, http.MethodPost, conversationsPath+"side/archive", "", http.StatusInternalServerError)
	doJSON(t, svc, http.MethodPost, conversationsPath+"dir-a/archive", "", http.StatusInternalServerError)
	doJSON(t, svc, http.MethodPost, conversationsPath+"older/unarchive", "", http.StatusInternalServerError)
	postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "conv-b"}, http.StatusBadGateway)
	if after := store.RawPrefix(""); store.Puts() != puts || !maps.EqualFunc(after, before, slices.Equal) {
		t.Errorf("%d rows were saved over an unreadable archive: %s, was %s", store.Puts()-puts, after, before)
	}
	wantLeaders(t, svc, store, "dir-a")
	svc.Resync(t.Context())
	hub.mu.Lock()
	partial := hub.last.Partial
	hub.mu.Unlock()
	if !partial {
		t.Error("the hub was told an unreadable archive is an empty one")
	}
	store.FailKey(archivedRow, nil)
	wantShownArchived(t, svc, hub, "once it reads again", "older")
}

// A failed archive leaves it unknown what is stored, so the next look reads it again. A failed replacement leaves the
// book as it was.
func TestAFailedSaveOfTheArchive(t *testing.T) {
	const elsewhere = `{"elsewhere":{"machine_id":"mac","at":"2026-01-02T03:04:05Z","by":"user"}}`
	for _, tc := range []struct {
		name string
		save func(t *testing.T, svc http.Handler)
		want string
	}{
		{"archive", func(t *testing.T, svc http.Handler) {
			doJSON(t, svc, http.MethodPost, conversationsPath+"side/archive", "", http.StatusInternalServerError)
		}, "elsewhere"},
		{"archive a direction's leader", func(t *testing.T, svc http.Handler) {
			doJSON(t, svc, http.MethodPost, conversationsPath+"dir-a/archive", "", http.StatusInternalServerError)
		}, "elsewhere"},
		{"restore", func(t *testing.T, svc http.Handler) {
			doJSON(t, svc, http.MethodPost, conversationsPath+"older/unarchive", "", http.StatusInternalServerError)
		}, "elsewhere"},
		{"replacement", func(t *testing.T, svc http.Handler) {
			postHandoff(t, svc, "dir-a", w.DirectionHandoffRequest{TargetConversationID: "conv-b"}, http.StatusBadGateway)
		}, "older"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := archiveStore(t, "dir-a")
			svc, hub := archiveService(t, store, "main-0001", "dir-a", "conv-b", "side")
			wantShownArchived(t, svc, hub, "before", "older")
			before := store.RawPrefix("")
			store.FailPuts(errors.New("write failed"))
			tc.save(t, svc)
			store.FailPuts(nil)
			for _, key := range []string{archivedRow, settings.ProfileKey, settings.DirectionsKey} {
				if after, _ := store.Raw(key); !slices.Equal(after, before[key]) {
					t.Errorf("a failed save changed %s: %s, was %s", key, after, before[key])
				}
			}
			store.SetRaw(archivedRow, []byte(elsewhere))
			wantShownArchived(t, svc, hub, "after the failure", tc.want)
			wantLeaders(t, svc, store, "dir-a")
		})
	}
}

func TestTheMainAndBackgroundConversationsAreNotArchived(t *testing.T) {
	store := archiveStore(t)
	g.Put(t, store, settings.ProfileKey, map[string]any{"machine_id": "mac", "main": "main-0001", "background_supervisor": "bg-0001"})
	svc, _ := archiveService(t, store, "main-0001", "bg-0001")
	for _, id := range []string{"main-0001", "bg-0001"} {
		doJSON(t, svc, http.MethodPost, conversationsPath+id+"/archive", "", http.StatusBadRequest)
	}
	if got := storedArchive(t, store); got != "{"+olderArchive+"}" {
		t.Fatalf("stored %s", got)
	}
}
