import { expectInsideViewport, expectNoHorizontalOverflow } from "./fixtures/assertions";
import { expect, MACHINE, MAIN_ID, MAIN_SESSION, test } from "./fixtures/mock-hub";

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

const ASSISTANT_PROFILE = {
  manager: "assistant",
  machine_id: MACHINE.id,
  main: MAIN_ID,
  cwd: "/demo/assistant",
  conversations: [MAIN_SESSION],
  tasks: [],
  memory: [],
  main_tasks_quiet: true,
  start_requested_tasks: true,
  task_workspace_preference: "prefer-existing",
  auto_supervision_mode: "outcomes",
  delivery_gate: "merged",
  orchestration_policy: "guided",
};

const ONBOARDING_READY = {
  duplicate: false,
  state: {
    version: 1,
    enabled: true,
    owner_id: "assistant",
    status: "in_progress",
    next_step_id: "model",
    steps: [
      { id: "computer", status: "completed", updated_at: "2026-11-28T07:30:00Z" },
      { id: "claude", status: "completed", updated_at: "2026-11-28T07:35:00Z" },
      { id: "model", status: "pending" },
      { id: "first_message", status: "pending" },
    ],
    receipts: [
      { id: "rcpt-start-1", device_id: "demo-browser", action: "start", created_at: "2026-11-28T07:25:00Z" },
    ],
  },
};

const CAPABILITY_MATRIX_READY = {
  version: 1,
  state: "degraded",
  capabilities: [
    { id: "model", state: "blocked", code: "no_model", next: "configure_model" },
    { id: "launcher", state: "ok" },
    { id: "hub", state: "ok" },
    { id: "push", state: "ok" },
    { id: "channel", state: "ok" },
  ],
};

const PRESET_CATALOG_READY = {
  presets: [
    {
      id: "daily",
      settings: [
        { key: "assistant.task_workspace_preference", value: { kind: "text", text: "prefer-existing" } },
        { key: "assistant.auto_supervision_mode", value: { kind: "text", text: "outcomes" } },
      ],
    },
    {
      id: "development",
      settings: [
        { key: "assistant.task_workspace_preference", value: { kind: "text", text: "prefer-new" } },
      ],
    },
  ],
};

const VARIANTS = [
  { label: "1440x900 light", theme: "light", viewport: { width: 1440, height: 900 } },
  { label: "1440x900 dark", theme: "dark", viewport: { width: 1440, height: 900 } },
  { label: "390x844 light", theme: "light", viewport: { width: 390, height: 844 } },
  { label: "390x844 dark", theme: "dark", viewport: { width: 390, height: 844 } },
] as const;

for (const variant of VARIANTS) {
  test(`Settings Assistant (Quick Start) & Automation 500 error recovery and busy Retry at ${variant.label}`, async ({ openApp, page }, testInfo) => {
    await openApp({
      path: "/settings?tab=appearance",
      theme: variant.theme,
      viewport: { ...variant.viewport },
      apiOverride: (path) => (path === "/managers" ? MANAGERS_RESPONSE : undefined),
    });

    let assistantMode: "fail-internal" | "fail-user-message" | "hold-ok" | "ok" = "fail-internal";
    let assistantGets = 0;
    let assistantRetryGate: Deferred | null = null;

    let onboardingMode: "fail-500" | "hold-ok" | "ok" = "fail-500";
    let onboardingGets = 0;
    let onboardingRetryGate: Deferred | null = null;

    let quickStartExtrasOk = false;

    await page.route("**/api/v1/assistant", async (route) => {
      const req = route.request();
      const url = new URL(req.url());
      if (req.method() !== "GET" || url.search !== "") {
        await route.fallback();
        return;
      }
      assistantGets += 1;
      if (assistantMode === "fail-internal") {
        testInfo.annotations.push({ type: "expected-http-500", description: req.url() });
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({
            code: "internal",
            error: "panic: nil pointer dereference\ngoroutine 42 [running]:\nserver/internal/hub/api.go:99",
          }),
        });
        return;
      }
      if (assistantMode === "fail-user-message") {
        testInfo.annotations.push({ type: "expected-http-500", description: req.url() });
        await route.fulfill({
          status: 500,
          headers: { "X-Request-Id": "req-auto-500" },
          contentType: "application/json",
          body: JSON.stringify({
            user_message: "Automation settings are temporarily unavailable.",
            error: "stack: server/internal/hub/assistant.go:88",
          }),
        });
        return;
      }
      if (assistantMode === "hold-ok") {
        const gate = assistantRetryGate;
        if (gate) await gate.promise;
        await route.fulfill({ json: ASSISTANT_PROFILE });
        return;
      }
      await route.fulfill({ json: ASSISTANT_PROFILE });
    });

    await page.route("**/api/v1/assistant/onboarding", async (route) => {
      const req = route.request();
      onboardingGets += 1;
      if (onboardingMode === "fail-500") {
        testInfo.annotations.push({ type: "expected-http-500", description: req.url() });
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({
            code: "internal",
            error: "panic: onboarding store closed\ngoroutine 17 [running]",
          }),
        });
        return;
      }
      if (onboardingMode === "hold-ok") {
        const gate = onboardingRetryGate;
        if (gate) await gate.promise;
      }
      await route.fulfill({ json: ONBOARDING_READY });
    });

    await page.route("**/api/v1/assistant/capability-matrix", async (route) => {
      if (!quickStartExtrasOk) {
        testInfo.annotations.push({ type: "expected-http-500", description: route.request().url() });
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({ code: "internal", error: "panic: matrix probe failed" }),
        });
        return;
      }
      await route.fulfill({ json: CAPABILITY_MATRIX_READY });
    });

    await page.route("**/api/v1/assistant/onboard-presets", async (route) => {
      if (!quickStartExtrasOk) {
        testInfo.annotations.push({ type: "expected-http-500", description: route.request().url() });
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({ code: "internal", error: "panic: preset catalog failed" }),
        });
        return;
      }
      await route.fulfill({ json: PRESET_CATALOG_READY });
    });

    const home = page.locator("[data-settings-v2]");
    const html = page.locator("html");

    // 1. Navigate to Assistant settings (includes Quick Start & Setup).
    if (variant.viewport.width === 390) {
      await home.locator("header").getByRole("button", { name: "Back" }).click();
      await home.locator("[data-settings-v2-mobile-list]").getByRole("button", { name: /^Assistant/ }).click();
    } else {
      await home.locator('[data-settings-v2-tab="assistant"]').click();
    }

    await expect(page).toHaveURL(/\/settings\?tab=assistant$/);
    expect(await html.evaluate((el) => el.classList.contains("dark"))).toBe(variant.theme === "dark");

    // Verify Assistant page plain-language error (no raw stack trace, no HTTP status tail).
    const assistantAlert = home.locator('[role="alert"]').filter({ hasText: "The service ran into a problem" }).first();
    await expect(assistantAlert).toBeVisible();
    await expect(assistantAlert).not.toContainText("panic");
    await expect(assistantAlert).not.toContainText("goroutine");
    await expect(assistantAlert).not.toContainText("api.go");
    await expect(assistantAlert).not.toContainText("HTTP 500");

    // Verify Quick Start onboarding plain-language error (no raw stack trace or blank section).
    const onboardingError = home.locator("[data-onboarding-load-error]");
    await expect(onboardingError).toBeVisible();
    await expect(onboardingError).toContainText("Could not load setup guide right now.");
    await expect(onboardingError).not.toContainText("panic");
    await expect(onboardingError).not.toContainText("goroutine");
    await expectInsideViewport(assistantAlert);
    await expectNoHorizontalOverflow(page);

    // 2. Click Assistant Retry while request is held: button enters busy + disabled state and blocks duplicates.
    const assistantReadsBeforeRetry = assistantGets;
    const assistantRetryBtn = assistantAlert.locator("..").getByRole("button", { name: "Retry", exact: true });
    assistantRetryGate = createDeferred();
    assistantMode = "hold-ok";

    try {
      await assistantRetryBtn.click();
      await expect(assistantRetryBtn).toBeDisabled();
      await expect(assistantRetryBtn).toHaveAttribute("aria-busy", "true");
      await expect(assistantAlert).toBeVisible();
      await expect.poll(() => assistantGets).toBe(assistantReadsBeforeRetry + 1);
      // Clicking the disabled/busy Retry button again must not fire a duplicate request.
      await assistantRetryBtn.click({ force: true });
      await expect(assistantRetryBtn).toBeDisabled();
      expect(assistantGets).toBe(assistantReadsBeforeRetry + 1);
    } finally {
      assistantMode = "ok";
      assistantRetryGate.resolve();
      assistantRetryGate = null;
    }

    // Recovered Assistant page clears the alert and renders hero metadata cleanly.
    await expect(assistantAlert).toHaveCount(0);
    const hero = home.locator("[data-settings-assistant-hero]");
    await expect(hero).toBeVisible();
    await expect(hero).toContainText("Persona");
    await expect(hero).toContainText("Demo Mac");
    await expect(hero).toContainText("Online");
    await expectNoHorizontalOverflow(page);

    // 3. Recover Quick Start onboarding and verify Refresh enters busy + disabled state while retrying.
    const onboardingReadsBeforeRetry = onboardingGets;
    const quickStartRefresh = home.getByTestId("quickstart-refresh");
    onboardingRetryGate = createDeferred();
    onboardingMode = "hold-ok";
    quickStartExtrasOk = true;

    try {
      await onboardingError.getByRole("button", { name: "Retry", exact: true }).click();
      await expect(quickStartRefresh).toBeDisabled();
      await expect(quickStartRefresh).toHaveAttribute("aria-busy", "true");
      await expect.poll(() => onboardingGets).toBe(onboardingReadsBeforeRetry + 1);
    } finally {
      onboardingMode = "ok";
      onboardingRetryGate.resolve();
      onboardingRetryGate = null;
    }

    await expect(onboardingError).toHaveCount(0);
    const onboardingReady = home.locator('[data-quickstart-onboarding="in_progress"]');
    await expect(onboardingReady).toBeVisible();
    await expect(onboardingReady).toContainText("Pick an AI model");
    await expect(onboardingReady.locator("[data-onboarding-step]")).toHaveCount(4);
    await home.getByTestId("quickstart-advanced-toggle").click();
    await expect(home.locator('[data-quickstart-matrix="degraded"]')).toBeVisible();
    await expect(home.locator('[data-preset-card="daily"]')).toBeVisible();
    await expectNoHorizontalOverflow(page);

    // 4. Navigate to Automation settings via real Settings UI and verify user_message HTTP 500 tail stripping + busy Retry.
    assistantMode = "fail-user-message";
    if (variant.viewport.width === 390) {
      await home.locator("header").getByRole("button", { name: "Back" }).click();
      await home.locator("[data-settings-v2-mobile-list]").getByRole("button", { name: /^Automation/ }).click();
    } else {
      await home.locator('[data-settings-v2-tab="automation"]').click();
    }

    await expect(page).toHaveURL(/\/settings\?tab=automation$/);
    const automationAlert = home.locator('[role="alert"]').filter({ hasText: "Automation settings are temporarily unavailable." });
    await expect(automationAlert).toBeVisible();
    await expect(automationAlert).not.toContainText("HTTP 500");
    await expect(automationAlert).not.toContainText("req-auto-500");
    await expect(automationAlert).not.toContainText("assistant.go");
    await expectInsideViewport(automationAlert);
    await expectNoHorizontalOverflow(page);

    const automationReadsBeforeRetry = assistantGets;
    const automationRetryBtn = automationAlert.locator("..").getByRole("button", { name: "Retry", exact: true });
    assistantRetryGate = createDeferred();
    assistantMode = "hold-ok";

    try {
      await automationRetryBtn.click();
      await expect(automationRetryBtn).toBeDisabled();
      await expect(automationRetryBtn).toHaveAttribute("aria-busy", "true");
      await expect(automationAlert).toBeVisible();
      await expect.poll(() => assistantGets).toBe(automationReadsBeforeRetry + 1);
      await automationRetryBtn.click({ force: true });
      await expect(automationRetryBtn).toBeDisabled();
      expect(assistantGets).toBe(automationReadsBeforeRetry + 1);
    } finally {
      assistantMode = "ok";
      assistantRetryGate.resolve();
      assistantRetryGate = null;
    }

    await expect(automationAlert).toHaveCount(0);
    await expect(home.locator('[data-settings-row="quiet-tasks"]')).toBeVisible();
    await expect(home.locator('[data-settings-row="delivery-gate"]')).toBeVisible();
    await expectNoHorizontalOverflow(page);
  });

  test(`Settings Notifications & General (Lark chat picker) 500 error recovery and busy Retry at ${variant.label}`, async ({ openApp, page }, testInfo) => {
    await openApp({
      path: "/settings?tab=appearance",
      theme: variant.theme,
      viewport: { ...variant.viewport },
      features: ["lark", "messaging"],
      apiOverride: (path) => (path === "/managers" ? MANAGERS_RESPONSE : undefined),
    });

    let prefsMode: "fail-500" | "hold-ok" | "ok" = "fail-500";
    let prefsGets = 0;
    let prefsRetryGate: Deferred | null = null;

    let messagingMode: "fail-500" | "hold-ok" | "ok" = "fail-500";
    let messagingGets = 0;
    let messagingRetryGate: Deferred | null = null;

    let larkChatsMode: "fail-500" | "hold-ok" | "ok" = "fail-500";
    let larkChatsGets = 0;
    let larkRetryGate: Deferred | null = null;

    await page.route("**/api/v1/devices/*/prefs", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      prefsGets += 1;
      if (prefsMode === "fail-500") {
        testInfo.annotations.push({ type: "expected-http-500", description: route.request().url() });
        await route.fulfill({
          status: 500,
          headers: { "X-Request-Id": "req-prefs-500" },
          contentType: "application/json",
          body: JSON.stringify({
            user_message: "Notification preferences are temporarily unavailable.",
            error: "sqlite: database table is locked",
          }),
        });
        return;
      }
      if (prefsMode === "hold-ok") {
        const gate = prefsRetryGate;
        if (gate) await gate.promise;
      }
      await route.fulfill({
        json: {
          input: true,
          done: "long",
          long_turn_seconds: 60,
          quiet: { enabled: false, start: "23:00", end: "07:00" },
        },
      });
    });

    await page.route("**/api/v1/messaging", async (route) => {
      if (route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      messagingGets += 1;
      if (messagingMode === "fail-500") {
        testInfo.annotations.push({ type: "expected-http-500", description: route.request().url() });
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({
            code: "internal",
            error: "panic: nil messaging registry\ngoroutine 11 [running]",
          }),
        });
        return;
      }
      if (messagingMode === "hold-ok") {
        const gate = messagingRetryGate;
        if (gate) await gate.promise;
      }
      await route.fulfill({
        json: {
          sources: [
            { id: "lark", name: "Lark", extension: "lark", capabilities: ["send", "read"] },
          ],
        },
      });
    });

    await page.route("**/api/v1/lark/pinned", async (route) => {
      await route.fulfill({ json: { conversations: [] } });
    });

    await page.route("**/api/v1/lark/conversations**", async (route) => {
      larkChatsGets += 1;
      if (larkChatsMode === "fail-500") {
        testInfo.annotations.push({ type: "expected-http-500", description: route.request().url() });
        await route.fulfill({
          status: 500,
          contentType: "application/json",
          body: JSON.stringify({
            code: "internal",
            error: "panic: lark gateway unavailable\ngoroutine 23 [running]",
          }),
        });
        return;
      }
      if (larkChatsMode === "hold-ok") {
        const gate = larkRetryGate;
        if (gate) await gate.promise;
      }
      await route.fulfill({
        json: {
          conversations: [
            { id: "oc_release", name: "Release Coordination", is_group: true },
            { id: "oc_design", name: "Design Review", is_group: true },
          ],
        },
      });
    });

    // 1. Navigate to Notifications with Message Sources expanded via hash.
    await page.goto("/settings?tab=notifications#messages-sources");
    const home = page.locator("[data-settings-v2]");
    const html = page.locator("html");
    expect(await html.evaluate((el) => el.classList.contains("dark"))).toBe(variant.theme === "dark");

    // Verify notification prefs failure row shows plain-language error (HTTP 500 tail stripped).
    const notifyErrorRow = home.locator('[data-settings-row="notify-input"]');
    await expect(notifyErrorRow).toBeVisible();
    await expect(notifyErrorRow).toContainText("Couldn't load notification settings");
    await expect(notifyErrorRow).toContainText("Notification preferences are temporarily unavailable.");
    await expect(notifyErrorRow).not.toContainText("HTTP 500");
    await expect(notifyErrorRow).not.toContainText("req-prefs-500");
    await expect(notifyErrorRow).not.toContainText("sqlite");

    // Verify messaging sources failure row shows plain-language error and Retry button.
    const messagingRetryBtn = home.getByTestId("messaging-sources-retry");
    await expect(messagingRetryBtn).toBeVisible();
    const messagesGroup = home.locator('[data-settings-group="messages-sources"]');
    await expect(messagesGroup).toContainText("Couldn’t load messaging sources");
    await expect(messagesGroup).not.toContainText("panic");
    await expect(messagesGroup).not.toContainText("goroutine");
    await expectNoHorizontalOverflow(page);

    // 2. Click Messaging Sources Retry while request is held: button enters busy + disabled state.
    const messagingReadsBeforeRetry = messagingGets;
    messagingRetryGate = createDeferred();
    messagingMode = "hold-ok";

    try {
      await messagingRetryBtn.click();
      await expect(messagingRetryBtn).toBeDisabled();
      await expect(messagingRetryBtn).toHaveAttribute("aria-busy", "true");
      await expect.poll(() => messagingGets).toBe(messagingReadsBeforeRetry + 1);
      await messagingRetryBtn.click({ force: true });
      await expect(messagingRetryBtn).toBeDisabled();
      expect(messagingGets).toBe(messagingReadsBeforeRetry + 1);
    } finally {
      messagingMode = "ok";
      messagingRetryGate.resolve();
      messagingRetryGate = null;
    }

    await expect(messagingRetryBtn).toHaveCount(0);
    const larkSource = home.locator('[data-messaging-source="lark"]');
    await expect(larkSource).toBeVisible();
    await expect(larkSource).toContainText("Lark");
    await expect(larkSource).toContainText("Read & send");

    // 3. Click Notification Prefs Retry while request is held: transitions to spinner, then renders controls cleanly.
    const prefsReadsBeforeRetry = prefsGets;
    const notifyRetryBtn = notifyErrorRow.getByRole("button", { name: "Retry", exact: true });
    prefsRetryGate = createDeferred();
    prefsMode = "hold-ok";

    try {
      await notifyRetryBtn.click();
      await expect(notifyRetryBtn).toHaveCount(0);
      await expect.poll(() => prefsGets).toBe(prefsReadsBeforeRetry + 1);
    } finally {
      prefsMode = "ok";
      prefsRetryGate.resolve();
      prefsRetryGate = null;
    }

    await expect(home.locator('[data-settings-row="notify-input"]').getByRole("switch", { name: "When something needs you" })).toBeVisible();
    await expect(home.locator('[data-settings-row="notify-done"]').getByRole("radiogroup", { name: "When an agent finishes" })).toBeVisible();
    await expectNoHorizontalOverflow(page);

    // 4. Navigate to General settings via real Settings UI and verify Translation Lark chat picker error -> loading -> recovery.
    if (variant.viewport.width === 390) {
      await home.locator("header").getByRole("button", { name: "Back" }).click();
      await home.locator("[data-settings-v2-mobile-list]").getByRole("button", { name: /^General/ }).click();
    } else {
      await home.locator('[data-settings-v2-tab="general"]').click();
    }

    await expect(page).toHaveURL(/\/settings\?tab=general$/);
    const translationGroup = home.locator('[data-settings-group="settings-translation"]');
    await translationGroup.getByRole("button", { name: "Translation", exact: true }).click();
    const autoTranslateSwitch = home.locator('[data-settings-row="translate-auto"]').getByRole("switch", { name: "Auto-translate" });
    await expect(autoTranslateSwitch).toBeVisible();
    await autoTranslateSwitch.click();
    const larkChatsRow = home.locator('[data-settings-row="translate-lark-chats"]');
    await expect(larkChatsRow).toBeVisible();
    await larkChatsRow.click();

    const pickerDialog = page.getByRole("dialog", { name: "Chats to translate" });
    await expect(pickerDialog).toBeVisible();
    await expectInsideViewport(pickerDialog);

    const larkError = pickerDialog.locator("[data-lark-chat-load-error]");
    await expect(larkError).toBeVisible();
    await expect(larkError).toContainText("The service ran into a problem");
    await expect(larkError).not.toContainText("panic");
    await expect(larkError).not.toContainText("goroutine");

    const larkReadsBeforeRetry = larkChatsGets;
    const larkRetryBtn = pickerDialog.getByTestId("lark-chat-retry");
    larkRetryGate = createDeferred();
    larkChatsMode = "hold-ok";

    try {
      await larkRetryBtn.click();
      // Retrying clears the stale error banner and shows the loading state while the new list is in flight.
      await expect(larkError).toHaveCount(0);
      await expect(pickerDialog.getByText("Loading Lark chats")).toBeVisible();
      await expect.poll(() => larkChatsGets).toBe(larkReadsBeforeRetry + 1);
    } finally {
      larkChatsMode = "ok";
      larkRetryGate.resolve();
      larkRetryGate = null;
    }

    await expect(pickerDialog.getByRole("checkbox", { name: /Release Coordination/ })).toBeVisible();
    await expect(pickerDialog.getByRole("checkbox", { name: /Design Review/ })).toBeVisible();
    await pickerDialog.getByRole("button", { name: "Cancel", exact: true }).click();
    await expect(pickerDialog).toHaveCount(0);
    await expectNoHorizontalOverflow(page);
  });
}
