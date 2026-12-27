package orcahost_test

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Orca 1.4.322 with two bots whose names have no Latin letters, so their folders are "bot" and "bot-2": worktree.ps
// marks their workspaces (bot, botHome, displayName) and names each of their chats after the bot, and a chat's own
// title is on its tab and in bots.chats.
const (
	helperName  = "Помощник"
	checkerName = "Ελεγκτής"
	helperHome  = "orca_helper_home"
	helperNew   = "orca_helper_home_2"
	helperSide  = "orca_helper_side"
	helperRun   = "orca_helper_run"
	checkerHome = "orca_checker_home"
	notesChat   = "orca_notes_chat"
	gitChat     = "orca_git_chat"
)

// namedChat is one open chat of namedBots: its workspace and its own title in Orca ("": it has no tab and none).
type namedChat struct{ id, space, title string }

type namedBots struct {
	fake *orcarttest.Fake
	mu   sync.Mutex
	// chats are the open chats, homes each bot's Home Chat; roster: Orca answers the bots' calls.
	chats  []namedChat
	homes  map[string]string
	roster bool
}

func newNamedBots(t *testing.T) *namedBots {
	t.Helper()
	t.Setenv("ORCA_USER_DATA_PATH", t.TempDir())
	o := &namedBots{fake: orcarttest.New(t), roster: true,
		homes: map[string]string{"bot-h": helperHome, "bot-c": checkerHome},
		chats: []namedChat{{helperHome, "folder:h", "Home"}, {helperSide, "folder:h", "Fix login bug"},
			{checkerHome, "folder:c", "Home"}, {notesChat, "folder:n", "Plan the week"}, {gitChat, "repo::/w/app", "Home"}}}
	o.fake.SetStatus(orcarttest.Params{"capabilities": orcaisotest.ControlsCaps})
	o.fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		return orcarttest.Params{"ok": true, "page": orcarttest.Params{"sessionId": p["sessionId"], "epoch": "epoch-1", "fence": 7,
			"working": false, "items": []any{}, "hasOlder": false, "hasNewer": false, "window": orcarttest.Params{}}}
	})
	o.fake.Handle("agentSession.options", func(orcarttest.Params) any { return orcarttest.Params{"current": orcarttest.Params{}} })
	o.fake.Handle("bots.roster", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		if !o.roster {
			return orcarttest.Fail{Code: "runtime_busy"}
		}
		return orcarttest.Params{"bots": []any{
			orcarttest.Params{"id": "bot-h", "name": helperName, "agent": "claude", "paused": false, "linked": []any{}},
			orcarttest.Params{"id": "bot-c", "name": checkerName, "agent": "claude", "paused": false, "linked": []any{}}}}
	})
	o.fake.Handle("bots.chats", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		if !o.roster {
			// A read under way when the list turns stale must not learn the new chats without their Home Chat mark.
			return orcarttest.Fail{Code: "runtime_busy"}
		}
		bot, _ := p["botId"].(string)
		space := map[string]string{"bot-h": "folder:h", "bot-c": "folder:c"}[bot]
		out := []any{}
		for _, c := range o.chats {
			if c.space == space && c.title != "" {
				out = append(out, orcarttest.Params{"id": c.id, "title": c.title, "lastActivityAt": 1795756238978,
					"home": o.homes[bot] == c.id, "closed": false})
			}
		}
		return orcarttest.Params{"bot": bot, "chats": out}
	})
	o.fake.Handle("bots.items.list", func(p orcarttest.Params) any {
		return orcarttest.Params{"botId": p["botId"], "botName": "", "items": []any{}, "counts": orcarttest.Params{}}
	})
	o.fake.Handle("session.tabs.listAll", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		tabs := map[string][]any{}
		for _, c := range o.chats {
			if c.title != "" {
				tabs[c.space] = append(tabs[c.space], orcarttest.Params{"type": "agent-session", "sessionId": c.id, "agent": "claude", "title": c.title})
			}
		}
		snapshots := []any{}
		for space, list := range tabs {
			snapshots = append(snapshots, orcarttest.Params{"worktree": space, "tabs": list})
		}
		return orcarttest.Params{"snapshots": snapshots}
	})
	o.fake.Handle("agentSession.rename", func(p orcarttest.Params) any {
		id, _ := p["sessionId"].(string)
		name, _ := p["name"].(string)
		o.retitle(id, name)
		return orcarttest.Params{"name": name, "applied": true}
	})
	o.set(func(*namedBots) {})
	return o
}

// set changes the fake under its lock, then lists its workspaces again as worktree.ps has them.
func (o *namedBots) set(fn func(*namedBots)) {
	o.mu.Lock()
	fn(o)
	agents := map[string][]any{}
	for _, c := range o.chats {
		// What Orca puts in an agent row's name: the bot's for each of its chats, else the chat's title.
		name := c.title
		switch c.space {
		case "folder:h":
			name = helperName
		case "folder:c":
			name = checkerName
		}
		agents[c.space] = append(agents[c.space], orcarttest.Params{"paneKey": "structured-agent-session-" + c.id + ":aa",
			"agentType": "claude", "state": "done", "conversationName": name, "updatedAt": 1795756239063})
	}
	o.mu.Unlock()
	tree := func(id, path, kind, branch, display string, more orcarttest.Params) orcarttest.Params {
		w := orcarttest.Params{"worktreeId": id, "path": path, "workspaceKind": kind, "branch": branch, "displayName": display,
			"hostId": "local", "agents": append([]any{}, agents[id]...)}
		for k, v := range more {
			w[k] = v
		}
		return w
	}
	o.fake.SetWorktrees(
		tree("folder:h", "/home/example/.orca/bots/bot", "folder-workspace", "", helperName, orcarttest.Params{"bot": helperName, "botHome": true}),
		tree("folder:c", "/home/example/.orca/bots/bot-2", "folder-workspace", "", checkerName, orcarttest.Params{"bot": checkerName, "botHome": true}),
		tree("folder:n", "/home/example/notes-2", "folder-workspace", "", "Week notes", nil),
		tree("repo::/w/app", "/w/app", "git", "refs/heads/feat", "Login work", orcarttest.Params{"bot": helperName}))
}

// retitle is a chat named in Orca (or by agentSession.rename).
func (o *namedBots) retitle(id, title string) {
	o.set(func(o *namedBots) {
		for i := range o.chats {
			if o.chats[i].id == id {
				o.chats[i].title = title
			}
		}
	})
}

// namesBridge runs a bridge against fake with book, and answers the peer it serves and the rows it pushed last by
// their Persona session.
func namesBridge(t *testing.T, fake *orcarttest.Fake, book *orca.Book) (*rpc.Peer, func() map[string]orcawire.SessionRow, func()) {
	t.Helper()
	bridgeEnd, hostEnd := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	var mu sync.Mutex
	rows := map[string]orcawire.SessionRow{}
	peer := rpc.New("n", hostEnd)
	peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil }
	peer.OnEvent = func(event string, params json.RawMessage) {
		var push struct {
			Sessions []orcawire.SessionRow `json:"sessions"`
		}
		if event != "runtime.sessions" || json.Unmarshal(params, &push) != nil {
			return
		}
		next := make(map[string]orcawire.SessionRow, len(push.Sessions))
		for _, r := range push.Sessions {
			next[string(r.SessionID)] = r
		}
		mu.Lock()
		rows = next
		mu.Unlock()
	}
	done := make(chan struct{}, 2)
	go func() { _ = peer.Serve(ctx, hostEnd); done <- struct{}{} }()
	bridge := orcahost.NewBridge(&orcart.Client{MetaPath: fake.MetaPath}, bridgeEnd, &bookBridgeLocal{book: book}, t.Logf)
	go func() {
		_ = bridge.Run(ctx, "test", "inst", 20*time.Millisecond, 20*time.Millisecond, 30*time.Millisecond)
		done <- struct{}{}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			_ = bridgeEnd.Close()
			_ = hostEnd.Close()
			<-done
			<-done
		})
	}
	t.Cleanup(stop)
	return peer, func() map[string]orcawire.SessionRow {
		mu.Lock()
		defer mu.Unlock()
		return rows
	}, stop
}

// titled waits until the rows with these ids have these titles, and fails with the ones that do not.
func titled(t *testing.T, rows func() map[string]orcawire.SessionRow, want map[string]string) {
	t.Helper()
	wrong := func() map[string]string {
		got := map[string]string{}
		for id, title := range want {
			if r, ok := rows()[id]; !ok || r.Title != title {
				got[id] = r.Title
			}
		}
		return got
	}
	deadline, tick := time.NewTimer(5*time.Second), time.NewTicker(5*time.Millisecond)
	defer deadline.Stop()
	defer tick.Stop()
	for len(wrong()) > 0 {
		select {
		case <-deadline.C:
			t.Fatalf("titles %q, want %q", wrong(), want)
		case <-tick.C:
		}
	}
}

// settle waits for the bridge to read Orca, its tabs and the bots a few more times.
func settle(t *testing.T, fake *orcarttest.Fake) {
	t.Helper()
	trees, tabs, bots := fake.Count("worktree.ps"), fake.Count("session.tabs.listAll"), fake.Count("bots.roster")
	waitUntil(t, "a few more reads", func() bool {
		return fake.Count("worktree.ps") >= trees+3 && fake.Count("session.tabs.listAll") >= tabs+3 && fake.Count("bots.roster") >= bots+2
	})
}

// #41187: with several bots, each one's Home Chat carries its bot's name and its workspace the name it has in Orca, from
// the first read of the workspaces on, before the bots' own list answers. Its other chats keep their titles, and a Git
// worktree its branch and its chats' titles, one a bot made for its work included.
func TestOrcaBotsAreToldApartByName(t *testing.T) {
	o := newNamedBots(t)
	o.set(func(o *namedBots) { o.roster = false })
	_, rows, _ := namesBridge(t, o.fake, orca.OpenBook(""))
	want := map[string]string{helperHome: helperName, checkerHome: checkerName, helperSide: "Fix login bug",
		notesChat: "Plan the week", gitChat: "Home"}
	titled(t, rows, want)
	for id, space := range map[string]string{helperHome: helperName, helperSide: helperName, checkerHome: checkerName,
		notesChat: "Week notes", gitChat: "feat"} {
		if got := rows()[id].SpaceName; got != space {
			t.Errorf("%s: workspace %q, want %q", id, got, space)
		}
	}
	o.set(func(o *namedBots) { o.roster = true })
	settle(t, o.fake)
	titled(t, rows, want)
}

// While Orca is not running its chats are listed from the book, under the same names; so are the ones an earlier node
// wrote there without their workspace's name, once Orca lists the workspace.
func TestOrcaBotNamesStayWhileOrcaIsAway(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	old := orca.OpenBook(path)
	now := time.Now()
	old.Note(orca.Entry{Orca: "orca_old_side", Agent: "claude", Cwd: "/home/example/.orca/bots/bot", Space: "folder:h",
		Title: "Tidy the inbox", Updated: now.UnixMilli()}, now)
	old.Flush(now, true)

	o := newNamedBots(t)
	_, rows, stop := namesBridge(t, o.fake, orca.OpenBook(path))
	want := map[string]string{helperHome: helperName, checkerHome: checkerName, helperSide: "Fix login bug", "orca_old_side": "Tidy the inbox"}
	titled(t, rows, want)
	if r := rows()["orca_old_side"]; r.Status != proto.StatusOffline || r.SpaceName != helperName {
		t.Fatalf("an earlier node's closed chat: %+v", r)
	}
	settle(t, o.fake)
	stop() // the node goes: the book is written
	o.fake.Stop()

	_, rows, _ = namesBridge(t, o.fake, orca.OpenBook(path))
	titled(t, rows, want)
	for id, space := range map[string]string{helperHome: helperName, helperSide: helperName, checkerHome: checkerName, gitChat: "feat"} {
		if r := rows()[id]; r.Status != proto.StatusOffline || r.SpaceName != space {
			t.Errorf("%s while Orca is away: %s in %q, want %q", id, r.Status, r.SpaceName, space)
		}
	}
}

// A name somebody gave the Home Chat wins over the bot's, in Orca or in Persona, also when it is the very word Orca calls
// every Home Chat by; and it still does after the node starts again.
func TestOrcaBotHomeChatKeepsTheNameItWasGiven(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	o := newNamedBots(t)
	peer, rows, stop := namesBridge(t, o.fake, orca.OpenBook(path))
	titled(t, rows, map[string]string{helperHome: helperName, checkerHome: checkerName})

	o.retitle(checkerHome, "Release checks") // in Orca
	titled(t, rows, map[string]string{checkerHome: "Release checks"})
	o.retitle(checkerHome, "Home") // and back
	titled(t, rows, map[string]string{checkerHome: checkerName})

	if err := peer.Call(t.Context(), "session.rename", map[string]string{"session_id": helperHome, "title": "Home"}, nil); err != nil {
		t.Fatal(err)
	}
	titled(t, rows, map[string]string{helperHome: "Home", checkerHome: checkerName})
	settle(t, o.fake)
	titled(t, rows, map[string]string{helperHome: "Home", checkerHome: checkerName})
	stop()

	_, rows, _ = namesBridge(t, o.fake, orca.OpenBook(path))
	settle(t, o.fake)
	titled(t, rows, map[string]string{helperHome: "Home", checkerHome: checkerName, helperSide: "Fix login bug"})
}

// A reset gives the bot another Home Chat: the new one carries the bot's name at once, before the bots are read again,
// and the earlier one never does any more, still open or closed. A run of the bot's that Orca has no title for, whose row
// carries the bot's name as every chat of the bot does, does not read as the Home Chat either.
func TestOrcaBotNameGoesToTheNewHomeChatAlone(t *testing.T) {
	o := newNamedBots(t)
	_, rows, _ := namesBridge(t, o.fake, orca.OpenBook(""))
	titled(t, rows, map[string]string{helperHome: helperName})

	o.set(func(o *namedBots) { // the bots' list is stale: it still names the first Home Chat
		o.roster = false
		o.chats = append(o.chats, namedChat{helperNew, "folder:h", "Home"}, namedChat{helperRun, "folder:h", ""})
	})
	titled(t, rows, map[string]string{helperNew: helperName, helperHome: "Home", helperRun: "Claude Code", checkerHome: checkerName})

	o.set(func(o *namedBots) {
		o.roster, o.homes["bot-h"] = true, helperNew
		o.chats = append(o.chats[1:3:3], namedChat{helperNew, "folder:h", "Home"})
	})
	settle(t, o.fake)
	titled(t, rows, map[string]string{helperNew: helperName, helperHome: "Home", helperSide: "Fix login bug", helperRun: "Claude Code",
		checkerHome: checkerName})
	if r := rows()[helperHome]; r.Status != proto.StatusOffline {
		t.Fatalf("the first Home Chat is %s", r.Status)
	}
}
