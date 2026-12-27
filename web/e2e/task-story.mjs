// Real Assistant panorama and Core Task Story scene with synthetic HTTP/WS only; never connects to a user's hub.
// node web/e2e/task-story.mjs <loopback-web-url> --shots <outside-repository-directory> [--chromium <executable>]
import assert from "node:assert/strict";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name) => { const i = args.indexOf(name); return i < 0 ? undefined : args[i + 1]; };
const base = args[0]?.replace(/\/$/, "");
const shots = flag("--shots");
if (!base || !shots) {
  console.error("usage: node web/e2e/task-story.mjs <loopback-web-url> --shots <directory> [--chromium <executable>]");
  process.exit(2);
}
const origin = new URL(base);
assert(origin.protocol === "http:" && ["127.0.0.1", "localhost", "[::1]"].includes(origin.hostname), "only an owned loopback HTTP server");
assert(!origin.username && !origin.password, "no credentials in the web URL");
mkdirSync(shots, { recursive: true });
const watchdog = setTimeout(() => { console.error("TIMEOUT task-story browser verification"); process.exit(124); }, 180_000);
const AT = "2026-12-24T10:00:00Z";
const NOW = "2026-12-24T12:00:00Z";
const manager = "assistant";
const taskID = "story-task";
const evidenceURL = "https://example.com/pull/42";
const task = {
  id: taskID,
  manager,
  title: "Release verification",
  notes: "Confirm the synthetic release evidence before publishing.",
  phase: "working",
  created_at: AT,
  updated_at: NOW,
  done_at: null,
  quiet: false,
  agents: [{ machine_id: "demo", session_id: "story-worker", linked_at: AT, title: "Release worker" }],
  brief: { id: "story-brief", created_at: AT, started_by: "owner", goal: "Verify the release before publishing", done_when: ["Checks are verified"], criteria: ["Checks are verified"] },
  supervision: { supervisor: "demo-main", done_when: ["Checks are verified"], criteria: [{ criterion: "Checks are verified", state: "met", by: "judge", at: NOW, evidence: "Synthetic CI run 42 passed" }] },
  delivery: { state: "merged", at: NOW },
  stage: "deploy",
  stage_kind: "code",
};
const detail = {
  task,
  criteria: [{ criterion: "Checks are verified", state: "met", evidence: "Synthetic CI run 42 passed" }],
  rounds: [],
  decisions: [{ id: "decision-1", todo_id: taskID, question: "Use the verified release candidate?", choice: "Yes", reason: "The checked candidate is ready.", source: "manual", created_at: AT }],
  gates: [],
  links: [],
  blocks: [],
};
const story = {
  task: { id: taskID, title: task.title, title_known: true, evidence: [{ kind: "task_record", ref: `todo:${taskID}` }] },
  current: { status: "working", delivery_state: "merged", delivery_at: NOW, evidence: [{ kind: "task_record", ref: `todo:${taskID}` }] },
  next_action: { action: "verify_work", reason: "accepted_user_check", target: "verification", age_seconds: 0, evidence: [] },
  criteria_known: true,
  criteria: [{ criterion: "Checks are verified", state: "met", verification: "verified", by: "judge", at: NOW, evidence_text: "Synthetic CI run 42 passed", evidence: [{ kind: "criterion_record", ref: "criterion:checks" }] },
    { criterion: "Publish the verified release", state: "pending", verification: "unknown", evidence: [{ kind: "criterion_record", ref: "criterion:publish" }] }],
  latest_change: { event_id: "merged-42", code: "pr_merged", at: NOW, params: { pr_title: "Release verification #42" }, verification: "observed", evidence: [{ kind: "pr_record", ref: "pr:42", url: evidenceURL }] },
  blockers_known: true,
  blockers: [],
  pending_decision_known: true,
  pending_decision: null,
  prior_decisions_known: true,
  prior_decisions: [{ id: "decision-1", question: "Use the verified release candidate?", choice: "Yes", reason: "The checked candidate is ready.", source: "manual", created_at: AT, in_effect: true, verification: "recorded", evidence: [{ kind: "decision_record", ref: "decision:decision-1" }] }],
  goal: { known: true, text: task.brief.goal, evidence: [{ kind: "brief_record", ref: "brief:story-brief" }] },
  origin: { known: true, request: { text: task.notes }, evidence: [{ kind: "task_record", ref: `todo:${taskID}` }] },
  relations: [
    { from: `todo:${taskID}`, to: "decision:decision-1", relation: "decision", evidence: [] },
    { from: `todo:${taskID}`, to: `pr:${evidenceURL}`, relation: "pr", evidence: [] },
    { from: `todo:${taskID}`, to: "session:demo/story-worker", relation: "run", evidence: [] },
    { from: `todo:${taskID}`, to: "criterion:publish", relation: "criterion", evidence: [] },
  ],
  as_of: NOW,
  source_revision: "browser-story-revision-42",
  history_limits: [],
};
const journey = {
  todo_id: taskID,
  title: task.title,
  events: [
    { id: "created", at: AT, category: "lifecycle", code: "created", params: {} },
    { id: "decision-1", at: AT, category: "supervision", code: "decision_recorded", params: { question: "Use the verified release candidate?", choice: "Yes" } },
    { id: "merged-42", at: NOW, category: "pr", code: "pr_merged", params: { pr_title: "Release verification #42" }, url: evidenceURL },
  ],
  count: 3,
  next_action: { action: "verify_work", reason: "accepted_user_check", target: "verification", age_seconds: 0 },
  history_limits: [],
  story,
};

const storyPlacementIDs = [
  "core/tasks.story-diagram", "core/tasks.story-claim-link", "core/tasks.story-latest-claim",
  "core/tasks.story-recorded-claim", "core/tasks.story-reported-claim", "core/tasks.story-summary-change",
  "core/tasks.story-scene-change", "core/tasks.story-event-evidence",
  "core/tasks.story-history-events", "core/tasks.story-origin-event", "core/tasks.story-prior-decisions",
  "core/tasks.story-journey-body", "core/tasks.story-scene-journey", "core/tasks.story-shared-journey",
];
const placementOwner = { kind: "hub_public", hub_scope: "story-browser", manager_id: manager };
const placementBucket = { scope: "global", region_id: "core/tasks.detail-toolbar",
  entries: storyPlacementIDs.map((id) => ({ id, visibility: "pinned", binding: { hosts: ["web"] } })) };
const placements = {
  layout: { owner: placementOwner, revision: "story-browser-layout", baseline: [placementBucket], overrides: [] },
  recommendation: { digest: "story-browser-digest", baseline: [placementBucket] },
};

async function runPanorama(browser, width, height, theme) {
  const context = await browser.newContext({ viewport: { width, height }, colorScheme: theme, reducedMotion: "reduce" });
  await context.addInitScript(({ theme }) => {
    localStorage.setItem("persona.token", "synthetic-story-token");
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", theme);
  }, { theme });
  const main = "demo-main";
  const plan = { id: "demo-plan", conversation: main, state: "started", created_at: AT, tasks: [
    { title: "Assistant layout · web", prompt: "Run synthetic checks", machine: "demo", cwd: "/demo", todo_id: "demo-task-0" },
    { title: "Release verification", prompt: "Verify the release", machine: "demo", cwd: "/demo", todo_id: "demo-task-2" },
  ] };
  const working = {
    id: "demo-task-0", title: "Assistant layout · web", origin: main, plan_id: plan.id, created_at: AT, updated_at: NOW,
    agents: [{ machine_id: "demo", session_id: "worker-0a", linked_at: AT }, { machine_id: "demo", session_id: "worker-0b", linked_at: AT }],
    delivery: { state: "merged", at: NOW },
    pr_status: { url: "https://example.com/pull/40", title: "Example release PR", state: "merged", draft: false, review: "approved", checks: "success", conflicts: false, checked_at: NOW },
    supervision: { supervisor: main, state: "", progress: { kind: "progress", text: "Run the demo checks", at: NOW } },
  };
  const decision = {
    id: "demo-task-2", title: "Release verification", origin: main, plan_id: plan.id, created_at: AT, updated_at: NOW,
    agents: [{ machine_id: "demo", session_id: "worker-2", linked_at: AT }],
    supervision: { supervisor: main, state: "needs_user", reviews: [{ verdict: "needs_user", at: AT, note: "Choose the release rollout." }] },
    decision_review: { review_at: AT },
    ask: { outcome: "decide", verdict: "Choose the demo rollout", question: "Use rollout A or B?", recommend: "Rollout A", cost_of_waiting: "Publishing waits a day", asked_at: AT, options: [{ label: "Rollout A", leads_to: "Publish to the synthetic canary" }, { label: "Rollout B", leads_to: "Keep the release parked" }] },
  };
  const todos = [working, decision];
  const sessions = [
    { machine_id: "demo", session_id: main, title: "Persona", state: "idle", status: "idle", updated_at: NOW },
    { machine_id: "demo", session_id: "worker-0a", title: "Layout lead", state: "working", status: "working", updated_at: NOW },
    { machine_id: "demo", session_id: "worker-0b", title: "Layout checks", state: "working", status: "working", updated_at: NOW },
    { machine_id: "demo", session_id: "worker-2", title: "Release worker", state: "needs_you", status: "needs_you", updated_at: NOW },
  ];
  const cards = plan.tasks.map((task, index) => ({ id: `plan:demo-plan:${index}`, plan_id: plan.id, index, todo_id: task.todo_id, at: AT, updated_at: NOW, state: "working" }));
  await context.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace(/^\/api\/v1/, "");
    let body = {};
    if (path === "/navigation/placements") body = placements;
    else if (path === "/machines") body = { machines: [{ id: "demo", name: "Example computer", online: true, os: "linux" }] };
    else if (path === "/sessions") body = { sessions };
    else if (path === "/interactions") body = { interactions: [] };
    else if (path === "/assistant") body = { machine_id: "demo", main, conversations: [sessions[0]], tasks: [], memory: [] };
    else if (path === "/todos") body = { todos };
    else if (path === `/assistant/conversations/${main}/feed`) body = { items: [{ id: "demo-plan-event", conversation: main, at: AT, kind: "plan", ref: plan.id }], plans: { [plan.id]: plan }, task_cards: cards };
    else if (path === `/sessions/demo/${main}`) body = { session: sessions[0] };
    else if (path === "/tasks") body = { tasks: [], counts: { open: 0, closed: 0, needs_you: 0 } };
    else if (path === "/managers") body = { default: manager, managers: [{ id: manager, name: "Assistant", online: true, tasks_contracts_v1: true, module_features: ["modules"] }] };
    else if (path.endsWith("/items")) body = { items: [], has_more: false };
    else if (path === "/extensions/ui") body = { slots: [] };
    else if (path === "/extensions") body = { extensions: [] };
    await route.fulfill({ contentType: "application/json", body: JSON.stringify(body) });
  });
  await context.routeWebSocket("**/api/v1/ws**", (ws) => {
    ws.send(JSON.stringify({ type: "hello", server_version: "synthetic", hub_name: "Example hub", features: ["ui_placements_v1"], ui_placements_owner: placementOwner }));
    ws.onMessage((raw) => { if (String(raw).includes("app_ping")) ws.send(JSON.stringify({ type: "pong" })); });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  page.setDefaultTimeout(15_000);
  await page.clock.setFixedTime(new Date(NOW));
  const prefix = `panorama-${width <= 500 ? "narrow" : "wide"}-${theme}`;
  try {
    await page.goto(`${base}/`);
    await page.locator("[data-assistant-actionbar]").waitFor();
    await page.locator('[data-tray-entry="needs"]').click();
    const row = page.locator('[data-needs-row="task:demo-task-2"]');
    await row.waitFor();
    assert((await row.innerText()).includes("Rollout A"));
    assert((await row.innerText()).includes("Publishing waits a day"));
    await page.screenshot({ path: join(shots, `${prefix}-needs-folded.png`) });
    await row.click();
    await page.locator("[data-decision-row]").waitFor();
    await page.screenshot({ path: join(shots, `${prefix}-needs-open.png`) });
    await page.locator('[data-tray-entry="running"]').click();
    const storyRow = page.locator('[data-task-story-row="demo-task-0"]');
    await storyRow.waitFor();
    const storyText = await storyRow.innerText();
    assert(storyText.includes("Example release PR merged · not deployed"));
    assert(storyText.includes("2 workers"));
    assert(storyText.includes("Run the demo checks"));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth), false, `${prefix}: no horizontal overflow`);
    await page.screenshot({ path: join(shots, `${prefix}-running.png`) });
    assert.deepEqual(errors, [], `${prefix}: no page errors`);
    console.log(`PASS ${prefix}`);
    return ["needs-folded", "needs-open", "running"].map((step) => ({ name: `${prefix}-${step}`, screenshot: `${prefix}-${step}.png` }));
  } finally {
    await context.close();
  }
}

async function run(browser, width, height, theme, layout = "full", large = false) {
  const diagramOnly = layout === "diagram";
  const bucket = { ...placementBucket, entries: placementBucket.entries.map((entry) =>
    layout === "full" || (diagramOnly && entry.id === "core/tasks.story-diagram") ? entry : { ...entry, visibility: "hidden" }) };
  const ask = {
    outcome: "decide", verdict: "Choose when to publish the release", question: "Publish now or wait until Monday?",
    asked_at: NOW, recommend: "Wait until Monday", options: [{ label: "Wait until Monday" }, { label: "Publish now" }],
  };
  const scene = diagramOnly ? { ...task, phase: "needs_you", ask, needs: { kind: "decision", since: NOW },
    supervision: { ...task.supervision, state: "needs_user", reviews: [{ at: NOW, verdict: "needs_user" }] } } : task;
  const sceneStory = diagramOnly ? { ...story,
    pending_decision: { ask_id: "publish", asked_at: NOW, ask, evidence: [{ kind: "ask", ref: "publish" }] },
    next_action: { action: "answer_decision", reason: "owner_decision_pending", age_seconds: 0, evidence: [] },
    relations: [...story.relations, { from: `todo:${taskID}`, to: "publish", relation: "ask", evidence: [] }],
  } : story;
  let socket;
  let reconnecting = false;
  const resumeHello = Promise.withResolvers();
  const refreshStarted = Promise.withResolvers();
  const releaseRefresh = Promise.withResolvers();
  const context = await browser.newContext({ viewport: { width, height }, colorScheme: theme, reducedMotion: "reduce" });
  await context.addInitScript(({ theme, large }) => {
    localStorage.setItem("persona.token", "synthetic-story-token");
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", theme);
    if (large) localStorage.setItem("persona.text-size", "large");
  }, { theme, large });
  const writes = [];
  await context.route("**/api/v1/**", async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace(/^\/api\/v1/, "");
    if (request.method() !== "GET") writes.push(`${request.method()} ${path}`);
    let body = {};
    if (path === "/navigation/placements") body = {
      layout: { ...placements.layout, baseline: [bucket] },
      recommendation: { ...placements.recommendation, baseline: [bucket] },
    };
    else if (path === "/machines") body = { machines: [{ id: "demo", name: "Example computer", online: true, os: "linux" }] };
    else if (path === "/sessions") body = { sessions: [] };
    else if (path === "/interactions") body = { interactions: [] };
    else if (path === "/assistant") body = { machine_id: "demo", main: "demo-main", conversations: [], tasks: [], memory: [] };
    else if (path === "/managers") body = { default: manager, managers: [{ id: manager, name: "Assistant", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true, module_features: ["modules"] }] };
    else if (path === "/tasks") body = { tasks: [{ id: taskID, manager, title: task.title, phase: scene.phase, updated_at: NOW }], counts: { open: 1, closed: 0, needs_you: Number(diagramOnly) } };
    else if (path === `/tasks/${taskID}`) body = { ...detail, task: scene };
    else if (path === `/tasks/${taskID}/journey`) {
      body = { ...journey, story: sceneStory };
      if (reconnecting) {
        refreshStarted.resolve();
        await releaseRefresh.promise;
        body.story = { ...sceneStory, source_revision: "browser-story-revision-43" };
        body.events = journey.events.map((event) => event.code === "pr_merged"
          ? { ...event, params: { pr_title: "Release verification #43" }, url: "https://example.com/pull/43" } : event);
      }
    }
    else if (path === `/tasks/${taskID}/timeline`) body = { id: taskID, manager, events: [] };
    else if (path === `/tasks/${taskID}/rounds`) body = { rounds: [] };
    else if (path === "/todos") body = { todos: [] };
    else if (path === "/extensions/ui") body = { slots: [] };
    else if (path === "/extensions") body = { extensions: [] };
    else if (path.endsWith("/items")) body = { items: [], has_more: false };
    await route.fulfill({ contentType: "application/json", body: JSON.stringify(body) });
  });
  await context.routeWebSocket("**/api/v1/ws**", async (ws) => {
    socket = ws;
    if (reconnecting) await resumeHello.promise;
    ws.send(JSON.stringify({ type: "hello", server_version: "synthetic", hub_name: "Example hub", features: ["tasks_contracts_v1", "tasks_write_routes_v1", "ui_placements_v1"], ui_placements_owner: placementOwner }));
    ws.onMessage((raw) => { if (String(raw).includes("app_ping")) ws.send(JSON.stringify({ type: "pong" })); });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(String(error)));
  page.setDefaultTimeout(15_000);
  const name = `detail-${width <= 500 ? "narrow" : "wide"}-${theme}${layout === "full" ? "" : `-${layout}`}${large ? "-large" : ""}`;
  try {
    await page.goto(`${base}/tasks/${taskID}?manager=${manager}`);
    await page.locator(".tasks-core-detail-host").waitFor({ state: "attached" });
    const showDetail = page.getByTestId("tasks-toggle-detail");
    if (await showDetail.count() && await showDetail.getAttribute("aria-pressed") === "true") await showDetail.click();
    const hideSession = page.getByTestId("tasks-toggle-session");
    if (await hideSession.count() && await hideSession.getAttribute("aria-pressed") === "false") await hideSession.click();
    await page.locator("[data-task-story-as-of]").waitFor();
    assert.equal(await page.locator("[data-task-story-current]").getAttribute("data-task-story-source-revision"), "browser-story-revision-42");
    const diagram = page.locator("[data-task-story-diagram]");
    if (layout !== "full") {
      assert.equal(await page.getByTestId("task-story-history").count(), 0);
      assert.equal(await page.locator("[data-task-story-latest]").count(), 0);
      if (diagramOnly) {
        await diagram.waitFor();
        const askCard = page.getByTestId("task-ask-card");
        await askCard.waitFor();
        assert(await askCard.evaluate((card) => card.compareDocumentPosition(document.querySelector("[data-task-story-diagram]")) & Node.DOCUMENT_POSITION_FOLLOWING));
        if (width > 500) {
          const graph = diagram.locator("[data-task-story-diagram-graph]");
          await graph.waitFor();
          assert(await graph.evaluate((el) => {
            const current = el.querySelector("[data-current-focus]").getBoundingClientRect();
            const box = el.getBoundingClientRect();
            return current.left >= box.left && current.right <= box.right;
          }), "the current step starts fully in view");
        }
        if (large) assert.equal(await page.locator("html").getAttribute("data-text-size"), "large");
        await page.screenshot({ path: join(shots, `${name}-open.png`), fullPage: true });
        const selected = diagram.locator('[data-select-node="completed-work"]');
        await selected.click();
        const proof = page.locator("[data-task-story-selection]");
        assert((await proof.innerText()).includes("Release verification #42 merged"));
        assert.equal(await proof.locator("a").count(), 0);
        assert.equal(await page.getByTestId("task-story-history").count(), 0);
        if (width > 500 && !large) {
          const scroll = await diagram.locator("[data-task-story-diagram-graph]").evaluate((el) => el.scrollLeft);
          reconnecting = true;
          await socket.close({ code: 1001, reason: "test disconnect" });
          await diagram.locator("[data-stale-label]").waitFor();
          await page.locator("[data-task-story-stale]").waitFor();
          await page.screenshot({ path: join(shots, `${name}-offline.png`), fullPage: true });
          resumeHello.resolve();
          await refreshStarted.promise;
          assert.equal(await diagram.getAttribute("data-stale"), "true", "old evidence stays stale through reconnect");
          releaseRefresh.resolve();
          await page.locator('[data-task-story-diagram][data-source-revision="browser-story-revision-43"]').waitFor();
          assert.equal(await diagram.getAttribute("data-stale"), null);
          assert.equal(await page.locator("[data-task-story-stale]").count(), 0);
          assert.equal(await selected.getAttribute("aria-pressed"), "true");
          assert((await proof.innerText()).includes("Release verification #43 merged"));
          assert.equal(await diagram.locator("[data-task-story-diagram-graph]").evaluate((el) => el.scrollLeft), scroll);
        }
      } else {
        assert.equal(await diagram.count(), 0);
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth), false);
      await page.screenshot({ path: join(shots, `${name}.png`), fullPage: true });
      assert.deepEqual(errors, []);
      assert.deepEqual(writes.filter((write) => write !== "PUT /assistant" && !write.includes("/today")), []);
      console.log(`PASS ${name}`);
      return { name, screenshots: [`${name}.png`, ...(diagramOnly ? [`${name}-open.png`] : []),
        ...(reconnecting ? [`${name}-offline.png`] : [])] };
    }
    await page.getByTestId("task-story-history").waitFor();
    await page.locator("[data-task-story-event='pr_merged']").waitFor();
    const latestText = await page.locator("[data-task-story-latest]").innerText();
    assert(latestText.includes("Release verification #42 merged · not deployed"));
    assert(!latestText.includes("not deployedJust now"), `${name}: claim and age stay separated`);
    assert((await page.getByTestId("task-story-history").innerText()).includes("Release verification #42 merged"));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth), false, `${name}: no horizontal overflow`);
    await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    await page.screenshot({ path: join(shots, `${name}.png`), fullPage: true });
    await diagram.waitFor();
    assert.equal(await diagram.getAttribute("data-source-revision"), "browser-story-revision-42");
    const completedNode = page.locator('[data-select-node="completed-work"]');
    await completedNode.click();
    assert.equal(await completedNode.getAttribute("aria-pressed"), "true");
    assert((await page.getByTestId("task-story-history").innerText()).includes("Release verification #42 merged"));
    await page.screenshot({ path: join(shots, `${name}-diagram-selected.png`), fullPage: true });
    await completedNode.click();
    assert.equal(await completedNode.getAttribute("aria-pressed"), "false");
    await page.getByTestId("task-story-decisions-toggle").click();
    await page.screenshot({ path: join(shots, `${name}-prior-decisions.png`), fullPage: true });
    assert.deepEqual(errors, [], `${name}: no page errors`);
    assert.deepEqual(writes.filter((write) => write !== "PUT /assistant" && !write.includes("/today")), [], `${name}: no task or decision writes`);
    console.log(`PASS ${name}`);
    return { name, screenshots: [`${name}.png`, `${name}-diagram-selected.png`, `${name}-prior-decisions.png`] };
  } catch (error) {
    const history = page.getByTestId("task-story-history");
    if (await history.count()) console.log("history visibility", await history.evaluate((el) => {
      const parents = [];
      for (let node = el; node; node = node.parentElement) parents.push({ tag: node.tagName, class: node.className, hidden: node.hidden, display: getComputedStyle(node).display, visibility: getComputedStyle(node).visibility });
      return parents;
    }));
    console.log("page text", (await page.locator("body").innerText()).slice(0, 3000));
    await page.screenshot({ path: join(shots, `${name}-failure.png`), fullPage: true });
    throw error;
  } finally {
    resumeHello.resolve();
    releaseRefresh.resolve();
    await context.close();
  }
}

let browser;
try {
  browser = await chromium.launch({ executablePath: flag("--chromium") || "/usr/bin/google-chrome", headless: true, args: ["--no-sandbox", "--disable-dev-shm-usage"] });
  const results = [];
  for (const theme of ["light", "dark"]) {
    results.push(await run(browser, 1280, 900, theme, "default"));
    results.push(await run(browser, 1280, 900, theme, "diagram"));
    results.push(await run(browser, 1280, 900, theme, "diagram", true));
    results.push(await run(browser, 390, 844, theme, "diagram"));
    results.push(...await runPanorama(browser, 1280, 900, theme));
    results.push(...await runPanorama(browser, 390, 844, theme));
    results.push(await run(browser, 1280, 900, theme));
    results.push(await run(browser, 390, 844, theme));
  }
  writeFileSync(join(shots, "results.json"), JSON.stringify({ base, results }, null, 2));
  console.log("PASS task-story browser verification");
} catch (error) {
  console.error("FAIL task-story Core browser verification", error);
  process.exitCode = 1;
} finally {
  await browser?.close();
  clearTimeout(watchdog);
}
