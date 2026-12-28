// Real live-stack browser run for the project memory desk (direction 4, long-term memory and knowledge base).
//
// It builds a disposable copy of server/, starts the real Hub with the real assistant service and its knowledge
// component, serves the compiled web/dist, and drives real Chromium over real HTTP and WebSocket. The browser never
// intercepts or mocks fetch or WebSocket. The fixture seeds four projects' memory through the assistant's own
// knowledge engine (Store.PutProject + Engine.AppendProjectMemory) so production storage, the memory routes and the
// change notifications all run.
//
// The production hub currently forwards the assistant's kb.changed event only to extension subscribers, while the
// web project memory section subscribes to kb.changed on the app WebSocket. The disposable fixture also registers the
// same bus event in package hub and calls the hub's real broadcast, so the real assistant event reaches the page over
// the real WebSocket and the web section's real subscription and refresh path are exercised end to end.
//
// Usage: node web/e2e/live-stack/project-memory-desk-live.mjs [port]
//        WEB_LIVE_VARIANTS=1 node ...   (one variant while iterating)
import { chromium } from "playwright-core";
import { mkdirSync, writeFileSync } from "node:fs";
import { cp, mkdir, mkdtemp, rm } from "node:fs/promises";
import { execFileSync, spawn } from "node:child_process";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { tmpdir } from "node:os";
import assert from "node:assert/strict";

const web = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
const repo = resolve(web, "..");
const OUT = "/tmp/persona-demo-screenshots/project-memory-desk";
const TOKEN = "live-demo-token";
const basePort = Number(process.argv[2] || process.env.WEB_LIVE_PORT || 18990);
await rm(OUT, { recursive: true, force: true });
mkdirSync(OUT, { recursive: true });
const scratch = await mkdtemp(join(tmpdir(), "persona-live-stack-memory-"));
const gocache = process.env.PERSONA_PM_GOCACHE || join(tmpdir(), "persona-pm-desk-gocache");
mkdirSync(gocache, { recursive: true });
const evidence = {
  noPlaywrightRouteInterception: true,
  head: execFileSync("git", ["rev-parse", "HEAD"], { cwd: repo, encoding: "utf8" }).trim(),
  variants: [],
  screenshots: [],
  pageErrors: [],
  consoleErrors: [],
};

const ASSISTANT_EXPORT_GO = String.raw`package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/kb"
)

// FixtureKB returns the assistant's own knowledge engine: the store the knowledge routes and kb.changed use.
func FixtureKB(ctx context.Context, s *Service) (*kb.Engine, error) {
	return s.knowledge.Get(ctx)
}
`;

const HUB_FIXTURE_GO = String.raw`package hub

// Project memory desk live fixture (test-only, disposable server copy): the real hub routes, the real assistant
// service with its knowledge component and the real WebSocket broadcast. It seeds project memory through the
// assistant's own knowledge engine so every write goes through production storage and notifications. The one
// test-only addition is the hub-side kb.changed relay in init: current production forwards the assistant's kb.changed
// event only to extension subscribers, while the web project memory section subscribes to it on the app WebSocket.
// Registering the bus event here lets the real assistant event reach the real browser socket.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

func init() {
	handleBusEvent(assistantwire.EventKBChanged, func(h *Hub, _ *busConn, params json.RawMessage) {
		var p assistantwire.KBChanged
		if json.Unmarshal(params, &p) != nil {
			return
		}
		h.broadcast(map[string]any{"type": assistantwire.EventKBChanged, "kind": p.Kind, "id": p.ID, "what": p.What})
	})
}

func TestProjectMemoryDeskFixture(t *testing.T) {
	dist, port := os.Getenv("WEB_LIVE_DIST"), os.Getenv("WEB_LIVE_PORT")
	if dist == "" || port == "" {
		t.Skip("project memory desk live fixture requires WEB_LIVE_DIST and WEB_LIVE_PORT")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	h := newTestHub(t)
	h.cfg.Token = "live-demo-token"
	h.cfg.Name = "Project memory desk hub"
	if err := os.Symlink(dist, filepath.Join(h.cfg.dir, "web")); err != nil {
		t.Fatal(err)
	}
	withKB(t, h)
	a := connectAssistant(t, h)
	eng, err := assistant.FixtureKB(ctx, a.svc)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	putProject := func(slug, name string, aliases ...string) {
		if err := eng.Store.PutProject(&kb.Project{Slug: slug, Name: name, Kind: "long", Status: "active", Aliases: aliases, Created: now, Updated: now}); err != nil {
			t.Fatal(err)
		}
		if err := eng.Store.PutSummary(kb.KindProject, slug, "# "+name+"\n\nProject used by the project memory desk live demo."); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(slug string, age time.Duration, rec kb.ProjectMemoryRecord) {
		rec.RecordedAt = now.Add(-age).Format(time.RFC3339Nano)
		if err := eng.AppendProjectMemory(slug, rec); err != nil {
			t.Fatal(err)
		}
	}
	putProject("release-desk", "Release desk", "release-memory")
	putProject("field-notes", "Field notes")
	putProject("empty-desk", "Empty desk")
	putProject("solo-desk", "Solo desk")

	// release-desk: 7 records (3 decisions, 2 outcomes, 2 pitfalls), appended oldest first so newest reads first.
	seed("release-desk", 72*time.Hour, kb.ProjectMemoryRecord{ID: "rel-dec-1", Type: kb.ProjectMemoryDecision, Question: "Which database should store audit events?", Decision: "Use Postgres with weekly partitions", Reason: "one query path for reports"})
	seed("release-desk", 60*time.Hour, kb.ProjectMemoryRecord{ID: "rel-out-1", Type: kb.ProjectMemoryOutcome, Conclusion: "Shipped the partitioned audit table with zero downtime."})
	seed("release-desk", 48*time.Hour, kb.ProjectMemoryRecord{ID: "rel-pit-1", Type: kb.ProjectMemoryPitfall, Conclusion: "Never run the migration before the partition backfill finishes."})
	seed("release-desk", 30*time.Hour, kb.ProjectMemoryRecord{ID: "rel-dec-2", Type: kb.ProjectMemoryDecision, Question: "How should retries back off?", Decision: "Cap retries at three attempts", Reason: "the upstream queue drops after three"})
	seed("release-desk", 20*time.Hour, kb.ProjectMemoryRecord{ID: "rel-out-2", Type: kb.ProjectMemoryOutcome, Conclusion: "Retry cap landed behind the release flag."})
	seed("release-desk", 6*time.Hour, kb.ProjectMemoryRecord{ID: "rel-pit-2", Type: kb.ProjectMemoryPitfall, Conclusion: "The staging cluster resets every night; seed data before testing."})
	seed("release-desk", 2*time.Hour, kb.ProjectMemoryRecord{ID: "rel-dec-3", Type: kb.ProjectMemoryDecision, Question: "Who owns the weekly release notes?", Decision: "The on-call engineer drafts them", Reason: "avoids handoff gaps"})
	seed("field-notes", 5*time.Hour, kb.ProjectMemoryRecord{ID: "fld-dec-1", Type: kb.ProjectMemoryDecision, Question: "Where do field notes live?", Decision: "Keep them in the shared project log", Reason: "searchable later"})
	seed("field-notes", 1*time.Hour, kb.ProjectMemoryRecord{ID: "fld-out-1", Type: kb.ProjectMemoryOutcome, Conclusion: "First week of field visits recorded."})
	seed("solo-desk", 3*time.Hour, kb.ProjectMemoryRecord{ID: "solo-dec-1", Type: kb.ProjectMemoryDecision, Question: "Should the solo desk keep one memory?", Decision: "Yes, just this one", Reason: "to test the last record"})

	srv := httptest.NewServer(h.routes())
	defer srv.Close()

	var mu sync.Mutex
	externalSeq := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__fixture/state":
			writeJSONFixture(w, map[string]any{
				"slug": "release-desk", "alias": "release-memory",
				"projects": []string{"release-desk", "field-notes", "empty-desk", "solo-desk"},
				"counts": map[string]int{
					"release-desk": len(eng.ProjectMemoryEffective("release-desk")),
					"field-notes":  len(eng.ProjectMemoryEffective("field-notes")),
					"empty-desk":   0,
					"solo-desk":    len(eng.ProjectMemoryEffective("solo-desk")),
				},
			})
			return
		case "/__fixture/external-memory":
			q := r.URL.Query()
			slug := q.Get("project")
			if slug == "" {
				slug = "release-desk"
			}
			mu.Lock()
			externalSeq++
			id := fmt.Sprintf("ext-%d", externalSeq)
			mu.Unlock()
			text := q.Get("text")
			if text == "" {
				text = fmt.Sprintf("External memory note %s added from another device.", id)
			}
			live, err := assistant.FixtureKB(r.Context(), a.svc)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			rec := kb.ProjectMemoryRecord{ID: id, Type: kb.ProjectMemoryOutcome, Conclusion: text, RecordedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			if err := live.AppendProjectMemory(slug, rec); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSONFixture(w, map[string]any{"id": id, "text": text, "project": slug})
			return
		case "/__fixture/stop":
			go func() {
				time.Sleep(50 * time.Millisecond)
				os.Exit(0)
			}()
			w.WriteHeader(204)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if fixtureShellRoute(w, r) {
				return
			}
			srv.Config.Handler.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/" || !strings.Contains(filepath.Base(r.URL.Path), ".") {
			srv.Config.Handler.ServeHTTP(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(dist, filepath.Clean("/"+r.URL.Path)))
	})
	final := httptest.NewUnstartedServer(handler)
	final.Listener.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatal(err)
	}
	final.Listener = listener
	final.Start()
	defer final.Close()
	fmt.Printf("WEB_LIVE_READY %s\n", final.URL)
	select {
	case <-ctx.Done():
	case <-time.After(15 * time.Minute):
		t.Fatal("project memory desk live fixture timed out")
	}
}

func writeJSONFixture(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// fixtureShellRoute answers the application-shell routes that need the hub's Postgres for state unrelated to this
// demo (the manager roster, optional extension slots, launcher inventories). Everything the memory desk shows is real.
func fixtureShellRoute(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/api/v1/assistant/conversations/") && strings.HasSuffix(path, "/topics"):
		writeJSONFixture(w, map[string]any{"capability": "available", "board": map[string]any{
			"logical_conversation_id": "main-chat", "goal": "", "version": 0, "freshness": "unknown",
			"persistent": false, "updated_at": time.Now().UTC(), "counts": map[string]any{"needs_action": 0, "handed_off": 0, "resolved": 0, "total": 0},
			"topics": []any{},
		}})
	case path == "/api/v1/assistant/calls":
		writeJSONFixture(w, map[string]any{"calls": []any{}})
	case path == "/api/v1/managers":
		writeJSONFixture(w, map[string]any{"managers": []any{map[string]any{"id": "assistant", "name": "Persona", "online": true, "builtin": true, "default": true}}, "default": "assistant"})
	case path == "/api/v1/agents":
		writeJSONFixture(w, map[string]any{"sources": []any{}})
	case path == "/api/v1/agents/prefs":
		writeJSONFixture(w, map[string]any{})
	case path == "/api/v1/agents/display-settings":
		writeJSONFixture(w, map[string]any{})
	case path == "/api/v1/agents/sessions":
		writeJSONFixture(w, map[string]any{"sessions": []any{}, "total": 0})
	case path == "/api/v1/workspace-board/settings":
		writeJSONFixture(w, map[string]any{})
	case path == "/api/v1/usage/windows":
		writeJSONFixture(w, map[string]any{"windows": []any{}})
	case path == "/api/v1/extensions/-/web-shells":
		writeJSONFixture(w, map[string]any{"shells": []any{}})
	case path == "/api/v1/extensions/-/ui":
		writeJSONFixture(w, map[string]any{"slots": []any{}})
	case path == "/api/v1/settings/web-fonts":
		writeJSONFixture(w, map[string]any{})
	case path == "/api/v1/text-lookup":
		writeJSONFixture(w, map[string]any{})
	case path == "/api/v1/extensions":
		writeJSONFixture(w, map[string]any{"extensions": []any{}})
	case path == "/api/v1/extensions/-/prompts":
		writeJSONFixture(w, map[string]any{"prompts": []any{}})
	case path == "/api/v1/channels":
		writeJSONFixture(w, map[string]any{"channels": []any{}})
	case path == "/api/v1/agents/turn-changes/settings":
		writeJSONFixture(w, map[string]any{})
	case path == "/api/v1/assistant/saved-prompts":
		writeJSONFixture(w, map[string]any{"prompts": []any{}})
	case strings.HasSuffix(path, "/mode-changes"):
		writeJSONFixture(w, map[string]any{"changes": []any{}})
	case path == "/api/v1/model-profiles":
		writeJSONFixture(w, map[string]any{"profiles": []any{}})
	case path == "/api/v1/kb/selection":
		writeJSONFixture(w, map[string]any{"sources": []any{}, "selection": map[string]any{}})
	case path == "/api/v1/assistant/memory":
		writeJSONFixture(w, map[string]any{"memory": []any{}})
	case path == "/api/v1/settings/inbox-twin":
		writeJSONFixture(w, map[string]any{})
	case path == "/api/v1/assistant/standing-authorizations":
		writeJSONFixture(w, map[string]any{"authorizations": []any{}})
	case path == "/api/v1/extensions/-/operations":
		writeJSONFixture(w, map[string]any{"operations": []any{}})
	case path == "/api/v1/connectors":
		writeJSONFixture(w, map[string]any{"connectors": []any{}})
	case path == "/api/v1/mail/accounts":
		writeJSONFixture(w, map[string]any{"accounts": []any{}})
	case path == "/api/v1/bots/feishu":
		writeJSONFixture(w, map[string]any{"bots": []any{}})
	default:
		return false
	}
	return true
}
`;

async function run(program, args, cwd, env, timeout) {
  return new Promise((done, fail) => {
    const child = spawn(program, args, { cwd, env, stdio: ["ignore", "pipe", "pipe"] });
    let text = "";
    child.stdout.on("data", (d) => { text += d; });
    child.stderr.on("data", (d) => { text += d; });
    const timer = setTimeout(() => child.kill("SIGTERM"), timeout);
    child.on("exit", (code) => {
      clearTimeout(timer);
      code === 0 ? done(text) : fail(new Error(program + " failed (" + code + "): " + text.slice(-4000)));
    });
  });
}

async function waitReady(child, log, timeout) {
  const started = Date.now();
  while (!log().includes("WEB_LIVE_READY")) {
    if (child.exitCode !== null) throw new Error("fixture exited before ready:\n" + log().slice(-4000));
    if (Date.now() - started > timeout) throw new Error("fixture not ready:\n" + log().slice(-4000));
    await new Promise((done) => setTimeout(done, 100));
  }
}

async function startFixture(port) {
  const logPath = join(scratch, "fixture-" + port + ".log");
  const env = { ...process.env, WEB_LIVE_DIST: join(web, "dist"), WEB_LIVE_PORT: String(port), GOTMPDIR: scratch };
  delete env.PERSONA_TEST_DATABASE_URL;
  delete env.PERSONA_TEST_POSTGRES_BIN;
  const child = spawn(join(scratch, "hub.test"), ["-test.run=^TestProjectMemoryDeskFixture$", "-test.v", "-test.timeout=15m"], {
    env, cwd: scratch, stdio: ["ignore", "pipe", "pipe"],
  });
  let log = "";
  const stream = (await import("node:fs")).createWriteStream(logPath);
  child.stdout.on("data", (d) => { log += d; stream.write(d); });
  child.stderr.on("data", (d) => { log += d; stream.write(d); });
  await waitReady(child, () => log, 60_000);
  return {
    base: "http://127.0.0.1:" + port,
    log: () => log,
    async stop() {
      try { await fetch("http://127.0.0.1:" + port + "/__fixture/stop"); } catch {}
      await new Promise((done) => {
        if (child.exitCode !== null) done();
        else {
          child.once("exit", done);
          setTimeout(() => { child.kill("SIGTERM"); done(); }, 3000);
        }
      });
    },
  };
}

function waitUntil(fn, timeout = 15000, label = "condition") {
  return new Promise((resolveFn, rejectFn) => {
    const started = Date.now();
    const tick = async () => {
      try {
        if (await fn()) return resolveFn();
      } catch (err) {
        return rejectFn(err);
      }
      if (Date.now() - started > timeout) return rejectFn(new Error("timed out waiting for " + label));
      setTimeout(tick, 100);
    };
    void tick();
  });
}

async function shot(page, name, shots) {
  await page.evaluate(() => document.fonts.ready);
  await page.waitForTimeout(250);
  const path = join(OUT, name + ".png");
  await page.screenshot({ path });
  shots.push(path);
  evidence.screenshots.push(path);
}

const visibleRows = (page) => page.evaluate(() => [...document.querySelectorAll("[data-project-memory] [data-memory-row]")]
  .filter((el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; }).length);

async function waitForVisibleRows(page, count, timeout = 15000) {
  await page.waitForFunction((n) => {
    const els = [...document.querySelectorAll("[data-project-memory] [data-memory-row]")];
    return els.filter((el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; }).length === n;
  }, count, { timeout });
}

async function assertNoHorizontalScroll(page, label) {
  const sizes = await page.evaluate(() => ({
    scrollWidth: document.documentElement.scrollWidth,
    clientWidth: document.documentElement.clientWidth,
    bodyScrollWidth: document.body.scrollWidth,
  }));
  assert.ok(sizes.scrollWidth <= sizes.clientWidth + 1, label + ": horizontal overflow " + JSON.stringify(sizes));
  assert.ok(sizes.bodyScrollWidth <= sizes.clientWidth + 1, label + ": body horizontal overflow " + JSON.stringify(sizes));
}

async function assertTouchTargets(page, label) {
  const targets = await page.evaluate(() => {
    const selectors = [
      "[data-project-memory] [data-memory-row]",
      "[data-project-memory] [data-memory-row-retire]",
      "[data-project-memory] [data-show-all]",
      "[data-project-memory] [data-memory-search]",
      "[data-project-memory] [data-memory-clear-search]",
      "[data-project-memory] [data-memory-filter]",
      "[data-project-memory] [data-reader-back]",
      "[data-project-memory] [data-reader-close]",
      "[data-project-memory] [data-memory-reader-retire]",
      "[data-project-memory] [data-memory-notice] button",
      "[role=\"dialog\"] [data-dialog-footer] button",
      "[role=\"dialog\"] textarea",
    ];
    const out = [];
    for (const sel of selectors) {
      for (const el of document.querySelectorAll(sel)) {
        const r = el.getBoundingClientRect();
        const style = getComputedStyle(el);
        if (r.width === 0 || r.height === 0 || style.visibility === "hidden" || style.display === "none") continue;
        out.push({
          sel,
          label: (el.getAttribute("aria-label") || el.textContent || "").trim().slice(0, 40),
          w: Math.round(r.width),
          h: Math.round(r.height),
        });
      }
    }
    return out;
  });
  assert.ok(targets.length > 0, label + ": expected visible interactive controls to measure");
  for (const target of targets) {
    assert.ok(target.h >= 44, label + ": touch target under 44px high " + JSON.stringify(target));
    assert.ok(target.w >= 44, label + ": touch target under 44px wide " + JSON.stringify(target));
  }
  return targets;
}

async function expandList(page) {
  await page.locator("[data-show-all]").click();
  await page.locator("[data-memory-search]").waitFor({ state: "visible" });
}

const EXT_TEXT = "External device added a release memory";
const RETIRE_REASON = "Superseded by the new release checklist";

const VARIANTS = [
  { mode: "1440-light", width: 1440, height: 900, theme: "light" },
  { mode: "1440-dark", width: 1440, height: 900, theme: "dark" },
  { mode: "390-light", width: 390, height: 844, theme: "light" },
  { mode: "390-dark", width: 390, height: 844, theme: "dark" },
].slice(0, Number(process.env.WEB_LIVE_VARIANTS || 4));

await cp(join(repo, "server"), join(scratch, "server"), { recursive: true });
await mkdir(join(scratch, "sdk"), { recursive: true });
await cp(join(repo, "sdk/go"), join(scratch, "sdk/go"), { recursive: true });
await (await import("node:fs/promises")).writeFile(join(scratch, "server/internal/assistant/pm_fixture_export.go"), ASSISTANT_EXPORT_GO);
await (await import("node:fs/promises")).writeFile(join(scratch, "server/internal/hub/project_memory_live_fixture_test.go"), HUB_FIXTURE_GO);
const buildEnv = { ...process.env, GOTMPDIR: scratch, GOCACHE: gocache };
delete buildEnv.PERSONA_TEST_DATABASE_URL;
delete buildEnv.PERSONA_TEST_POSTGRES_BIN;
await run("go", ["test", "-c", "-o", join(scratch, "hub.test"), "./internal/hub"], join(scratch, "server"), buildEnv, 420_000);

const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH || undefined, headless: true });
try {
  for (let index = 0; index < VARIANTS.length; index++) {
    const v = VARIANTS[index];
    const fixture = await startFixture(basePort + index);
    const base = fixture.base;
    const mobile = v.width < 500;
    const variant = { mode: v.mode, width: v.width, height: v.height, theme: v.theme, checks: [] };
    const shots = [];
    const pageErrors = [];
    const consoleErrors = [];
    const wsFrames = [];
    const requests = [];
    let context;
    let page;
    try {
      const st = await (await fetch(base + "/__fixture/state")).json();
      assert.equal(st.counts["release-desk"], 7, "seeded release-desk memory");
      assert.equal(st.counts["field-notes"], 2, "seeded short list");
      assert.equal(st.counts["solo-desk"], 1, "seeded solo record");
      context = await browser.newContext({
        viewport: { width: v.width, height: v.height },
        deviceScaleFactor: 2,
        locale: "en-US",
        colorScheme: v.theme,
        hasTouch: mobile,
      });
      await context.addInitScript(({ theme }) => {
        localStorage.setItem("persona.token", "live-demo-token");
        localStorage.setItem("persona.language", "en");
        localStorage.setItem("persona.theme", theme);
      }, { theme: v.theme });
      page = await context.newPage();
      page.on("pageerror", (e) => pageErrors.push(e.message));
      page.on("console", (m) => {
        const text = m.text();
        if (m.type() === "error" && !text.startsWith("Failed to load resource:")) consoleErrors.push(text);
      });
      page.on("websocket", (ws) => {
        ws.on("framereceived", (frame) => {
          const payload = typeof frame.payload === "string" ? frame.payload : frame.payload.toString("utf8");
          try {
            const msg = JSON.parse(payload);
            if (msg.type === "kb.changed") wsFrames.push(msg);
          } catch {}
        });
      });
      page.on("request", (r) => {
        const u = new URL(r.url());
        if (u.pathname.startsWith("/api/v1")) requests.push({ method: r.method(), path: u.pathname });
      });

      // 1. Preview of the project page: 5 of 7 records, with Show all.
      const aliasResp = await fetch(base + "/api/v1/kb/projects/release-memory/memory", {
        headers: {
          Authorization: "Bearer " + TOKEN,
          "X-Persona-Manager": "assistant",
          "X-Persona-Client": "web/1",
          "X-Persona-Client-Protocol": "3",
          "X-Persona-Min-Hub-Protocol": "1",
        },
      });
      const aliasBody = await aliasResp.text();
      assert.equal(aliasResp.status, 200, "memory route resolves the project alias: " + aliasBody);
      assert.equal(JSON.parse(aliasBody).records.length, 7, "alias returns the same 7 records");
      await page.goto(base + "/kb/projects/release-desk");
      await waitForVisibleRows(page, 5);
      const memoryText = await page.locator("[data-project-memory]").innerText();
      assert.ok(memoryText.includes("Project memory"), "section title");
      assert.equal(await page.locator("[data-show-all]").isVisible(), true, "Show all entry");
      assert.ok((await page.locator("[data-show-all]").innerText()).includes("Show all 7"), "Show all count");
      assert.equal(await page.locator("[data-memory-empty]").count(), 0, "no empty state with records");

      // 2. Click a record without expanding: the reader opens with full text, time and source; no fabricated link.
      await page.locator('[data-memory-row="rel-dec-3"]').click();
      const reader = page.locator("[data-project-memory-reader]");
      await reader.waitFor({ state: "visible" });
      const readerText = await reader.innerText();
      assert.ok(readerText.includes("Who owns the weekly release notes?"), "full decision text");
      assert.ok(readerText.includes("The on-call engineer drafts them"), "full decision choice");
      assert.ok(readerText.includes("From this project's memory"), "honest source note");
      assert.ok(readerText.includes("Full text"), "reader heading");
      assert.equal(await reader.locator("a").count(), 0, "no fabricated conversation link");
      assert.equal(await reader.locator("[data-memory-recorded-at] time").count(), 1, "recorded time");
      if (mobile) {
        const layout = await page.evaluate(() => {
          const row = document.querySelector("[data-memory-row]");
          const pane = document.querySelector("[data-project-memory-reader]");
          const rr = pane.getBoundingClientRect();
          return { rowWidth: row ? row.getBoundingClientRect().width : -1, readerWidth: rr.width, vw: window.innerWidth };
        });
        assert.equal(layout.rowWidth, 0, "single column hides the list while reading");
        assert.ok(layout.readerWidth <= layout.vw, "reader fits the phone width");
        assert.equal(await page.locator("[data-reader-back]").isVisible(), true, "back control on a phone");
        await assertNoHorizontalScroll(page, v.mode + " reader");
        await assertTouchTargets(page, v.mode + " reader");
        await shot(page, v.mode + "-reader-single-column", shots);
        // Back returns to the list on the original record.
        await page.locator("[data-reader-back]").click();
        await waitForVisibleRows(page, 5);
        const back = await page.evaluate(() => {
          const row = document.querySelector('[data-memory-row="rel-dec-3"]');
          return {
            current: row?.getAttribute("aria-current"),
            badge: row?.textContent || "",
            focused: document.activeElement?.getAttribute("data-memory-row"),
          };
        });
        assert.equal(back.current, "true", "returned row stays marked");
        assert.ok(back.badge.includes("Last read"), "returned row shows its last-read label");
        assert.equal(back.focused, "rel-dec-3", "focus returns to the original record");
        await assertNoHorizontalScroll(page, v.mode + " list after back");
      } else {
        const layout = await page.evaluate(() => {
          const list = document.querySelector("[data-project-memory] ul");
          const pane = document.querySelector("[data-project-memory-reader]");
          const lr = list.getBoundingClientRect();
          const rr = pane.getBoundingClientRect();
          return { list: { left: lr.left, right: lr.right, top: lr.top }, reader: { left: rr.left, right: rr.right, top: rr.top } };
        });
        assert.ok(layout.list.right <= layout.reader.left + 1, "desktop list and reader sit side by side: " + JSON.stringify(layout));
        assert.ok(Math.abs(layout.list.top - layout.reader.top) < 80, "side by side panes share the row");
        assert.equal(await page.locator("[data-reader-close]").isVisible(), true, "close control on wide screens");
        await shot(page, v.mode + "-list-reader-side-by-side", shots);
        await page.locator("[data-reader-close]").click();
        await waitForVisibleRows(page, 5);
        assert.equal(await reader.count(), 0, "reader closes");
      }
      variant.checks.push("short-list-direct-open", "reader-time-source", "back-to-original");

      // 3. Expand: default shows all records, with type filters and body search.
      await expandList(page);
      await waitForVisibleRows(page, 7);
      assert.ok((await page.locator("[data-memory-count]").innerText()).includes("Showing 7 of 7"), "expanded count");
      assert.equal(await page.locator("[data-memory-filter]").count(), 4, "all + three types");
      if (mobile) {
        await assertNoHorizontalScroll(page, v.mode + " expanded");
        await assertTouchTargets(page, v.mode + " expanded");
      }
      await shot(page, v.mode + "-expanded-controls", shots);

      // 4. Type filter: decisions only.
      await page.locator('[data-memory-filter="decision"]').click();
      await waitForVisibleRows(page, 3);
      assert.equal(await page.locator('[data-memory-filter="decision"]').getAttribute("aria-checked"), "true", "decision chosen");
      assert.equal(await page.locator('[data-memory-filter="all"]').getAttribute("aria-checked"), "false", "all not chosen");
      const filteredText = await page.locator("[data-project-memory]").innerText();
      assert.ok(filteredText.includes("Which database should store audit events?"), "decision row present");
      assert.ok(!filteredText.includes("Shipped the partitioned audit table"), "outcome row filtered out");
      assert.ok(!filteredText.includes("Never run the migration"), "pitfall row filtered out");
      assert.ok(filteredText.includes("Showing 3 of 7"), "filtered count");

      // 5. Body search narrows the filtered list; a miss shows the distinct no-results state.
      await page.locator("[data-memory-search]").fill("partition");
      await waitForVisibleRows(page, 1);
      assert.ok((await page.locator("[data-project-memory]").innerText()).includes("Use Postgres with weekly partitions"), "body match");
      await page.locator("[data-memory-search]").fill("no-such-memory-text");
      await page.locator("[data-memory-no-results]").waitFor({ state: "visible" });
      const noResultsText = await page.locator("[data-memory-no-results]").innerText();
      assert.ok(noResultsText.includes("No memories match"), "no-results title");
      assert.ok(noResultsText.includes("Clear filters"), "clear filters action");
      const sectionText = await page.locator("[data-project-memory]").innerText();
      assert.ok(!sectionText.includes("No project memory yet"), "no-results is not the empty state");
      assert.equal(await page.locator("[data-memory-empty]").count(), 0, "empty state absent while records exist");
      if (mobile) await assertNoHorizontalScroll(page, v.mode + " no results");
      await shot(page, v.mode + "-filter-no-results", shots);
      await page.getByRole("button", { name: "Clear filters" }).click();
      await waitForVisibleRows(page, 7);
      assert.equal(await page.locator("[data-memory-search]").inputValue(), "", "search cleared");
      assert.equal(await page.locator('[data-memory-filter="all"]').getAttribute("aria-checked"), "true", "filter reset");
      variant.checks.push("type-filter", "body-search", "no-results-state");

      // 6. Retire from the reader: confirmation keeps the existing dialog; the response list is authoritative.
      await page.locator('[data-memory-row="rel-dec-1"]').click();
      await reader.waitFor({ state: "visible" });
      assert.ok((await reader.innerText()).includes("Which database should store audit events?"), "reader shows the target");
      await page.locator("[data-memory-reader-retire]").click();
      const dialog = page.locator('[role="dialog"]');
      await dialog.waitFor({ state: "visible" });
      const dialogText = await dialog.innerText();
      assert.ok(dialogText.includes("Retire this memory?"), "retire title");
      assert.ok(dialogText.includes("Which database should store audit events?"), "dialog names the record");
      if (mobile) {
        await assertTouchTargets(page, v.mode + " retire dialog");
        await assertNoHorizontalScroll(page, v.mode + " retire dialog");
      }
      await shot(page, v.mode + "-retire-confirm", shots);
      await dialog.locator("textarea").fill(RETIRE_REASON);
      await dialog.getByRole("button", { name: "Cancel" }).click();
      await dialog.waitFor({ state: "hidden" });
      assert.equal(await page.locator('[data-memory-row="rel-dec-1"]').count(), 1, "cancel keeps the record");

      await page.locator("[data-memory-reader-retire]").click();
      await dialog.waitFor({ state: "visible" });
      await dialog.locator("textarea").fill(RETIRE_REASON);
      const deleteIndex = requests.length;
      const deleteResponse = page.waitForResponse((r) =>
        r.request().method() === "DELETE" && /\/api\/v1\/kb\/projects\/[^/]+\/memory\//.test(r.url()));
      await dialog.getByRole("button", { name: "Retire" }).click();
      const del = await deleteResponse;
      assert.equal(del.status(), 200, "DELETE succeeds");
      const delBody = await del.json();
      assert.equal(delBody.records.length, 6, "server answers the authoritative list");
      assert.ok(delBody.records.every((r) => r.id !== "rel-dec-1"), "retired record gone from server list");
      await dialog.waitFor({ state: "hidden" });
      await waitForVisibleRows(page, 6);
      assert.equal(await page.locator('[data-memory-row="rel-dec-1"]').count(), 0, "retired row removed");
      assert.ok((await page.locator("[data-project-memory]").innerText()).includes("How should retries back off?"), "other rows remain");
      // The real assistant emitted kb.changed over the bus, the fixture relayed it through the real hub broadcast to
      // this page's real WebSocket, and the section re-read the list with a fresh GET.
      await waitUntil(() => wsFrames.some((f) => f.kind === "projects" && f.id === "release-desk" && f.what === "memory"), 10000, "kb.changed frame after retire");
      await waitUntil(() => requests.slice(deleteIndex + 1).some((r) => r.method === "GET" && r.path.endsWith("/memory")), 10000, "post-retire list re-read");
      variant.checks.push("retire-confirm", "authoritative-delete-list", "kb.changed-after-retire");

      // 7. An external write on the server arrives as a real kb.changed frame; the page refreshes itself without a
      // reload (the subscription matches the project's route id and its canonical id).
      const framesBefore = wsFrames.filter((f) => f.kind === "projects" && f.id === "release-desk" && f.what === "memory").length;
      const external = await (await fetch(base + "/__fixture/external-memory?project=release-desk&text=" + encodeURIComponent(EXT_TEXT))).json();
      assert.equal(external.id, "ext-1", "fixture appended a real record");
      await waitUntil(() => wsFrames.filter((f) => f.kind === "projects" && f.id === "release-desk" && f.what === "memory").length > framesBefore, 10000, "external kb.changed frame");
      await page.getByText(EXT_TEXT).first().waitFor({ state: "visible", timeout: 10000 });
      await waitForVisibleRows(page, 7);
      variant.checks.push("kb.changed-external-refresh-alias");

      // 8. Short list (2 records) opens the reader directly without an expansion control.
      await page.goto(base + "/kb/projects/field-notes");
      await waitForVisibleRows(page, 2);
      assert.equal(await page.locator("[data-show-all]").count(), 0, "short list has no Show all");
      await page.locator('[data-memory-row="fld-dec-1"]').click();
      await reader.waitFor({ state: "visible" });
      assert.ok((await reader.innerText()).includes("Keep them in the shared project log"), "short list full text");
      if (mobile) await page.locator("[data-reader-back]").click();
      else await page.locator("[data-reader-close]").click();
      await waitForVisibleRows(page, 2);
      variant.checks.push("short-list-direct-click");

      // 9. Supported but empty project.
      await page.goto(base + "/kb/projects/empty-desk");
      await page.locator("[data-memory-empty]").waitFor({ state: "visible" });
      const emptyText = await page.locator("[data-memory-empty]").innerText();
      assert.ok(emptyText.includes("No project memory yet"), "empty title");
      assert.ok(emptyText.includes("No active project memory yet"), "empty body");
      assert.equal(await page.locator("[data-memory-no-results]").count(), 0, "empty is not no-results");
      assert.ok(!(await page.locator("[data-project-memory]").innerText()).includes("can't be read right now"), "empty is not unavailable");
      if (mobile) await assertNoHorizontalScroll(page, v.mode + " empty");
      await shot(page, v.mode + "-empty-state", shots);
      variant.checks.push("empty-state");

      // 10. Retiring the only record of a project lands on the empty state.
      await page.goto(base + "/kb/projects/solo-desk");
      await waitForVisibleRows(page, 1);
      await page.locator('[data-memory-row="solo-dec-1"]').click();
      await reader.waitFor({ state: "visible" });
      await page.locator("[data-memory-reader-retire]").click();
      await dialog.waitFor({ state: "visible" });
      const lastDelete = page.waitForResponse((r) =>
        r.request().method() === "DELETE" && /\/api\/v1\/kb\/projects\/[^/]+\/memory\//.test(r.url()));
      await dialog.getByRole("button", { name: "Retire" }).click();
      assert.equal((await lastDelete).status(), 200, "last-record DELETE succeeds");
      await dialog.waitFor({ state: "hidden" });
      await page.locator("[data-memory-empty]").waitFor({ state: "visible" });
      assert.equal(await page.locator("[data-project-memory-reader]").count(), 0, "reader closes after the last record retires");
      variant.checks.push("last-record-retire-empty");

      await page.waitForTimeout(300);
      assert.deepEqual(pageErrors, [], "page errors");
      assert.deepEqual(consoleErrors, [], "console errors");
      assert.ok(wsFrames.length >= 2, "kb.changed frames arrived over the real WebSocket");
      variant.wsFrames = wsFrames;
      variant.requests = requests;
      variant.screenshots = shots;
      evidence.variants.push(variant);
      evidence.pageErrors.push(...pageErrors);
      evidence.consoleErrors.push(...consoleErrors);
      await context.close();
    } catch (error) {
      let debug = "";
      try {
        if (page) {
          debug += "URL: " + page.url() + "\n";
          debug += "pageErrors: " + JSON.stringify(pageErrors) + "\n";
          debug += "consoleErrors: " + JSON.stringify(consoleErrors) + "\n";
          debug += "requests: " + JSON.stringify(requests.slice(-40)) + "\n";
          debug += "text: " + (await page.locator("body").innerText()).slice(0, 2000) + "\n";
          await page.screenshot({ path: join(OUT, "live-failure.png") });
        }
      } catch (debugError) {
        debug += "debug capture failed: " + String(debugError) + "\n";
      }
      writeFileSync(join(OUT, "live-failure.log"), debug + fixture.log() + "\n" + (error?.stack ?? String(error)));
      throw error;
    } finally {
      await fixture.stop();
    }
  }
  writeFileSync(join(OUT, "live-run.json"), JSON.stringify(evidence, null, 2) + "\n");
  console.log("project memory desk live run passed: " + evidence.variants.map((v) => v.mode).join(", "));
  console.log("screenshots: " + evidence.screenshots.length + " in " + OUT);
} catch (error) {
  writeFileSync(join(OUT, "live-failure-outer.log"), String(error?.stack ?? error));
  throw error;
} finally {
  await browser.close();
  await rm(scratch, { recursive: true, force: true });
}
