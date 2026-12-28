import { expectInsideViewport, expectNoHorizontalOverflow } from "./fixtures/assertions";
import { AT, expect, test } from "./fixtures/mock-hub";

interface Deferred {
  promise: Promise<void>;
  resolve: () => void;
}

function createDeferred(): Deferred {
  let resolve!: () => void;
  const promise = new Promise<void>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

interface MemoryRecord {
  id: string;
  type: "outcome" | "decision" | "pitfall";
  text: string;
  recorded_at: string;
}

const RECORDED_AT = "2026-11-28T06:00:00Z";

const MANAGERS_RESPONSE = {
  default: "assistant",
  managers: [
    {
      id: "assistant",
      name: "Persona",
      online: true,
      default: true,
      builtin: true,
    },
  ],
};

const PROJECTS_LIST = {
  items: [
    {
      kind: "projects",
      id: "persona-ui",
      name: "Persona Web",
      one_line: "Browser UI and regression verification.",
      relevance: 10,
      extra: "long · active",
      updated: AT,
    },
    {
      kind: "projects",
      id: "ops-runbook",
      name: "Ops Runbook",
      one_line: "Deployment checklists and rollback notes.",
      relevance: 6,
      extra: "long · active",
      updated: AT,
    },
  ],
  tags: [],
};

const PROJECT_DETAIL = {
  detail: {
    kind: "projects",
    id: "persona-ui",
    path: "~/.persona/data/projects/persona-ui",
    meta: { name: "Persona Web", status: "active" },
    summary: "# Persona Web\n\nBrowser UI and regression verification.",
  },
};

const INITIAL_MEMORY_RECORDS: MemoryRecord[] = [
  { id: "dec-1", type: "decision", text: "Serve the built web/dist bundle over local HTTP in browser E2E.", recorded_at: RECORDED_AT },
  { id: "pit-1", type: "pitfall", text: "Never fetch the personal fork while refreshing origin/main.", recorded_at: RECORDED_AT },
  { id: "out-1", type: "outcome", text: "Settings v2 alerts strip trailing HTTP status details.", recorded_at: RECORDED_AT },
  { id: "dec-2", type: "decision", text: "Fence project-memory list reads while retirement settles.", recorded_at: RECORDED_AT },
  { id: "pit-2", type: "pitfall", text: "Keep the pilot disclosure mounted while retiring the last record.", recorded_at: RECORDED_AT },
  { id: "out-2", type: "outcome", text: "Dual-viewport overflow checks passed at 1440px and 390px.", recorded_at: RECORDED_AT },
];

const EXTERNAL_FOLLOWUP_RECORD: MemoryRecord = {
  id: "out-3",
  type: "outcome",
  text: "Queued post-settle refresh picked up a concurrent project memory update.",
  recorded_at: "2026-11-28T07:45:00Z",
};

const VARIANTS = [
  { label: "1440x900 light", theme: "light", viewport: { width: 1440, height: 900 } },
  { label: "1440x900 dark", theme: "dark", viewport: { width: 1440, height: 900 } },
  { label: "390x844 light", theme: "light", viewport: { width: 390, height: 844 } },
  { label: "390x844 dark", theme: "dark", viewport: { width: 390, height: 844 } },
] as const;

for (const variant of VARIANTS) {
  test(`Project memory list, detail entry, retire confirmation, live refresh, and failure rollback at ${variant.label}`, async ({ openApp, page }, testInfo) => {
    await openApp({
      path: "/settings?tab=appearance",
      theme: variant.theme,
      viewport: { ...variant.viewport },
      apiOverride: (path) => (path === "/managers" ? MANAGERS_RESPONSE : undefined),
    });

    let records: MemoryRecord[] = INITIAL_MEMORY_RECORDS.map((r) => ({ ...r }));
    let memoryListGets = 0;
    let pushHubEvent: ((msg: Record<string, unknown>) => void) | null = null;
    const retireBodies: { recordId: string; body: unknown }[] = [];

    let retireMode: "hold-ok" | "hold-fail-500" = "hold-ok";
    let retireGate: Deferred | null = null;

    await page.routeWebSocket("**/api/v1/ws**", (ws) => {
      const send = (message: Record<string, unknown>) => ws.send(JSON.stringify(message));
      pushHubEvent = send;
      send({ type: "hello", server_version: "demo", hub_name: "Demo hub", features: [] });
      ws.onMessage((data) => {
        const msg = JSON.parse(String(data)) as Record<string, unknown>;
        if (msg.type === "app_ping") send({ type: "pong" });
      });
    });

    await page.route("**/api/v1/kb/projects", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      await route.fulfill({ json: PROJECTS_LIST });
    });

    await page.route("**/api/v1/kb/projects/persona-ui", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      await route.fulfill({ json: PROJECT_DETAIL });
    });

    await page.route("**/api/v1/kb/projects/persona-ui/lessons", async (route) => {
      await route.fulfill({ json: { enabled: true, lessons: [] } });
    });

    await page.route("**/api/v1/kb/projects/persona-ui/memory", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      memoryListGets += 1;
      await route.fulfill({ json: { records } });
    });

    await page.route("**/api/v1/kb/projects/persona-ui/memory/*", async (route) => {
      const req = route.request();
      if (req.method() !== "DELETE") {
        await route.fallback();
        return;
      }
      const recordId = decodeURIComponent(new URL(req.url()).pathname.split("/").pop() ?? "");
      retireBodies.push({ recordId, body: req.postDataJSON() });
      const gate = retireGate;
      if (gate) await gate.promise;

      if (retireMode === "hold-fail-500") {
        testInfo.annotations.push({ type: "expected-http-500", description: req.url() });
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({
            code: "internal",
            error: "storage write failed\ngoroutine 8 [running]:\nserver/internal/kb/memory.go:77",
          }),
        });
        return;
      }

      const afterRetire = records.filter((r) => r.id !== recordId);
      // Simulate an external project-memory update that will be picked up by the queued post-settle refresh.
      records = [EXTERNAL_FOLLOWUP_RECORD, ...afterRetire];
      await route.fulfill({
        json: {
          status: "created",
          record: { id: `tomb-${recordId}`, supersedes_id: recordId },
          records: afterRetire,
        },
      });
    });

    // 1. Open Knowledge projects list and click into the project detail entry.
    await page.goto("/kb/projects");
    const html = page.locator("html");
    expect(await html.evaluate((el) => el.classList.contains("dark"))).toBe(variant.theme === "dark");

    const projectLink = page.getByRole("link", { name: /Persona Web/ }).first();
    await expect(projectLink).toBeVisible();
    await projectLink.click();
    await expect(page).toHaveURL(/\/kb\/projects\/persona-ui$/);
    await expect(page.getByRole("heading", { name: "Persona Web" })).toBeVisible();

    // 2. Verify Project Memory list renders type labels, content, count, and "Show all" expansion.
    const memorySection = page.locator("section").filter({ has: page.getByText("Project memory", { exact: true }) }).first();
    await expect(memorySection).toBeVisible();
    await expect(memorySection.locator("li")).toHaveCount(5);
    await expect(memorySection).toContainText("Decision");
    await expect(memorySection).toContainText("Pitfall");
    await expect(memorySection).toContainText("Outcome");
    await expect(memorySection).toContainText(INITIAL_MEMORY_RECORDS[0].text);
    await expect(memorySection).not.toContainText(INITIAL_MEMORY_RECORDS[5].text);

    await memorySection.getByRole("button", { name: "Show all 6" }).click();
    await expect(memorySection.locator("li")).toHaveCount(6);
    await expect(memorySection).toContainText(INITIAL_MEMORY_RECORDS[5].text);
    await expectNoHorizontalOverflow(page);

    // 3. Click Retire on pit-1 -> verify confirm dialog preview -> submit with reason -> verify busy state & live refresh.
    const pitfallRow = memorySection.locator("li").filter({ hasText: INITIAL_MEMORY_RECORDS[1].text });
    await pitfallRow.getByRole("button", { name: "Retire", exact: true }).click();

    const dialog = page.getByRole("dialog", { name: "Retire this memory?" });
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText("Pitfall");
    await expect(dialog).toContainText(INITIAL_MEMORY_RECORDS[1].text);
    await expect(dialog).toContainText("New Agents and later tasks for this project will no longer receive it.");
    await expectInsideViewport(dialog);

    const reasonField = dialog.getByLabel("Reason (optional)");
    await reasonField.fill("Superseded by automated topology verification.");

    const confirmBtn = dialog.getByRole("button", { name: "Retire", exact: true });
    const cancelBtn = dialog.getByRole("button", { name: "Cancel", exact: true });
    const getsBeforeRetire = memoryListGets;
    retireMode = "hold-ok";
    retireGate = createDeferred();

    try {
      await confirmBtn.click();
      // Optimistic removal updates list immediately while confirm/cancel buttons guard against double-submit.
      await expect(confirmBtn).toBeDisabled();
      await expect(confirmBtn).toHaveAttribute("aria-busy", "true");
      await expect(cancelBtn).toBeDisabled();
      await expect(memorySection.locator("li")).toHaveCount(5);
      await expect(memorySection).not.toContainText(INITIAL_MEMORY_RECORDS[1].text);
      await expect.poll(() => retireBodies.length).toBe(1);
      // Clicking the disabled/busy Retire button again must not fire a duplicate DELETE.
      await confirmBtn.click({ force: true });
      await expect(confirmBtn).toBeDisabled();
      expect(retireBodies).toHaveLength(1);
      expect(retireBodies[0]).toEqual({
        recordId: "pit-1",
        body: { reason: "Superseded by automated topology verification." },
      });

      // Emit kb.changed while DELETE is in flight: browser queues refresh until retirement settles (PR #44729).
      expect(pushHubEvent, "Expected active mock-hub WebSocket connection").not.toBeNull();
      pushHubEvent!({ type: "kb.changed", kind: "projects", what: "memory", id: "persona-ui" });
      await page.evaluate(
        () => new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve()))),
      );
      expect(memoryListGets).toBe(getsBeforeRetire);
    } finally {
      retireGate.resolve();
      retireGate = null;
    }

    // Dialog closes cleanly, retired record stays gone, and queued post-settle refresh brings in the external update.
    await expect(dialog).toHaveCount(0);
    await expect.poll(() => memoryListGets).toBe(getsBeforeRetire + 1);
    await expect(memorySection).not.toContainText(INITIAL_MEMORY_RECORDS[1].text);
    await expect(memorySection).toContainText(EXTERNAL_FOLLOWUP_RECORD.text);
    await expect(memorySection.locator("li")).toHaveCount(6);
    await expectNoHorizontalOverflow(page);

    // 4. Click Retire on dec-1 -> inject HTTP 500 failure -> verify rollback, plain error fallback, and clean Cancel close.
    const decisionRow = memorySection.locator("li").filter({ hasText: INITIAL_MEMORY_RECORDS[0].text });
    await decisionRow.getByRole("button", { name: "Retire", exact: true }).click();
    await expect(dialog).toBeVisible();
    await expect(dialog).toContainText(INITIAL_MEMORY_RECORDS[0].text);

    retireMode = "hold-fail-500";
    retireGate = createDeferred();

    try {
      await confirmBtn.click();
      await expect(confirmBtn).toBeDisabled();
      await expect(confirmBtn).toHaveAttribute("aria-busy", "true");
      await expect(memorySection).not.toContainText(INITIAL_MEMORY_RECORDS[0].text);
    } finally {
      retireGate.resolve();
      retireGate = null;
    }

    // Failure keeps the dialog open with plain-language error (no raw stack trace), rolls back dec-1, and re-enables buttons.
    const errorAlert = dialog.locator('[role="alert"]');
    await expect(errorAlert).toBeVisible();
    await expect(errorAlert).toContainText("Couldn't retire:");
    await expect(errorAlert).toContainText("The service ran into a problem");
    await expect(errorAlert).not.toContainText("storage write failed");
    await expect(errorAlert).not.toContainText("goroutine");
    await expect(memorySection).toContainText(INITIAL_MEMORY_RECORDS[0].text);
    await expect(confirmBtn).toBeEnabled();
    await expect(cancelBtn).toBeEnabled();

    // Dismissing the dialog closes it cleanly without leaving broken state behind.
    await cancelBtn.click();
    await expect(dialog).toHaveCount(0);
    await expect(memorySection).toContainText(INITIAL_MEMORY_RECORDS[0].text);
    await expectNoHorizontalOverflow(page);
  });
}

for (const variant of VARIANTS) {
  test(`Pilot project memory load retry and last-record retire failure keep dialog mounted at ${variant.label}`, async ({ openApp, page }, testInfo) => {
    const soleRecord: MemoryRecord = {
      id: "solo-1",
      type: "decision",
      text: "Keep the pilot project-memory disclosure mounted while retiring the only record.",
      recorded_at: RECORDED_AT,
    };

    await openApp({
      path: "/settings?tab=appearance",
      theme: variant.theme,
      viewport: { ...variant.viewport },
      storage: { "persona.labs.project_workspace": "1" },
      apiOverride: (path) => (path === "/managers" ? MANAGERS_RESPONSE : undefined),
    });

    let listMode: "fail-500" | "ok" = "fail-500";
    let listGets = 0;
    let retireGate: Deferred | null = null;

    await page.route("**/api/v1/kb/projects", async (route) => {
      await route.fulfill({
        json: {
          items: [
            { kind: "projects", id: "solo-proj", name: "Solo Project", one_line: "Single-record memory check.", relevance: 9, updated: AT },
          ],
          tags: [],
        },
      });
    });

    await page.route("**/api/v1/kb/projects/solo-proj", async (route) => {
      await route.fulfill({
        json: {
          detail: {
            kind: "projects",
            id: "solo-proj",
            path: "~/.persona/data/projects/solo-proj",
            meta: { name: "Solo Project", status: "active" },
            summary: "# Solo Project",
          },
        },
      });
    });

    await page.route("**/api/v1/kb/projects/solo-proj/lessons", async (route) => {
      await route.fulfill({ json: { enabled: true, lessons: [] } });
    });

    await page.route("**/api/v1/kb/projects/solo-proj/memory", async (route) => {
      listGets += 1;
      if (listMode === "fail-500") {
        testInfo.annotations.push({ type: "expected-http-500", description: route.request().url() });
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({ code: "internal", error: "panic: memory index corrupted\ngoroutine 5 [running]" }),
        });
        return;
      }
      await route.fulfill({ json: { records: [soleRecord] } });
    });

    await page.route("**/api/v1/kb/projects/solo-proj/memory/solo-1", async (route) => {
      if (route.request().method() !== "DELETE") {
        await route.fallback();
        return;
      }
      const gate = retireGate;
      if (gate) await gate.promise;
      testInfo.annotations.push({ type: "expected-http-500", description: route.request().url() });
      await route.fulfill({
        status: 500,
        contentType: "application/json",
        body: JSON.stringify({ code: "internal", error: "panic: retire write failed\ngoroutine 12 [running]" }),
      });
    });

    await page.goto("/kb/projects/solo-proj");
    const html = page.locator("html");
    expect(await html.evaluate((el) => el.classList.contains("dark"))).toBe(variant.theme === "dark");
    await expect(page.getByRole("heading", { name: "Solo Project" })).toBeVisible();

    // Open Activity tab and expand the pilot Project memory disclosure.
    await page.getByRole("tab", { name: "Activity", exact: true }).click();
    const activityPanel = page.getByRole("tabpanel", { name: "Activity" });
    const memoryToggle = activityPanel.locator("button[aria-expanded]").filter({ hasText: "Project memory" }).first();
    await expect(memoryToggle).toBeVisible();
    await memoryToggle.click();

    // 1. Initial 500 shows plain-language error and Retry recovers the sole record.
    const loadAlert = activityPanel.locator('[role="alert"]').filter({ hasText: "Couldn't load project memory:" });
    await expect(loadAlert).toBeVisible();
    await expect(loadAlert).not.toContainText("panic");
    await expect(loadAlert).not.toContainText("goroutine");

    listMode = "ok";
    const getsBeforeRetry = listGets;
    await activityPanel.getByRole("button", { name: "Retry", exact: true }).click();
    await expect.poll(() => listGets).toBe(getsBeforeRetry + 1);
    await expect(loadAlert).toHaveCount(0);
    await expect(activityPanel.getByText(soleRecord.text)).toBeVisible();

    // 2. Retiring the sole record empties the optimistic list, yet pilot disclosure & confirm dialog remain mounted (PR #44660).
    await activityPanel.getByRole("button", { name: "Retire", exact: true }).click();
    const dialog = page.getByRole("dialog", { name: "Retire this memory?" });
    await expect(dialog).toBeVisible();
    await expectInsideViewport(dialog);

    const confirmBtn = dialog.getByRole("button", { name: "Retire", exact: true });
    const cancelBtn = dialog.getByRole("button", { name: "Cancel", exact: true });
    const emptyMessage = activityPanel.getByText("No active project memory yet.");
    retireGate = createDeferred();

    try {
      await confirmBtn.click();
      // Optimistic removal clears the sole record into the empty state while keeping the pilot disclosure and dialog mounted.
      await expect(memoryToggle).toBeVisible();
      await expect(activityPanel.getByText(soleRecord.text)).toHaveCount(0);
      await expect(emptyMessage).toBeVisible();
      await expect(dialog).toBeVisible();
      await expect(confirmBtn).toBeDisabled();
      await expect(confirmBtn).toHaveAttribute("aria-busy", "true");
    } finally {
      retireGate.resolve();
      retireGate = null;
    }

    // Failure rolls back the sole record, clears the empty state, and leaves the mounted dialog reporting the error until dismissed.
    const retireAlert = dialog.locator('[role="alert"]');
    await expect(retireAlert).toBeVisible();
    await expect(retireAlert).toContainText("Couldn't retire:");
    await expect(retireAlert).not.toContainText("panic");
    await expect(emptyMessage).toHaveCount(0);
    await expect(dialog.getByText(soleRecord.text)).toBeVisible();
    await expect(activityPanel.getByText(soleRecord.text)).toBeVisible();
    await expect(cancelBtn).toBeEnabled();

    await cancelBtn.click();
    await expect(dialog).toHaveCount(0);
    await expect(activityPanel.getByText(soleRecord.text)).toBeVisible();
    await expectNoHorizontalOverflow(page);
  });
}
