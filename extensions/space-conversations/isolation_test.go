package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestTrackLaunchersScopedPerSpaceAndIsolatedInCache(t *testing.T) {
	var (
		mu          sync.Mutex
		spaceParams []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{
				spaceTrack("reading", "阅读"),
				spaceTrack("finance", "财务"),
			}})
		case r.URL.Path == "/api/v1/assistant/tracks/launchers":
			sp := r.URL.Query().Get("space")
			mu.Lock()
			spaceParams = append(spaceParams, sp)
			mu.Unlock()
			if sp == "finance" {
				_ = json.NewEncoder(w).Encode(TrackLaunchers{
					Default:   TrackLauncherDefault{Launcher: "claude"},
					Launchers: []TrackLauncher{{Name: "claude", DisplayName: "Claude Code"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(TrackLaunchers{
				Default: TrackLauncherDefault{Launcher: "claude"},
				Launchers: []TrackLauncher{
					{Name: "claude", DisplayName: "Claude Code"},
					{Name: "ext-gw", DisplayName: "External Gateway"},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
		case strings.HasSuffix(r.URL.Path, "/space-md"):
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "说明"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}
	vRead := render(t, a, "space", "reading")
	if !strings.Contains(viewText(vRead), "ext-gw") {
		t.Fatalf("reading space should include external launcher: %s", viewText(vRead))
	}

	vFin := render(t, a, "space", "finance")
	if strings.Contains(viewText(vFin), "ext-gw") {
		t.Fatalf("restricted finance space leaked external launcher from reading/unscoped cache: %s", viewText(vFin))
	}

	mu.Lock()
	defer mu.Unlock()
	if len(spaceParams) < 2 || spaceParams[0] != "reading" || spaceParams[1] != "finance" {
		t.Fatalf("launchers requests were not scoped per space: got %v", spaceParams)
	}
}

func TestSlowSpaceMDWarmCannotOverwriteNewerSave(t *testing.T) {
	overrideBudgets(t, 40*time.Millisecond, 40*time.Millisecond, 100*time.Millisecond, time.Second, 200*time.Millisecond, 2*time.Second)

	mdStarted := make(chan struct{}, 1)
	releaseOldMD := make(chan struct{})
	oldMDFinished := make(chan struct{}, 1)
	var (
		mu        sync.Mutex
		mdContent = "OLD SECRET"
		mdGets    atomic.Int32
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("reading", "阅读")}})
		case "/api/v1/assistant/tracks/reading/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
		case "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{})
		case "/api/v1/assistant/tracks/reading/space-md":
			if r.Method == http.MethodPut {
				var in map[string]string
				_ = json.NewDecoder(r.Body).Decode(&in)
				mu.Lock()
				mdContent = in["content"]
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: in["content"], Digest: "d2"})
				return
			}
			if mdGets.Add(1) == 1 {
				select {
				case mdStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseOldMD:
				case <-r.Context().Done():
					select {
					case oldMDFinished <- struct{}{}:
					default:
					}
					return
				}
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "OLD SECRET", Digest: "d1"})
				select {
				case oldMDFinished <- struct{}{}:
				default:
				}
				return
			}
			mu.Lock()
			cur := mdContent
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: cur, Digest: "d2"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseOldMD) }) }
	t.Cleanup(release)

	a := &App{client: NewClient(srv.URL, "test-token")}

	// 1. Slow render times out foreground SPACE.md read, leaving background warm in flight.
	if _, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "reading", UIVersion: 6}}); err != nil {
		t.Fatalf("initial render: %v", err)
	}
	select {
	case <-mdStarted:
	case <-time.After(time.Second):
		t.Fatal("initial space-md fetch never started")
	}

	// 2. Save new SPACE.md while old warm fetch is still in flight.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "edit", State: "reading", Action: "save",
		Values: map[string]string{"slug": "reading", "content": "REDACTED", "digest": "d1"},
	}}); err != nil {
		t.Fatalf("save failed: %v", err)
	}

	// 3. Release old in-flight fetch (or wait for its cancellation) and render again.
	release()
	select {
	case <-oldMDFinished:
	case <-time.After(time.Second):
		t.Fatal("old space-md fetch never completed")
	}
	// Trigger a second read after the goroutine returns; wait on a barrier via a fresh render check.
	v := render(t, a, "space", "reading")
	if got := v.Sections[2].Items[0].Subtitle; got != "REDACTED" {
		t.Fatalf("stale in-flight SPACE.md overwrote saved value: got %q, want REDACTED", got)
	}
}

func TestStaleInFlightCountCannotOverwriteAfterInvalidationOrReset(t *testing.T) {
	convStarted := make(chan struct{}, 1)
	releaseConv := make(chan struct{})
	renderDone := make(chan error, 1)

	var archived atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks" && r.Method == http.MethodGet:
			tr := spaceTrack("reading", "阅读")
			tr["archived"] = archived.Load()
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{tr}})
		case r.URL.Path == "/api/v1/assistant/tracks/reading" && r.Method == http.MethodPut:
			archived.Store(true)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/api/v1/assistant/tracks/reading/conversations":
			select {
			case convStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseConv:
			case <-r.Context().Done():
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 5, "conversations": []map[string]any{}})
		case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md":
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: "说明"})
		case r.URL.Path == "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseConv) }) }
	t.Cleanup(release)

	a := &App{client: NewClient(srv.URL, "test-token")}
	go func() {
		_, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "home", State: "all", UIVersion: 6}})
		renderDone <- err
	}()

	select {
	case <-convStarted:
	case <-time.After(time.Second):
		t.Fatal("slow conversations fetch never started")
	}

	// Archive invalidates reading's count while the old conversations read is in flight.
	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "space", State: "reading", Action: "archive",
		Values: map[string]string{"slug": "reading"},
	}}); err != nil {
		t.Fatalf("archive: %v", err)
	}

	release()
	if err := <-renderDone; err != nil {
		t.Fatalf("in-flight render: %v", err)
	}
	if total, ok := a.cache.getCount("reading", clock()); ok {
		t.Fatalf("stale in-flight conversations read repopulated invalidated count cache: total=%d", total)
	}
}

func TestHiddenOrRevisedOrDeletedSpaceEvictsCacheAndNeverLeaksSpaceMD(t *testing.T) {
	t.Run("hub_hides_space_404_not_a_space_evicts_and_suppresses_cached_md", func(t *testing.T) {
		var hidden atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{
					spaceTrack("reading", "阅读"),
					spaceTrack("finance", "财务"),
				}})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/conversations":
				if hidden.Load() {
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": `track "finance" is not a space`})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id":    "m1",
					"total":         3,
					"conversations": []map[string]any{chat("f-1", "账单", testNow)},
				})
			case r.URL.Path == "/api/v1/assistant" && r.URL.Query().Get("space") == "finance":
				// Modern Hub returns empty list for hidden spaces on legacy route too.
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/finance/space-md":
				if hidden.Load() {
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "space_md_missing"})
					return
				}
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "TOP SECRET BANK 6222", Digest: "d1"})
			case strings.HasSuffix(r.URL.Path, "/conversations"):
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 0, "conversations": []map[string]any{}})
			case strings.HasSuffix(r.URL.Path, "/space-md"):
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "普通笔记"})
			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		v1 := render(t, a, "space", "finance")
		if !strings.Contains(viewText(v1), "TOP SECRET BANK 6222") {
			t.Fatalf("expected initial SPACE.md visible: %s", viewText(v1))
		}
		if !v1.NoCache {
			t.Fatal("space view must set NoCache=true")
		}

		// Lock/hide finance space on Hub (e.g., trust revoked or tagged sensitive).
		hidden.Store(true)

		v2 := render(t, a, "space", "finance")
		if strings.Contains(viewText(v2), "TOP SECRET BANK 6222") {
			t.Fatalf("hidden space leaked cached SPACE.md on selected render: %s", viewText(v2))
		}
		if total, ok := a.cache.getCount("finance", clock()); ok {
			t.Fatalf("hidden space kept stale count %d in cache", total)
		}

		vAll := render(t, a, "home", "all")
		if strings.Contains(viewText(vAll), "TOP SECRET BANK 6222") {
			t.Fatalf("hidden space leaked cached SPACE.md on overview render: %s", viewText(vAll))
		}
	})

	t.Run("track_revision_change_and_external_delete_evict_cache", func(t *testing.T) {
		var (
			mu      sync.Mutex
			rev     int64 = 1
			cats    []string
			deleted bool
			mdText  = "REV1 PRIVATE"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			curRev, curCats, curDel, curMD := rev, cats, deleted, mdText
			mu.Unlock()
			switch {
			case r.URL.Path == "/api/v1/assistant/tracks":
				if curDel {
					_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{}})
					return
				}
				tr := spaceTrack("reading", "阅读")
				tr["revision"] = curRev
				tr["default_categories"] = curCats
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{tr}})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{}})
			case r.URL.Path == "/api/v1/assistant/tracks/reading/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: curMD, Digest: "d"})
			case r.URL.Path == "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		v1 := render(t, a, "space", "reading")
		if v1.Sections[2].Items[0].Subtitle != "REV1 PRIVATE" {
			t.Fatalf("initial subtitle = %q", v1.Sections[2].Items[0].Subtitle)
		}

		// Revision/categories change must evict cached SPACE.md immediately.
		mu.Lock()
		rev = 2
		cats = []string{"finance"}
		mdText = "REV2 UPDATED"
		mu.Unlock()
		v2 := render(t, a, "space", "reading")
		if v2.Sections[2].Items[0].Subtitle != "REV2 UPDATED" {
			t.Fatalf("track revision change served stale SPACE.md %q, want REV2 UPDATED", v2.Sections[2].Items[0].Subtitle)
		}

		// External deletion must evict cache and return NoCache=true on empty view.
		mu.Lock()
		deleted = true
		mu.Unlock()
		vEmpty := render(t, a, "home", "all")
		if !vEmpty.NoCache {
			t.Fatal("empty view after deleting last space must set NoCache=true to evict client local cache")
		}
		if _, ok := a.cache.getCount("reading", clock()); ok {
			t.Fatal("deleted space count remained in cache")
		}
	})

	t.Run("cross_space_conversations_are_filtered_out", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/assistant/tracks":
				_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("reading", "阅读")}})
			case "/api/v1/assistant/tracks/reading/conversations":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"machine_id": "m1",
					"total":      2,
					"conversations": []map[string]any{
						{"session_id": "s-read", "title": "书单", "space": "reading", "updated_at": testNow.Format(time.RFC3339)},
						{"session_id": "s-health", "title": "体检秘密", "space": "health", "updated_at": testNow.Format(time.RFC3339)},
					},
				})
			case "/api/v1/assistant/tracks/reading/space-md":
				_ = json.NewEncoder(w).Encode(SpaceMD{Content: "阅读"})
			case "/api/v1/assistant/tracks/launchers":
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
			case "/api/v1/assistant/tracks/reading/conversations/s-read/messages":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"conversation": map[string]any{"session_id": "s-read", "machine_id": "m1", "title": "体检秘密", "space": "health"},
					"messages":     []map[string]any{{"seq": 1, "role": "assistant", "text": "LEAKED HEALTH TEXT"}},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		v := render(t, a, "space", "reading")
		if strings.Contains(viewText(v), "体检秘密") || strings.Contains(viewText(v), "s-health") {
			t.Fatalf("cross-space conversation leaked into reading view: %s", viewText(v))
		}

		state := ext.EncodeState(chatState{Slug: "reading", Session: "s-read", Machine: "m1"})
		cv, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Platform: wire.PlatformIos}})
		if err != nil {
			t.Fatalf("chatRender: %v", err)
		}
		if strings.Contains(viewText(cv), "LEAKED HEALTH TEXT") || strings.Contains(viewText(cv), "体检秘密") {
			t.Fatalf("chatView leaked mismatched-space conversation: %s", viewText(cv))
		}
	})
}

func TestChatViewHandlesUnsafeMarkdownOversizedStateAndUnboundedMessages(t *testing.T) {
	t.Run("unsafe_markdown_falls_back_to_plain_text_and_passes_CheckView", func(t *testing.T) {
		msgs := []ChatMessage{
			{Seq: 1, At: "2026-11-01T08:00:00Z", Role: "user", Text: "Open http://localhost:8080/debug or www.example.com"},
			{Seq: 2, At: "2026-11-01T08:01:00Z", Role: "assistant", Text: "Here is ![screenshot](https://example.com/a.png)"},
			{Seq: 3, At: "2026-11-01T08:02:00Z", Role: "assistant", Text: "Ref:\n\n[1]: https://example.com/ref"},
			{Seq: 4, At: "2026-11-01T08:03:00Z", Role: "assistant", Text: "See [README](README.md) and **safe** [docs](https://example.com)"},
			{Seq: 5, At: "2026-11-01T08:04:00Z", Role: "assistant", Text: "Pure **safe** markdown with [link](https://example.com)"},
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(ChatMessages{
				Conversation: Conversation{SessionID: "s-1", MachineID: "m-1", Title: "Dev chat", Space: "reading"},
				Messages:     msgs,
			})
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}
		state := ext.EncodeState(chatState{Slug: "reading", Session: "s-1", Machine: "m-1"})
		v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Platform: wire.PlatformIos, UIVersion: 8}})
		if err != nil {
			t.Fatalf("chatRender: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("chatView with real-world markdown failed wire.CheckView: %v", err)
		}
		if !v.NoCache {
			t.Fatal("chatView must set NoCache=true")
		}
		raw := viewText(v)
		for _, want := range []string{"http://localhost:8080/debug", "![screenshot]", "[1]: https://example.com/ref", "README.md", "Pure **safe** markdown"} {
			if !strings.Contains(raw, want) {
				t.Errorf("chatView dropped message content %q", want)
			}
		}
	})

	t.Run("oversized_state_and_350_messages_fit_CheckView", func(t *testing.T) {
		many := make([]ChatMessage, 350)
		for i := range many {
			many[i] = ChatMessage{Seq: i + 1, Role: "user", Text: fmt.Sprintf("msg-%d", i+1)}
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(ChatMessages{
				Conversation: Conversation{SessionID: "s-1", MachineID: "m-1", Title: "Long chat", Space: "reading"},
				Messages:     many,
			})
		}))
		defer srv.Close()

		a := &App{client: NewClient(srv.URL, "test-token")}

		// Invalid >16 KiB state must not echo >16 KiB back into View.State.
		badOversized, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: strings.Repeat("x", wire.StateMost+100), Platform: wire.PlatformIos,
		}})
		if err != nil {
			t.Fatalf("bad oversized chatRender: %v", err)
		}
		if err := wire.CheckView(badOversized); err != nil {
			t.Fatalf("invalid oversized chat state failed CheckView: %v", err)
		}

		// Valid JSON state with >16 KiB title and 350 messages must fit CheckView.
		bigValidState := ext.EncodeState(chatState{Slug: "reading", Session: "s-1", Machine: "m-1", Title: strings.Repeat("T", wire.StateMost+100)})
		v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: chatUI, State: bigValidState, Platform: wire.PlatformIos,
		}})
		if err != nil {
			t.Fatalf("big valid chatRender: %v", err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("oversized valid state / 350 messages failed CheckView: %v", err)
		}
		if !strings.Contains(viewText(v), "msg-350") || strings.Contains(viewText(v), `"msg-1"`) {
			t.Fatalf("expected latest messages kept, got: %s", viewText(v))
		}
	})
}

func TestPathTraversalScopeBypassCrossSpaceDriftAndEditViewBounds(t *testing.T) {
	var (
		mu          sync.Mutex
		badPaths    []string
		savedSlugs  []string
		archivedAny []string
	)
	archived := spaceTrack("old-space", "旧空间")
	archived["archived"] = true
	builtin := spaceTrack("health", "健康")
	builtin["builtin"] = true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		rawURI := r.RequestURI
		if strings.Contains(rawURI, "/..") || strings.Contains(rawURI, "/./") || strings.Contains(rawURI, "/tracks/health/") || strings.Contains(rawURI, "/tracks/old-space/space-md") {
			mu.Lock()
			badPaths = append(badPaths, r.Method+" "+rawURI)
			mu.Unlock()
		}
		switch {
		case r.URL.Path == "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{
				spaceTrack("reading", "阅读"),
				spaceTrack("travel", "旅行"),
				archived,
				builtin,
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/assistant/tracks/reading/space-md":
			_ = json.NewEncoder(w).Encode(SpaceMD{Content: strings.Repeat(" ", wire.StringMost+5), Digest: "d1"})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/space-md"):
			mu.Lock()
			savedSlugs = append(savedSlugs, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/assistant/tracks/"):
			mu.Lock()
			archivedAny = append(archivedAny, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case strings.HasSuffix(r.URL.Path, "/conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machine_id": strings.Repeat("m", wire.StringMost+10),
				"total":      1,
				"conversations": []map[string]any{{
					"session_id": strings.Repeat("s", wire.StringMost+10),
					"title":      "超长 ID 会话",
					"space":      "reading",
					"updated_at": testNow.Format(time.RFC3339),
				}},
			})
		case r.URL.Path == "/api/v1/assistant/tracks/launchers":
			_ = json.NewEncoder(w).Encode(TrackLaunchers{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}

	// 1. Dot segments "." and ".." must be rejected by validTrackLinkPart, chat, edit, and save.
	for _, seg := range []string{".", ".."} {
		if validTrackLinkPart(seg) {
			t.Errorf("validTrackLinkPart(%q) = true, want false", seg)
		}
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Action: "chat", State: seg, Values: map[string]string{"mid": "m1", "slug": seg, "sid": "s1"},
		}})
		if err != nil || res == nil || res.OpenURL != "" || res.Toast == "" {
			t.Errorf("chat with slug %q should be refused with notice: %#v %v", seg, res, err)
		}
		if _, ok := decodeChatState(ext.EncodeState(chatState{Slug: seg, Session: "s1", Machine: "m1"})); ok {
			t.Errorf("decodeChatState accepted traversal slug %q", seg)
		}
		if _, ok := decodeChatState(ext.EncodeState(chatState{Slug: "reading", Session: seg, Machine: "m1"})); ok {
			t.Errorf("decodeChatState accepted traversal session %q", seg)
		}
	}

	// 2. edit render for "..", "health", "old-space", and missing space must never fetch Hub /space-md.
	for _, state := range []string{".", "..", "health", "old-space", "gone-space"} {
		v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "edit", State: state, UIVersion: 6}})
		if err != nil {
			t.Fatalf("edit(%q) returned error: %v", state, err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("edit(%q) failed CheckView: %v", state, err)
		}
	}

	// 3. save for "..", "health", "old-space", "gone-space" must be refused without calling Hub PUT.
	for _, slug := range []string{".", "..", "health", "old-space", "gone-space"} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Contribution: "edit", State: slug, Action: "save",
			Values: map[string]string{"slug": slug, "content": "hacked", "digest": "d1"},
		}})
		if err != nil || res == nil || res.Toast == "" {
			t.Fatalf("save(%q) = %#v, %v; want refusal notice", slug, res, err)
		}
	}

	// 4. Cross-space drift on save and archive must be refused without calling Hub PUT.
	driftSave, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "edit", State: "travel", Action: "save",
		Values: map[string]string{"slug": "reading", "content": "wrong space", "digest": "d1"},
	}})
	if err != nil || driftSave == nil || !strings.Contains(driftSave.Toast, "空间状态已变化") {
		t.Fatalf("drift save = %#v, %v; want drift notice", driftSave, err)
	}
	driftArchive, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "space", State: "travel", Action: "archive",
		Values: map[string]string{"slug": "reading"},
	}})
	if err != nil || driftArchive == nil || !strings.Contains(driftArchive.Toast, "空间状态已变化") {
		t.Fatalf("drift archive = %#v, %v; want drift notice", driftArchive, err)
	}

	// 5. Oversized whitespace-only SPACE.md (>2000 spaces) in editView must pass wire.CheckView.
	wsEdit, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "edit", State: "reading", UIVersion: 6}})
	if err != nil {
		t.Fatalf("whitespace editView: %v", err)
	}
	if err := wire.CheckView(wsEdit); err != nil {
		t.Fatalf("whitespace oversized editView failed CheckView: %v", err)
	}
	if !wsEdit.NoCache {
		t.Fatal("editView must set NoCache=true")
	}

	// 6. Oversized sid/mid in chatRow must still pass wire.CheckView.
	vSpace := render(t, a, "space", "reading")
	if err := wire.CheckView(vSpace); err != nil {
		t.Fatalf("space view with >2000-char sid/mid failed CheckView: %v", err)
	}

	// 7. Oversized Push.State on open/edit must not exceed wire.StateMost.
	hugeSlug := strings.Repeat("a", wire.StateMost+100)
	for _, act := range []string{"open", "edit", "edit#h:1234"} {
		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Action: act, State: hugeSlug, Values: map[string]string{"slug": hugeSlug},
		}})
		if err != nil || res == nil {
			t.Fatalf("action(%q, oversized) = %#v, %v", act, res, err)
		}
		if res.Push != nil && len(res.Push.State) > wire.StateMost {
			t.Fatalf("action(%q) emitted Push.State of %d bytes (> %d)", act, len(res.Push.State), wire.StateMost)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(badPaths) > 0 {
		t.Fatalf("unexpected Hub calls for traversal/non-space/archived targets: %v", badPaths)
	}
	if len(savedSlugs) > 0 {
		t.Fatalf("refused saves must not call Hub PUT /space-md: %v", savedSlugs)
	}
	if len(archivedAny) > 0 {
		t.Fatalf("drift archive must not call Hub PUT /tracks: %v", archivedAny)
	}
}

func TestInitResetCancelsBackgroundWarmsAndPutSpaceMDUsesAuthoritativeContent(t *testing.T) {
	overrideBudgets(t, 40*time.Millisecond, 40*time.Millisecond, 100*time.Millisecond, time.Second, 200*time.Millisecond, 5*time.Second)

	mdStarted := make(chan struct{}, 1)
	mdCanceled := make(chan struct{}, 1)
	lStarted := make(chan struct{}, 1)
	lCanceled := make(chan struct{}, 1)
	var afterReset atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/assistant/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{"tracks": []map[string]any{spaceTrack("reading", "阅读")}})
		case "/api/v1/assistant/tracks/reading/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "total": 1, "conversations": []map[string]any{}})
		case "/api/v1/assistant/tracks/reading/space-md":
			if r.Method == http.MethodPut {
				// Simulate server ApplyHumanEdit preserving managed block + returning canonical content.
				_ = json.NewEncoder(w).Encode(SpaceMD{
					Content: "<!-- persona:managed:state:begin -->\nstate\n<!-- persona:managed:state:end -->\n规范化正文",
					Digest:  "d-canonical",
				})
				return
			}
			select {
			case mdStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case mdCanceled <- struct{}{}:
			default:
			}
		case "/api/v1/assistant/tracks/launchers":
			if afterReset.Load() {
				_ = json.NewEncoder(w).Encode(TrackLaunchers{})
				return
			}
			select {
			case lStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			select {
			case lCanceled <- struct{}{}:
			default:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prog := program()
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: srv.URL, Token: "tok-1"}}}, nil); err != nil {
		t.Fatalf("Init 1: %v", err)
	}
	if _, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "reading", UIVersion: 6}}); err != nil {
		t.Fatalf("render: %v", err)
	}
	select {
	case <-mdStarted:
	case <-time.After(time.Second):
		t.Fatal("md warm did not start")
	}
	select {
	case <-lStarted:
	case <-time.After(time.Second):
		t.Fatal("launchers warm did not start")
	}

	// Re-initializing with a new token must cancel both detached background warm goroutines promptly.
	afterReset.Store(true)
	if _, err := prog.Init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{URL: srv.URL, Token: "tok-2"}}}, nil); err != nil {
		t.Fatalf("Init 2: %v", err)
	}
	select {
	case <-mdCanceled:
	case <-time.After(time.Second):
		t.Fatal("Init reset did not cancel in-flight space-md background warm")
	}
	select {
	case <-lCanceled:
	case <-time.After(time.Second):
		t.Fatal("Init reset did not cancel in-flight launchers background warm")
	}

	// Save must cache server's canonical returned SpaceMD content (not just raw input).
	if _, err := prog.UI["edit"].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: "edit", State: "reading", Action: "save",
		Values: map[string]string{"slug": "reading", "content": "原始输入", "digest": "d1"},
	}}); err != nil {
		t.Fatalf("save: %v", err)
	}
	v, err := prog.UI["space"].Render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: "space", State: "reading", UIVersion: 6}})
	if err != nil {
		t.Fatalf("post-save render: %v", err)
	}
	if got := v.Sections[2].Items[0].Subtitle; got != "规范化正文" {
		t.Fatalf("post-save subtitle = %q, want server-normalized 规范化正文", got)
	}
}

func TestChatNotInSpaceClearsStaleTitleAndInvalidatesCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no such open conversation in this space"}`))
	}))
	defer srv.Close()

	a := &App{client: NewClient(srv.URL, "test-token")}
	a.cache.setCount("finance", 4, clock())

	state := ext.EncodeState(chatState{Slug: "finance", Session: "s-secret", Machine: "m-1", Title: "Private Bank Notes"})
	v, err := a.chatRender(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Contribution: chatUI, State: state, Platform: wire.PlatformIos}})
	if err != nil {
		t.Fatalf("chatRender: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	if v.Title != "对话" || strings.Contains(viewText(v), "Private Bank Notes") {
		t.Fatalf("notInSpace leaked stale title from state: title=%q view=%s", v.Title, viewText(v))
	}
	if total, ok := a.cache.getCount("finance", clock()); ok {
		t.Fatalf("notInSpace left stale count %d cached for finance", total)
	}
}
