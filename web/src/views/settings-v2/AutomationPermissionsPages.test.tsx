/// <reference types="node" />
// @vitest-environment jsdom
// Unit tests for Settings v2 AutomationPage and PermissionsPage (#23508).
import { readFileSync } from "node:fs";
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

const mediaState = vi.hoisted(() => ({ phone: false }));
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (query.includes("max-width")) return mediaState.phone;
      return false;
    },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { connectModuleHub, MODULES_FEATURE, registerModule, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches, setModuleSwitchedOff } from "../../core/module-switch";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { loadPages } from "../../lib/lazy-page";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import {
  readCompactionDraft,
  resetCompactionDraftMemoryForTest,
  resetCompactionDraftsForTest,
  writeCompactionDraft,
} from "../../lib/settings/compaction-drafts";
import { writeCompactionSingleEditorLab } from "../../lib/settings/compaction-single-editor-lab";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { getState, reset as resetStore, subscribe } from "../../lib/store";
import * as AutomationPageModule from "./AutomationPage";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;
let authAnswer: (() => Response | Promise<Response>) | undefined;
let authReads: { headers: Record<string, string>; signal: AbortSignal | null }[];

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const automationFoldAnchors = ["workspace-naming", "agents", "advanced-automation", "auto-compaction"] as const;

function automationGroup(anchor: string) {
  const group = host.querySelector<HTMLElement>(`[data-settings-group="${anchor}"]`);
  expect(group, anchor).not.toBeNull();
  return group!;
}

function automationGroupToggle(anchor: string) {
  const toggle = automationGroup(anchor).querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]');
  expect(toggle, anchor).not.toBeNull();
  return toggle!;
}

function expectAutomationGroupOpen(anchor: string, open: boolean) {
  expect(automationGroupToggle(anchor).getAttribute("aria-expanded"), anchor).toBe(String(open));
  const body = automationGroup(anchor).querySelector(".rounded-card");
  expect(body, anchor).not.toBeNull();
  expect(body!.closest("[inert]") !== null, anchor).toBe(!open);
}

async function expandAutomationGroup(anchor: string) {
  const toggle = automationGroupToggle(anchor);
  if (toggle.getAttribute("aria-expanded") !== "true") {
    await act(async () => toggle.click());
    await flush();
  }
  expectAutomationGroupOpen(anchor, true);
}

async function settleAutomationFold() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 500));
  });
  await flush();
}

async function renderAutomation(path = "/settings?tab=automation") {
  history.replaceState(null, "", path);
  await act(async () => root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>));
  await act(async () => vi.dynamicImportSettled());
  await flush();
}

function installMockObservers(scrollerWidth = 1080) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }

  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }

  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

const fullAssistantProfile = {
  manager: "assistant",
  main_tasks_quiet: true,
  main_background_folded: true,
  interject_background: false,
  fold_routine_relay_replies: true,
  recent_task_chats: false,
  next_suggestions: false,
  idle_auto_rotate: true,
  idle_auto_rotate_minutes: 60,
  idle_auto_rotate_turns: 40,
  idle_auto_rotate_days: 7,
  start_requested_tasks: true,
  workspace_naming_version: "workspace-naming/v1",
  task_workspace_preference: "prefer-existing",
  agent_reply_wake_default: "immediate",
  workspace_cleanup_retention: "24h",
  agent_auto_naming: true,
  agent_auto_naming_max: 2,
  agent_auto_naming_interval_hours: 24,
  agent_tasks: false,
  close_ended_terminals: false,
  agent_card_supervision: "main_only",
  inbox_signals: true,
  inbox_todo_forward: false,
  idle_close_hours: 12,
  archive_closed_days: 14,
  main_supervises_own_tasks: false,
  auto_supervision_mode: "all",
  supervision_triage: false,
  supervision_digest_enabled: false,
  supervision_batch_minutes: 10,
  supervision_todo_interval_minutes: 10,
  supervision_dedup_window_minutes: 30,
  stale_todo_enabled: true,
  stale_todo_after_minutes: 1440,
  stale_todo_brief_after_minutes: 4320,
  stale_todo_owner_after_minutes: 10080,
  delivery_gate: "merged",
  orchestration_policy: "guided",
  claude_interactive: false,
  main_compact_window: 400_000,
  idle_auto_compact: true,
  idle_auto_compact_minutes: 30,
  idle_auto_compact_tokens: 300_000,
  agy_idle_auto_compact: true,
  agy_idle_auto_compact_minutes: 10,
  agy_idle_auto_compact_tokens: 200_000,
  idle_release_minutes: 20,
  default_permission_mode: "default",
  readonly_mode: "sandbox",
  approval_mirror_main: true,
  approval_inline_preview: true,
  rule_suggestions_enabled: true,
  approval_inline_preview_max_chars: 8000,
  approval_plain_explain: true,
  owner_reply_approval: false,
  persistent_owner_action_cards: false,
  owner_reply_approval_phrases: ["approve", "confirm"],
};

const modelConfigPayload = {
  default_permission_mode: "default",
  providers: [
    { id: "claude-main", name: "Claude", kind: "launcher", agent: "claude", permission_modes: ["default", "plan", "bypassPermissions"] },
  ],
  purposes: [
    {
      id: "assistant",
      name: "New Persona chats",
      kind: "launcher",
      fields: ["permission_mode"],
      effective: { provider: "claude-main", permission_mode: "default" },
      effective_permission: { mode: "default", source_kind: "global_default", source_label: "Global default" },
      revision: 1,
    },
    {
      id: "agent.new",
      name: "Coding Agents",
      kind: "launcher",
      fields: ["permission_mode"],
      effective: { provider: "claude-main", permission_mode: "default" },
      effective_permission: { mode: "default", source_kind: "global_default", source_label: "Global default" },
      revision: 1,
    },
  ],
};

function installApiMock(
  onPut?: (url: string, body: Record<string, unknown>) => unknown,
  {
    inboxTwinEnabled = true,
    profile = fullAssistantProfile,
    onGet,
  }: {
    inboxTwinEnabled?: boolean;
    profile?: Partial<typeof fullAssistantProfile> & { agent_cards_to_owner?: boolean };
    onGet?: () => unknown;
  } = {},
) {
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const raw = String(input);
    const path = raw.split("?")[0];
    const method = (init?.method ?? "GET").toUpperCase();
    if (method === "PUT" && path.endsWith("/assistant")) {
      const parsed = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
      const override = onPut?.(path, parsed);
      return json(override ?? { ...profile, ...parsed });
    }
    if (path.endsWith("/assistant")) return onGet ? onGet() : json(profile);
    if (path.endsWith("/assistant/tasks")) {
      return json({
        tasks: [
          { id: "t1", title: "Morning brief", enabled: true, cron: "0 9 * * *" },
        ],
      });
    }
    if (path.endsWith("/settings/inbox-twin")) {
      if (method === "PUT") inboxTwinEnabled = JSON.parse(String(init?.body)).enabled;
      return json({ enabled: inboxTwinEnabled, writable: true });
    }
    if (path.endsWith("/agents/triage")) {
      return json({ enabled: true, auto_continue: false, wake: false, decide: true, reply_reminder: true });
    }
    if (path.endsWith("/model-config")) return json(modelConfigPayload);
    if (path.endsWith("/assistant/outbound-messages")) return json({ identity: "bot", privacy: "rules_and_model" });
    if (path.endsWith("/assistant/standing-authorizations")) return json({ revision: 2, authorizations: [] });
    if (path.endsWith("/managers")) return json({ default: "assistant", managers: [{ id: "assistant", name: "Personal", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true }] });
    if (path.endsWith("/connectors/github/auth")) {
      authReads.push({ headers: Object.fromEntries(new Headers(init?.headers).entries()), signal: init?.signal ?? null });
      return authAnswer?.() ?? json({ source: "device", machines: [] });
    }
    return json({});
  });
  vi.stubGlobal("fetch", fetcher);
  return fetcher;
}

beforeAll(async () => {
  await Promise.all([loadPages(), import("../../ui/WorkspaceNaming")]);
});

beforeEach(async () => {
  mediaState.phone = false;
  authAnswer = undefined;
  authReads = [];
  localStorage.clear();
  connectModuleHub(getState, subscribe);
  forgetModuleSwitches();
  resetModulesForTest();
  resetStore();
  writeSettingsScrollMode(false);
  resetManagerChoice();
  setRosterDefault("assistant");
  await initI18n("en");
  installMockObservers(1080);

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  resetStore();
  resetModulesForTest();
  forgetModuleSwitches();
  resetCompactionDraftsForTest();
  sessionStorage.clear();
  localStorage.clear();
  writeSettingsScrollMode(false);
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe.each([false, true])("Settings v2 reply search (narrow screen: %s)", (phone) => {
  it.each([
    ["follow-up-behavior", "automation", "settings-assistantsettings.follow_up_behavior"],
    ["owner-reply-approval", "safety", "settings-assistantsettings.owner_approval_title"],
    ["triage-reply-reminder", "automation", "settings-triagesettings.reply_reminder"],
  ])("shows the category and scrolls to %s on %s", async (anchor, category, labelKey) => {
    await initI18n("zh-Hans");
    installApiMock();
    mediaState.phone = phone;
    history.replaceState(null, "", "/settings");
    const scrolled: { element: HTMLElement; block?: ScrollLogicalPosition }[] = [];
    const originalScroll = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = function (options) {
      scrolled.push({ element: this, block: typeof options === "object" ? options.block : undefined });
    };
    onTestFinished(() => { HTMLElement.prototype.scrollIntoView = originalScroll; });
    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });

    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, "回复");
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });

    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((button) => button.textContent?.includes(t(labelKey)));
    expect(result?.textContent).toBe(`${t(`settings-v2.cat_${category}`)}›${t(labelKey)}`);
    await act(async () => result!.click());
    await flush();

    expect(location.search + location.hash).toBe(`?tab=${category}#${anchor}`);
    expect(host.querySelector("h1")?.textContent).toBe(t(`settings-v2.cat_${category}`));
    const target = host.querySelector<HTMLElement>(`[data-settings-row="${anchor}"], [data-settings-group="${anchor}"]`);
    expect(target).not.toBeNull();
    expect(scrolled).toContainEqual({ element: target, block: target?.hasAttribute("data-settings-row") ? "center" : "start" });
    const highlighted = target?.hasAttribute("data-settings-advanced")
      ? target.querySelector<HTMLElement>(":scope > div")
      : target?.querySelector<HTMLElement>(":scope > .rounded-card") ?? target;
    expect(highlighted?.style.boxShadow).toContain("var(--accent)");
  });
});

describe("Settings v2 lazy chunk boundaries", () => {
  it.each([
    ["automation", "orchestration-policy"],
    ["safety", "outbound-messages"],
    ["safety", "standing-authorizations"],
  ])("highlights the live control at /settings/%s#%s", async (category, anchor) => {
    installApiMock();
    history.replaceState(null, "", `/settings/${category}#${anchor}`);
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await act(async () => vi.dynamicImportSettled());
    await flush();
    const target = host.querySelector<HTMLElement>(`[data-settings-row="${anchor}"], [data-settings-group="${anchor}"] > .rounded-card`);
    expect(target?.style.boxShadow).toContain("var(--accent)");
  });

  it("keeps InboxTwinSettings, OutboundMessages, and StandingAuthorizations behind dynamic imports and PageBoundary + Suspense", () => {
    const automationSrc = readFileSync("src/views/settings-v2/AutomationPage.tsx", "utf8");
    const permissionsSrc = readFileSync("src/views/settings-v2/PermissionsPage.tsx", "utf8");
    const categorySrc = readFileSync("src/views/settings-v2/CategoryContent.tsx", "utf8");

    expect(automationSrc).not.toMatch(/^import[^;]*from\s+["'][^"']*InboxTwinSettings["']/m);
    expect(automationSrc).toMatch(/import\(\s*["']\.\.\/settings\/InboxTwinSettings["']\s*\)/);
    expect(automationSrc).toMatch(/<PageBoundary page="inbox-twin">[\s\S]*?<Suspense[\s\S]*?<InboxTwinSettings /);

    expect(permissionsSrc).not.toMatch(/^import[^;]*from\s+["'][^"']*OutboundMessages["']/m);
    expect(permissionsSrc).not.toMatch(/^import[^;]*from\s+["'][^"']*StandingAuthorizations["']/m);
    expect(permissionsSrc).toMatch(/import\(\s*["']\.\.\/settings\/OutboundMessages["']\s*\)/);
    expect(permissionsSrc).toMatch(/import\(\s*["']\.\.\/settings\/StandingAuthorizations["']\s*\)/);
    expect(permissionsSrc).toMatch(/<PageBoundary page="outbound-messages">[\s\S]*?<Suspense[\s\S]*?<OutboundMessages /);
    expect(permissionsSrc).toMatch(/<PageBoundary page="standing-authorizations">[\s\S]*?<Suspense[\s\S]*?<StandingAuthorizations /);

    // CategoryContent mounts only AutomationPage and PermissionsPage without legacy AssistantSettings on these cases
    expect(categorySrc).toContain("<AutomationPage");
    expect(categorySrc).toContain("<PermissionsPage");
    expect(categorySrc).not.toContain("function AutomationV2");
    expect(categorySrc).not.toContain("function SafetyV2");
  });
});

describe("Settings v2 prerequisites", () => {
  async function open(tab: "automation" | "safety" = "automation") {
    history.replaceState(null, "", `/settings?tab=${tab}`);
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await act(async () => vi.dynamicImportSettled());
    await flush();
  }

  const row = (anchor: string) => host.querySelector<HTMLElement>(`[data-settings-row="${anchor}"]`)!;
  const toggle = (anchor: string) => row(anchor).querySelector<HTMLButtonElement>('[role="switch"]')!;
  const namedToggle = (key: string) => host.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t(key)}"]`)!;
  const description = (control: HTMLElement) => document.getElementById(control.getAttribute("aria-describedby") ?? "");
  const change = (select: HTMLSelectElement, value: string) => act(async () => {
    select.value = value;
    select.dispatchEvent(new Event("change", { bubbles: true }));
  });

  it.each([false, true])("allows ordinary and explicit hints to wrap (narrow: %s)", async (narrow) => {
    mediaState.phone = narrow;
    installApiMock();
    await open();

    for (const anchor of ["watches", "background-folded"]) {
      const hint = row(anchor).querySelector("[data-row-hint]")!;
      expect(hint.classList.contains("whitespace-normal")).toBe(true);
      expect(hint.classList.contains("truncate")).toBe(false);
      expect(hint.hasAttribute("data-compact-hint")).toBe(false);
    }
    expect(row("background-folded").textContent).toContain(t("settings-assistantsettings.background_folded_footer"));
  });

  it("updates the Inbox sync hint when AI twin changes without changing the sync choice", async () => {
    const writes: Record<string, unknown>[] = [];
    installApiMock((_path, patch) => { writes.push(patch); }, { inboxTwinEnabled: false });
    await open();
    await expandAutomationGroup("agents");
    const child = namedToggle("settings-assistantsettings.inbox_signals");
    expect(child.disabled).toBe(false);
    expect(child.getAttribute("aria-checked")).toBe("true");
    expect(child.classList.contains("opacity-60")).toBe(true);
    expect(description(child)?.textContent).toBe(t("settings-assistantsettings.inbox_signals_inactive_hint"));

    await act(async () => toggle("inbox-twin").click());
    expect(child.classList.contains("opacity-60")).toBe(false);
    expect(description(child)?.textContent).toBe(t("settings-assistantsettings.inbox_signals_hint"));
    expect(child.getAttribute("aria-checked")).toBe("true");

    await act(async () => toggle("inbox-twin").click());
    expect(child.classList.contains("opacity-60")).toBe(true);
    await act(async () => child.click());
    expect(writes).toEqual([{ inbox_signals: false }]);
  });

  it.each(["idle-auto-compact", "agy-idle-auto-compact"])("softens the two fields below %s while keeping release available", async (anchor) => {
    installApiMock();
    await open();
    await expandAutomationGroup("auto-compaction");
    const minutes = row(anchor).nextElementSibling!;
    const threshold = minutes.nextElementSibling!;
    const release = row("idle-release").querySelector("input")!;

    await act(async () => toggle(anchor).click());
    for (const field of [minutes, threshold]) {
      expect(field.querySelector("input")?.disabled).toBe(true);
      expect(field.querySelector("[data-row-label]")?.classList.contains("text-ink-2")).toBe(true);
    }
    expect(release.disabled).toBe(false);
    expect(description(release)?.textContent).toContain(t("settings-autocompact.release_hint"));
    const savedThreshold = threshold.querySelector("input")!.value;

    await act(async () => toggle(anchor).click());
    expect(minutes.querySelector("input")?.disabled).toBe(false);
    expect(threshold.querySelector("input")?.disabled).toBe(false);
    expect(threshold.querySelector("input")?.value).toBe(savedThreshold);
  });

  it("explains why routine briefings and batching are inactive outside All without clearing either choice", async () => {
    installApiMock(undefined, { profile: { ...fullAssistantProfile, supervision_triage: true, supervision_digest_enabled: true } });
    await open();
    await expandAutomationGroup("advanced-automation");
    const mode = row("auto-supervision-mode").querySelector("select")!;
    const switches = [toggle("supervision-triage"), toggle("supervision-digest")];
    for (const value of ["outcomes", "off", "all"]) {
      await change(mode, value);
      for (const control of switches) {
        expect(control.disabled).toBe(false);
        expect(control.getAttribute("aria-checked")).toBe("true");
        expect(control.classList.contains("opacity-60")).toBe(value !== "all");
        expect(description(control)?.textContent === t("settings-assistantsettings.supervision_routine_inactive_hint")).toBe(value !== "all");
      }
    }
  });

  it("keeps approval phrases editable and unanswered proposals independent while exact replies are off", async () => {
    const writes: Record<string, unknown>[] = [];
    installApiMock((_path, patch) => { writes.push(patch); });
    await open("safety");
    const phrases = host.querySelector<HTMLTextAreaElement>("#v2-owner-approval-phrases")!;
    const persistent = namedToggle("settings-assistantsettings.owner_approval_persistent");
    expect(phrases.disabled).toBe(false);
    expect(phrases.classList.contains("opacity-60")).toBe(true);
    expect(description(phrases)?.textContent).toContain(t("settings-assistantsettings.owner_approval_phrases_inactive_hint"));

    await act(async () => persistent.click());
    expect(writes).toEqual([{ persistent_owner_action_cards: true }]);
    expect(persistent.getAttribute("aria-checked")).toBe("true");
    expect(phrases.classList.contains("opacity-60")).toBe(true);

    await act(async () => namedToggle("settings-assistantsettings.owner_approval_switch").click());
    expect(phrases.classList.contains("opacity-60")).toBe(false);
    expect(phrases.value).toBe("approve\nconfirm");
    expect(persistent.getAttribute("aria-checked")).toBe("true");
  });
});

describe("Settings v2 AutomationPage", () => {
  it("consolidates proactive runs, conversation flow, dispatch, follow-up, flat supervision, triage, and compaction with 1:1 right-rail TOC", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => {
      puts.push(body);
      return { ...fullAssistantProfile, ...body };
    });

    history.replaceState(null, "", "/settings?tab=automation");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Every rendered <Group> has a visible title (zero untitled orphan cards)
    const groups = [...host.querySelectorAll<HTMLElement>("[data-group]")];
    expect(groups.length).toBeGreaterThanOrEqual(6);
    for (const group of groups) {
      const heading = group.querySelector("[data-group-title]")?.textContent?.trim();
      expect(heading, `Group ${group.dataset.settingsGroup ?? "(unknown)"} must have a title`).toBeTruthy();
    }

    // Core consolidated sections & anchors are present
    expect(host.querySelector('[data-settings-group="proactive"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="routines"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="watches"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="inbox-twin"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="conversation-flow"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="quiet-tasks"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="follow-up-behavior"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="main-auto-rotate"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="dispatch-tasks"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="workspace-preference"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="workspace-cleanup-retention"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="workspace-naming"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="task-trust"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="agents"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="advanced-automation"]')).not.toBeNull();
    await expandAutomationGroup("advanced-automation");
    expect(host.querySelector('[data-settings-row="stale-todo-enabled"]')).not.toBeNull();
    expect(host.querySelector<HTMLInputElement>('[data-settings-row="stale-todo-after-minutes"] input')?.value).toBe("1440");
    expect(host.querySelector<HTMLInputElement>('[data-settings-row="stale-todo-brief-after-minutes"] input')?.value).toBe("4320");
    expect(host.querySelector<HTMLInputElement>('[data-settings-row="stale-todo-owner-after-minutes"] input')?.value).toBe("10080");
    expect(host.querySelector('[data-settings-group="triage"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="auto-compaction"]')).not.toBeNull();
    await expandAutomationGroup("auto-compaction");

    // No legacy AssistantSettings leakage (About me / Memory / Permissions / Meetings)
    expect(host.querySelector('[data-settings-group="knows"]')).toBeNull();
    expect(host.querySelector('[data-settings-group="runs-on"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="default-permissions"]')).toBeNull();

    // 1:1 right-rail TOC registration matches top-level <Group title>
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toContain(t("settings-assistantsettings.proactive_title"));
    expect(tocItems).toContain(t("settings-v2.section_conversation_flow"));
    expect(tocItems).toContain(t("settings-assistantsettings.start_title"));
    expect(tocItems).toContain(t("workspace-naming.title"));
    expect(tocItems).toContain(t("settings-assistantsettings.agents_title"));
    expect(tocItems).toContain(t("settings-v2.section_supervision"));
    expect(tocItems).toContain(t("settings-triagesettings.title"));
    expect(tocItems).toContain(t("settings-autocompact.title"));

    // Editing a consolidated compaction value enables Save and submits to PUT /assistant
    const mainWindowInput = host.querySelector<HTMLInputElement>('[data-settings-row="main-compact-window"] input')!;
    expect(mainWindowInput.value).toBe("400000");
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(mainWindowInput, "250000");
      mainWindowInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const saveBtn = [...host.querySelectorAll<HTMLButtonElement>('button[type="submit"]')].find(
      (b) => b.textContent === t("settings-autocompact.save"),
    )!;
    expect(saveBtn.disabled).toBe(false);
    await act(async () => saveBtn.click());
    await flush();
    expect(puts).toContainEqual({ main_compact_window: 250000 });
  });

  it("saves the master switch and all three ordered stale-todo thresholds in Settings v2", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => {
      puts.push(body);
      return { ...fullAssistantProfile, ...body };
    });
    history.replaceState(null, "", "/settings?tab=automation#stale-todo-enabled");
    await act(async () => {
      root.render(<Suspense fallback={null}><SettingsV2Shell onToggleSidebar={() => {}} /></Suspense>);
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    const toggle = host.querySelector<HTMLButtonElement>('[data-settings-row="stale-todo-enabled"] button[role="switch"]')
      ?? host.querySelector<HTMLButtonElement>('[data-settings-row="stale-todo-enabled"] button');
    expect(toggle).not.toBeNull();
    await act(async () => toggle!.click());
    await flush();
    expect(puts).toContainEqual({ stale_todo_enabled: false });
    expect(host.querySelector('[data-settings-row="stale-todo-after-minutes"]')).toBeNull();

    await act(async () => toggle!.click());
    await flush();
    const input = host.querySelector<HTMLInputElement>('[data-settings-row="stale-todo-after-minutes"] input')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    input.focus();
    await act(async () => {
      setter.call(input, "1500");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      input.dispatchEvent(new Event("change", { bubbles: true }));
      input.blur();
    });
    await flush();
    expect(puts).toContainEqual({ stale_todo_after_minutes: 1500 });

    // Invalid browser values are not submitted; the server remains the final ladder validator.
    const brief = host.querySelector<HTMLInputElement>('[data-settings-row="stale-todo-brief-after-minutes"] input')!;
    await act(async () => {
      setter.call(brief, "0");
      brief.dispatchEvent(new Event("input", { bubbles: true }));
      brief.dispatchEvent(new Event("change", { bubbles: true }));
      brief.blur();
    });
    await flush();
    expect(puts.some((body) => body.stale_todo_brief_after_minutes === 0)).toBe(false);
  });

  it("switches orchestration policy between the two tiers with explicit autonomous confirmation and one-click downgrade", async () => {
    const puts: Record<string, unknown>[] = [];
    let currentPolicy = "guided";
    const stored: Record<string, boolean> = { prompt_runtime_slim: false, prompt_context_dedup: false, prompt_worker_slim: true,
      schedule_conclusion_relay: false, schedule_launcher_fallback: false };
    installApiMock((_url, body) => {
      puts.push(body);
      if (typeof body.orchestration_policy === "string") currentPolicy = body.orchestration_policy;
      for (const key of Object.keys(stored)) if (typeof body[key] === "boolean") stored[key] = body[key] as boolean;
      const effective = Object.fromEntries(Object.entries(stored).map(([key, on]) => [key, on || currentPolicy === "autonomous"]));
      return { ...fullAssistantProfile, ...body, orchestration_policy: currentPolicy, ...effective };
    });

    history.replaceState(null, "", "/settings?tab=automation");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();
    await expandAutomationGroup("advanced-automation");

    const seg = host.querySelector('[data-testid="orchestration-policy-segmented"]');
    expect(seg).not.toBeNull();
    expect(host.querySelector('[data-testid="orchestration-policy-guided"]')?.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-testid="orchestration-policy-model_led"]')).toBeNull();

    // The first read comes from a hub without the prompt options, so they stay hidden until a reply reports them.
    const slim = (field: string) => host.querySelector<HTMLButtonElement>(`[data-prompt-slim="${field}"] [role="switch"]`);
    expect(slim("prompt_runtime_slim")).toBeNull();

    // Clicking Autonomous opens confirmation dialog without writing yet.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="orchestration-policy-autonomous"]')!.click();
    });
    await flush();
    expect(document.body.querySelector("[data-autonomous-confirm-dialog]")).not.toBeNull();
    expect(puts).toEqual([]);

    // Confirming submits confirm_autonomous: true.
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="autonomous-confirm-submit"]')!.click();
    });
    await flush();
    expect(document.body.querySelector("[data-autonomous-confirm-dialog]")).toBeNull();
    expect(puts).toEqual([{ orchestration_policy: "autonomous", confirm_autonomous: true }]);
    expect(host.querySelector('[data-testid="orchestration-policy-autonomous"]')?.getAttribute("aria-checked")).toBe("true");

    // Under Autonomous the three prompt options read on, are disabled, say why, and never write.
    for (const field of ["prompt_runtime_slim", "prompt_context_dedup", "prompt_worker_slim", "schedule_conclusion_relay", "schedule_launcher_fallback"]) {
      expect(slim(field)?.getAttribute("aria-checked")).toBe("true");
      expect(slim(field)?.disabled).toBe(true);
      expect(host.querySelector(`[data-prompt-slim="${field}"]`)?.textContent).toContain("On with Full autonomy");
    }

    // Downgrading Autonomous -> Default works in one click with no confirmation dialog.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="orchestration-policy-guided"]')!.click();
    });
    await flush();
    expect(document.body.querySelector("[data-autonomous-confirm-dialog]")).toBeNull();
    expect(puts.at(-1)).toEqual({ orchestration_policy: "guided" });
    expect(host.querySelector('[data-testid="orchestration-policy-guided"]')?.getAttribute("aria-checked")).toBe("true");

    // Back under Default each option shows what is stored and toggles alone.
    expect(["prompt_runtime_slim", "prompt_context_dedup", "prompt_worker_slim", "schedule_conclusion_relay", "schedule_launcher_fallback"].map((f) => slim(f)?.getAttribute("aria-checked"))).toEqual(["false", "false", "true", "false", "false"]);
    await act(async () => slim("prompt_context_dedup")!.click());
    await flush();
    expect(puts.at(-1)).toEqual({ prompt_context_dedup: true });
    expect(slim("prompt_context_dedup")?.getAttribute("aria-checked")).toBe("true");
    await act(async () => slim("schedule_conclusion_relay")!.click());
    await flush();
    expect(puts.at(-1)).toEqual({ schedule_conclusion_relay: true });
    expect(slim("schedule_conclusion_relay")?.getAttribute("aria-checked")).toBe("true");
    await act(async () => slim("schedule_launcher_fallback")!.click());
    await flush();
    expect(puts.at(-1)).toEqual({ schedule_launcher_fallback: true });
    expect(slim("schedule_launcher_fallback")?.getAttribute("aria-checked")).toBe("true");
    expect(host.textContent).not.toContain("On with Full autonomy");
  });

  it.each([false, true])("always renders workspace preference and WorkspaceNaming in Core AutomationPage when task-workspace is %s", async (moduleActive) => {
    installApiMock();
    if (moduleActive) {
      registerModule({
        id: "task-workspace",
        feature: "module.task-workspace",
        title: () => "Task Workspace",
        description: () => "Task Workspace",
        load: async () => ({}),
      });
    }
    Object.assign(getState(), {
      loaded: true,
      features: moduleActive ? [MODULES_FEATURE, "module.task-workspace"] : [MODULES_FEATURE],
      assistant: { manager: "assistant" },
    });

    history.replaceState(null, "", "/settings?tab=automation#workspace-naming");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Legacy task-workspace#workspace-naming deep link lands directly on Core Automation
    expect(host.querySelector("h1")?.textContent).toBe(t("settings-v2.cat_automation"));
    expect(host.querySelector('[data-settings-row="workspace-preference"] select')).not.toBeNull();
    expect(host.querySelector('[data-settings-row="workspace-cleanup-retention"] select')).not.toBeNull();
    const namingGroup = host.querySelector<HTMLElement>('[data-settings-group="workspace-naming"]');
    expect(namingGroup).not.toBeNull();
    expect(namingGroup?.querySelector(".workspace-naming-toggle")).toBeNull();
    expect(namingGroup?.querySelector(".workspace-naming-field input")?.closest("[inert]")).toBeNull();
    expect(namingGroup?.querySelector("[data-group-title]")?.textContent?.trim()).toBe(t("workspace-naming.title"));
    expect(Boolean(host.querySelector('[data-settings-row="task-workspace-moved"]'))).toBe(moduleActive);
  });

  it("renders and saves the default Agent reply wake in Settings v2", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => {
      puts.push(body);
      return { ...fullAssistantProfile, ...body, agent_reply_wake_default: body.agent_reply_wake_default };
    });
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE],
      assistant: { manager: "assistant" },
    });

    history.replaceState(null, "", "/settings?tab=automation#reply-wake-default");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    const select = host.querySelector<HTMLSelectElement>('[data-settings-row="reply-wake-default"] select');
    expect(select).not.toBeNull();
    expect(select?.value).toBe("immediate");
    await act(async () => {
      select!.value = "none";
      select!.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(puts).toContainEqual({ agent_reply_wake_default: "none" });
  });

  it("hides the default Agent reply wake row when the hub omits the field", async () => {
    installApiMock(undefined, {
      profile: { ...fullAssistantProfile, agent_reply_wake_default: undefined },
    });
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE],
      assistant: { manager: "assistant" },
    });

    history.replaceState(null, "", "/settings?tab=automation#reply-wake-default");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(host.querySelector('[data-settings-row="reply-wake-default"]')).toBeNull();
  });

  it("updates workspace_cleanup_retention presets, preserves legacy custom hours, and rolls back on failure in Settings v2", async () => {
    const puts: Record<string, unknown>[] = [];
    let currentRetention: string | undefined = "48h";
    let failNext = false;

    const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT" && path.endsWith("/assistant")) {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        puts.push(body);
        if (failNext) {
          failNext = false;
          return new Response(JSON.stringify({ error: "write failed" }), { status: 500 });
        }
        if (typeof body.workspace_cleanup_retention === "string") {
          currentRetention = body.workspace_cleanup_retention;
        }
        return json({ ...fullAssistantProfile, ...body, workspace_cleanup_retention: currentRetention });
      }
      if (path.endsWith("/assistant")) {
        return json({ ...fullAssistantProfile, workspace_cleanup_retention: currentRetention });
      }
      if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
      if (path.endsWith("/settings/inbox-twin")) return json({ enabled: false, writable: true });
      if (path.endsWith("/agents/triage")) return json({ enabled: false });
      if (path.endsWith("/managers")) return json({ default: "assistant", managers: [{ id: "assistant", name: "Personal", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true }] });
      return json({});
    });
    vi.stubGlobal("fetch", fetcher);

    history.replaceState(null, "", "/settings?tab=automation#workspace-cleanup-retention");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    const select = host.querySelector<HTMLSelectElement>('[data-settings-row="workspace-cleanup-retention"] select')!;
    expect(select).not.toBeNull();
    expect(select.value).toBe("48h");
    expect(select.selectedOptions[0]?.textContent).toBe("48 hours (custom)");

    // Failed save rolls back to legacy 48h
    failNext = true;
    await act(async () => {
      select.value = "off";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(select.value).toBe("48h");

    // Successful preset switches persist and drop custom option
    for (const next of ["off", "immediate", "168h"]) {
      await act(async () => {
        select.value = next;
        select.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await flush();
      expect(select.value).toBe(next);
    }
    expect(puts).toEqual([
      { workspace_cleanup_retention: "off" },
      { workspace_cleanup_retention: "off" },
      { workspace_cleanup_retention: "immediate" },
      { workspace_cleanup_retention: "168h" },
    ]);
  });

  it("finds and jumps to workspace-cleanup-retention via Settings v2 search", async () => {
    await initI18n("zh-Hans");
    installApiMock();
    history.replaceState(null, "", "/settings");
    const scrolled: { element: HTMLElement; block?: ScrollLogicalPosition }[] = [];
    const originalScroll = HTMLElement.prototype.scrollIntoView;
    HTMLElement.prototype.scrollIntoView = function (options) {
      scrolled.push({ element: this, block: typeof options === "object" ? options.block : undefined });
    };
    onTestFinished(() => { HTMLElement.prototype.scrollIntoView = originalScroll; });

    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, t("settings-assistantsettings.workspace_cleanup_retention"));
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });

    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((button) => button.textContent?.includes(t("settings-assistantsettings.workspace_cleanup_retention")));
    expect(result?.textContent).toBe(`${t("settings-v2.cat_automation")}›${t("settings-assistantsettings.workspace_cleanup_retention")}`);
    await act(async () => result!.click());
    await flush();

    expect(location.search + location.hash).toBe("?tab=automation#workspace-cleanup-retention");
    const target = host.querySelector<HTMLElement>('[data-settings-row="workspace-cleanup-retention"]');
    expect(target).not.toBeNull();
    expect(scrolled).toContainEqual({ element: target, block: "center" });
    expect((target?.querySelector<HTMLElement>(":scope > .rounded-card") ?? target)?.style.boxShadow).toContain("var(--accent)");
  });

  it("reaches supervision digest via search, persists switch and minute values with readback, and validates bounds", async () => {
    await initI18n("zh-Hans");
    const puts: Record<string, unknown>[] = [];
    let currentProfile = { ...fullAssistantProfile };
    let failNext = false;

    const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      const method = (init?.method ?? "GET").toUpperCase();
      if (method === "PUT" && path.endsWith("/assistant")) {
        const parsed = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        puts.push(parsed);
        if (failNext) {
          failNext = false;
          return new Response(JSON.stringify({ error: "write denied" }), { status: 500 });
        }
        currentProfile = { ...currentProfile, ...parsed };
        return json(currentProfile);
      }
      if (path.endsWith("/assistant")) return json(currentProfile);
      if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
      if (path.endsWith("/settings/inbox-twin")) return json({ enabled: false, writable: true });
      if (path.endsWith("/agents/triage")) return json({ enabled: false });
      if (path.endsWith("/managers")) return json({ default: "assistant", managers: [{ id: "assistant", name: "Personal", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true }] });
      return json({});
    });
    vi.stubGlobal("fetch", fetcher);

    history.replaceState(null, "", "/settings");
    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });

    // Search direct jump to persona#supervision-digest -> AutomationPage
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, t("settings-assistantsettings.supervision_digest"));
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((b) => b.textContent?.includes(t("settings-assistantsettings.supervision_digest")));
    expect(result).toBeDefined();
    await act(async () => result!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(location.search + location.hash).toBe("?tab=automation#supervision-digest");
    const row = host.querySelector<HTMLElement>('[data-settings-row="supervision-digest"]');
    expect(row).not.toBeNull();
    expect(row?.style.boxShadow).toContain("var(--accent)");

    // Minute fields stay hidden while disabled
    const toggle = row!.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector('[data-settings-row="supervision-batch-minutes"]')).toBeNull();

    // Failed write rolls back cleanly
    failNext = true;
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-checked")).toBe("false");

    // Successful toggle reveals and saves all three minute thresholds
    await act(async () => toggle.click());
    await flush();
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    expect(puts.at(-1)).toEqual({ supervision_digest_enabled: true });

    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    for (const [anchor, val] of [
      ["supervision-batch-minutes", "15"],
      ["supervision-todo-interval-minutes", "7"],
      ["supervision-dedup-window-minutes", "45"],
    ] as const) {
      const input = host.querySelector<HTMLInputElement>(`[data-settings-row="${anchor}"] input`)!;
      expect(input.min).toBe("0");
      expect(input.max).toBe("1440");
      await act(async () => {
        input.focus();
        setter.call(input, val);
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await act(async () => { input.blur(); });
      await flush();
    }
    expect(puts.slice(-3)).toEqual([
      { supervision_batch_minutes: 15 },
      { supervision_todo_interval_minutes: 7 },
      { supervision_dedup_window_minutes: 45 },
    ]);

    // Out-of-bounds value (>1440) is rejected without submitting a PUT and restores saved value
    const batchInput = host.querySelector<HTMLInputElement>('[data-settings-row="supervision-batch-minutes"] input')!;
    const countBefore = puts.length;
    await act(async () => {
      batchInput.focus();
      setter.call(batchInput, "2000");
      batchInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { batchInput.blur(); });
    await flush();
    expect(puts.length).toBe(countBefore);
    expect(batchInput.value).toBe("15");

    // Re-mounting reads back persisted digest state from Hub
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(host.querySelector<HTMLButtonElement>('[data-settings-row="supervision-digest"] [role="switch"]')?.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector<HTMLInputElement>('[data-settings-row="supervision-batch-minutes"] input')?.value).toBe("15");
    expect(host.querySelector<HTMLInputElement>('[data-settings-row="supervision-todo-interval-minutes"] input')?.value).toBe("7");
    expect(host.querySelector<HTMLInputElement>('[data-settings-row="supervision-dedup-window-minutes"] input')?.value).toBe("45");
  });

  it("hides supervision digest cleanly when the Hub does not advertise digest fields", async () => {
    const legacyProfile = { ...fullAssistantProfile };
    delete (legacyProfile as Record<string, unknown>).supervision_digest_enabled;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input).split("?")[0];
      if (path.endsWith("/assistant")) return json(legacyProfile);
      if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
      if (path.endsWith("/settings/inbox-twin")) return json({ enabled: false, writable: true });
      if (path.endsWith("/agents/triage")) return json({ enabled: false });
      if (path.endsWith("/managers")) return json({ default: "assistant", managers: [{ id: "assistant", name: "Personal", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true }] });
      return json({});
    }));

    history.replaceState(null, "", "/settings?tab=automation");
    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(host.querySelector('[data-settings-row="supervision-digest"]')).toBeNull();
  });

  it("surfaces a Modules discovery row when the Core contract is advertised but task-workspace is off, and hides both when the module is off", async () => {
    registerModule({
      id: "task-workspace",
      feature: "module.task-workspace",
      title: () => "Task Workspace",
      description: () => "Task Workspace",
      load: async () => ({}),
    });
    // The Core Task contract is available, but the task-workspace module is not enabled for this manager.
    Object.assign(getState(), {
      loaded: true,
      features: [MODULES_FEATURE, "tasks_contracts_v1"],
      assistant: { manager: "assistant" },
    });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const path = String(input).split("?")[0];
      if (path.endsWith("/assistant")) return json({ ...fullAssistantProfile });
      if (path.endsWith("/assistant/tasks")) return json({ tasks: [] });
      if (path.endsWith("/settings/inbox-twin")) return json({ enabled: false, writable: true });
      if (path.endsWith("/agents/triage")) return json({ enabled: false });
      if (path.endsWith("/managers")) return json({ default: "assistant", managers: [{ id: "assistant", name: "Personal", online: true, tasks_contracts_v1: true, tasks_write_routes_v1: true, module_features: ["modules"] }] });
      return json({});
    }));

    history.replaceState(null, "", "/settings?tab=automation");
    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // The Core contract is advertised but the Task Workspace module is not active for this manager, so setup is offered.
    expect(host.querySelector('[data-settings-row="task-workspace-moved"]')).toBeNull();
    const enableRow = host.querySelector<HTMLButtonElement>('[data-settings-row="task-workspace-enable"]');
    expect(enableRow).not.toBeNull();
    expect(enableRow?.textContent).toContain(t("settings-assistantsettings.task_workspace_enable_label"));

    await act(async () => enableRow!.click());
    await flush();
    expect(location.search + location.hash).toBe("?tab=integrations&manager=assistant&integration=builtin_module%3Atask-workspace%40assistant");

    // Switching the task-workspace module off in this browser gracefully hides both entries
    setModuleSwitchedOff("task-workspace", true);
    history.replaceState(null, "", "/settings?tab=automation");
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => {
      root.render(<SettingsV2Shell onToggleSidebar={() => {}} />);
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();
    expect(host.querySelector('[data-settings-row="task-workspace-moved"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="task-workspace-enable"]')).toBeNull();
  });
});

describe("Settings v2 PermissionsPage", () => {
  const routing = '[data-settings-group="agent-approval-routing"]';
  const picker = () => host.querySelector<HTMLSelectElement>(routing + " select")!;
  const choose = async (scope: string) => {
    await act(async () => {
      picker().value = scope;
      picker().dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
  };
  const openSettings = async (url = "/settings?tab=safety") => {
    history.replaceState(null, "", url);
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await act(async () => vi.dynamicImportSettled());
    await flush();
  };

  it("keeps the old automation anchor as a shortcut to the same manager's approval setting", async () => {
    installApiMock();
    await openSettings("/settings?tab=automation&manager=assistant#agent-card-supervision");
    const shortcut = host.querySelector<HTMLButtonElement>('button[data-settings-row="agent-card-supervision"]')!;
    expect(shortcut.textContent).toContain(t("settings-agent-approval-routing.title"));
    expect(shortcut.querySelector("select")).toBeNull();
    await act(async () => shortcut.click());
    expect(location.search).toBe("?tab=safety&manager=assistant");
    expect(location.hash).toBe("#agent-approval-routing");
  });

  it("keeps approval routing separate from tool permissions and confirms each scope", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => { puts.push(body); });
    await openSettings();
    expect([...picker().options].map((item) => item.value)).toEqual(["main_only", "supervised", "all", "off"]);
    expect(picker().value).toBe("main_only");
    expect(host.querySelector(routing)?.textContent).toContain(t("chat-delegate.answered_title"));
    expect(host.querySelector('[data-settings-toc="rail"]')?.textContent).toContain(t("settings-agent-approval-routing.title"));
    const sequence = ["supervised", "all", "off", "main_only"];
    for (const scope of sequence) {
      await choose(scope);
      expect(picker().value).toBe(scope);
      expect(host.querySelector(routing)?.textContent).toContain(t(`settings-agent-approval-routing.hint_${scope}`));
    }
    expect(puts).toEqual(sequence.map((agent_card_supervision) => ({ agent_card_supervision })));
  });

  it("retains the previous routing if a different manager or scope answers", async () => {
    installApiMock((_url, body) => body.agent_card_supervision === "all"
      ? { manager: "different", agent_card_supervision: "all" } : fullAssistantProfile);
    await openSettings();
    for (const scope of ["all", "off"]) {
      await choose(scope);
      expect(picker().value).toBe("main_only");
    }
  });

  it("uses only the old owner switch on legacy hubs", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => { puts.push(body); }, { profile: { manager: "assistant", agent_cards_to_owner: false } });
    await openSettings();
    expect([...picker().options].map((item) => item.value)).toEqual(["all", "off"]);
    await choose("off");
    expect(picker().value).toBe("off");
    await choose("all");
    expect(puts).toEqual([{ agent_cards_to_owner: true }, { agent_cards_to_owner: false }]);
  });

  it("omits the setting when the hub doesn't report routing support", async () => {
    installApiMock(undefined, { profile: { manager: "assistant" } });
    await openSettings();
    expect(host.querySelector(routing)).toBeNull();
  });

  it("renders SafetyApprovals, protection routing, LocalApproval, exact approval replies, lazy OutboundMessages, and lazy StandingAuthorizations with 1:1 TOC", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => {
      puts.push(body);
      return { ...fullAssistantProfile, ...body };
    });

    history.replaceState(null, "", "/settings?tab=safety");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    // Every rendered <Group> has a visible title
    const groups = [...host.querySelectorAll<HTMLElement>("[data-group]")];
    expect(groups.length).toBeGreaterThanOrEqual(6);
    for (const group of groups) {
      const heading = group.querySelector("[data-group-title]")?.textContent?.trim();
      expect(heading, `Group ${group.dataset.settingsGroup ?? "(unknown)"} must have a title`).toBeTruthy();
    }

    // Safety & approvals (with enabled global default selector because manager is guaranteed via ConfigurationManager)
    const globalSelect = host.querySelector<HTMLSelectElement>('[data-testid="safety-global-default-select"]');
    expect(globalSelect).not.toBeNull();
    expect(globalSelect?.disabled).toBe(false);
    expect(globalSelect?.value).toBe("default");

    // Protection & approval routing controls
    const readonlySelect = host.querySelector<HTMLSelectElement>('[data-settings-row="readonly-mode"] select')!;
    expect(readonlySelect.value).toBe("sandbox");
    expect(host.querySelector('[data-settings-row="approval-mirror-main"]')).not.toBeNull();

    // Local device approval confirmation
    expect(host.querySelector('[data-settings-group="outward-confirmation"]')).not.toBeNull();

    // Exact approval replies with full security disclosure footer preserved
    const ownerApprovalGroup = host.querySelector('[data-settings-group="owner-reply-approval"]');
    expect(ownerApprovalGroup).not.toBeNull();
    expect(ownerApprovalGroup?.textContent).toContain(t("settings-assistantsettings.owner_approval_footer"));

    // Lazy OutboundMessages & StandingAuthorizations mounted
    expect(host.querySelector('[data-settings-group="outbound-messages"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="standing-authorizations"]')).not.toBeNull();

    // 1:1 right-rail TOC registration
    const rail = host.querySelector('[data-settings-toc="rail"]');
    expect(rail).not.toBeNull();
    const tocItems = [...rail!.querySelectorAll("button")].map((b) => b.textContent);
    expect(tocItems).toContain(t("settings-modelconfiguration.safety_approvals_title"));
    expect(tocItems).toContain(t("settings-v2.section_protection_routing"));
    expect(tocItems).toContain(t("approval-impact.approvals"));
    expect(tocItems).toContain(t("settings-assistantsettings.owner_approval_title"));
    expect(tocItems).toContain(t("settings-outbound.title"));
    expect(tocItems).toContain(t("settings-standing.title"));

    // Changing read-only protection sends confirmed PUT /assistant
    await act(async () => {
      readonlySelect.value = "prompt";
      readonlySelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(puts).toContainEqual({ readonly_mode: "prompt" });

    // Inline message preview max chars validates range and saves valid value via PUT /assistant
    const maxCharsInput = host.querySelector<HTMLInputElement>('[data-settings-row="approval-inline-preview-max-chars"] input')!;
    expect(maxCharsInput.value).toBe("8000");

    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(maxCharsInput, "50");
      maxCharsInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      maxCharsInput.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
    });
    expect(host.querySelector('[data-settings-row="approval-inline-preview-max-chars"] [role="alert"]')?.textContent)
      .toContain(t("settings-assistantsettings.approval_inline_preview_max_chars_invalid"));
    expect(puts.some((p) => "approval_inline_preview_max_chars" in p)).toBe(false);

    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(maxCharsInput, "4000");
      maxCharsInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      maxCharsInput.dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
    });
    await flush();
    expect(puts).toContainEqual({ approval_inline_preview_max_chars: 4000 });

    // Toggling inline preview off hides max-chars input and persists PUT /assistant
    const previewSwitch = host.querySelector<HTMLButtonElement>('[data-settings-row="approval-inline-preview"] [role="switch"]')!;
    await act(async () => {
      previewSwitch.click();
    });
    await flush();
    expect(puts).toContainEqual({ approval_inline_preview: false });
    expect(host.querySelector('[data-settings-row="approval-inline-preview-max-chars"]')).toBeNull();
  });

  it("switches suggested rules off from the Permissions page, and hides the row for an older manager", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => { puts.push(body); return undefined; });
    history.replaceState(null, "", "/settings?tab=safety");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();
    const row = () => host.querySelector<HTMLButtonElement>('[data-settings-row="rule-suggestions"] [role="switch"]');
    expect(row()!.getAttribute("aria-checked")).toBe("true");
    await act(async () => row()!.click());
    await flush();
    expect(puts).toEqual([{ rule_suggestions_enabled: false }]);
    expect(row()!.getAttribute("aria-checked")).toBe("false");

    await act(async () => root.render(<div />));
    installApiMock(undefined, { profile: { ...fullAssistantProfile, rule_suggestions_enabled: undefined } });
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector('[data-settings-row="approval-mirror-main"]')).not.toBeNull();
    expect(row()).toBeNull();
  });

  it("renders github_auth_status next to delivery_gate across missing, error, ready, and absent states on AutomationPage", async () => {
    // 1. Absent github_auth_status degrades silently.
    installApiMock(undefined, { profile: { ...fullAssistantProfile, delivery_gate: "merged" } });
    history.replaceState(null, "", "/settings?tab=automation#delivery-gate");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector('[data-testid="delivery-gate-github-auth-warning"]')).toBeNull();
    expect(host.querySelector('[data-testid="delivery-gate-github-auth-status"]')).toBeNull();

    // 2. Missing state with delivery_gate="merged" shows the warning and its authentication action.
    installApiMock(undefined, {
      profile: {
        ...fullAssistantProfile,
        delivery_gate: "merged",
        github_auth_status: { state: "missing", reason: "no token" },
      } as typeof fullAssistantProfile,
    });
    act(() => root.unmount());
    root = createRoot(host);
    history.replaceState(null, "", "/settings?tab=automation#delivery-gate");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();

    const warn = host.querySelector('[data-testid="delivery-gate-github-auth-warning"]');
    expect(warn).not.toBeNull();
    expect(warn?.getAttribute("data-github-auth-state")).toBe("missing");
    expect(warn?.textContent).toContain(t("settings-assistantsettings.delivery_gate_github_auth_missing"));

    // Switching delivery_gate to off clears the blocking warning.
    const gateSelect = host.querySelector<HTMLSelectElement>('[data-settings-row="delivery-gate"] select')!;
    await act(async () => {
      gateSelect.value = "off";
      gateSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="delivery-gate-github-auth-warning"]')).toBeNull();

    // 3. Error state with active delivery_gate shows the error and opens the GitHub connector.
    installApiMock(undefined, {
      profile: {
        ...fullAssistantProfile,
        delivery_gate: "live",
        github_auth_status: { state: "error", reason: "401 unauthorized" },
      } as typeof fullAssistantProfile,
    });
    act(() => root.unmount());
    root = createRoot(host);
    history.replaceState(null, "", "/settings?tab=automation#delivery-gate");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();

    const errWarn = host.querySelector('[data-testid="delivery-gate-github-auth-warning"]');
    expect(errWarn).not.toBeNull();
    expect(errWarn?.getAttribute("data-github-auth-state")).toBe("error");
    expect(errWarn?.textContent).toContain(t("settings-assistantsettings.delivery_gate_github_auth_error"));

    const repoBtn = host.querySelector<HTMLButtonElement>('[data-testid="delivery-gate-open-repositories"]')!;
    expect(repoBtn.textContent).toContain(t("settings-assistantsettings.delivery_gate_github_auth_open_connector"));
    await act(async () => repoBtn.click());
    await flush();
    expect(location.search).toBe("?tab=integrations&integration=builtin%3Agithub");

    // 4. Ready state renders green ready indicator.
    installApiMock(undefined, {
      profile: {
        ...fullAssistantProfile,
        delivery_gate: "merged",
        github_auth_status: { state: "ready" },
      } as typeof fullAssistantProfile,
    });
    act(() => root.unmount());
    root = createRoot(host);
    history.replaceState(null, "", "/settings?tab=automation#delivery-gate");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector('[data-testid="delivery-gate-github-auth-warning"]')).toBeNull();
    const ready = host.querySelector('[data-testid="delivery-gate-github-auth-status"]');
    expect(ready).not.toBeNull();
    expect(ready?.getAttribute("data-github-auth-state")).toBe("ready");
    expect(ready?.textContent).toContain(t("settings-assistantsettings.delivery_gate_github_auth_ready"));
  });

  it("falls back to connector auth for older hubs and prefers github_auth_status", async () => {
    authAnswer = () => json({ source: "device", machines: [], scopes: ["repo"], scopes_known: true, missing: [] });
    installApiMock(undefined, { profile: { ...fullAssistantProfile, delivery_gate: "merged" } });
    history.replaceState(null, "", "/settings?tab=automation#delivery-gate");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector('[data-testid="delivery-gate-github-auth-status"]')).not.toBeNull();
    expect(authReads).toHaveLength(1);
    expect(authReads[0].headers["x-persona-manager"]).toBe("assistant");

    authReads = [];
    authAnswer = () => { throw new Error("must not read"); };
    installApiMock(undefined, {
      profile: { ...fullAssistantProfile, delivery_gate: "merged", github_auth_status: { state: "missing" } } as typeof fullAssistantProfile,
    });
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector('[data-testid="delivery-gate-github-auth-warning"]')?.getAttribute("data-github-auth-state")).toBe("missing");
    expect(authReads).toHaveLength(0);
  });

  it("silently degrades when connector auth cannot be read", async () => {
    for (const fail of [() => json({ error: "missing" }, 404), () => { throw new Error("offline"); }]) {
      authAnswer = fail;
      installApiMock(undefined, { profile: { ...fullAssistantProfile, delivery_gate: "merged" } });
      act(() => root.unmount());
      root = createRoot(host);
      history.replaceState(null, "", "/settings?tab=automation#delivery-gate");
      await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
      await flush();
      expect(host.querySelector('[data-testid="delivery-gate-github-auth-warning"]')).toBeNull();
      expect(host.querySelector('[data-testid="delivery-gate-github-auth-status"]')).toBeNull();
    }
  });

  it("aborts and ignores a stale connector auth answer", async () => {
    let resolveAuth!: (value: Response) => void;
    authAnswer = () => new Promise<Response>((resolve) => { resolveAuth = resolve; });
    installApiMock(undefined, { profile: { ...fullAssistantProfile, delivery_gate: "merged" } });
    history.replaceState(null, "", "/settings?tab=automation#delivery-gate");
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();
    expect(authReads).toHaveLength(1);
    const staleSignal = authReads[0].signal;

    authAnswer = undefined;
    installApiMock(undefined, {
      profile: { ...fullAssistantProfile, delivery_gate: "merged", github_auth_status: { state: "ready" } } as typeof fullAssistantProfile,
    });
    act(() => root.unmount());
    expect(staleSignal?.aborted).toBe(true);
    root = createRoot(host);
    await act(async () => root.render(<SettingsV2Shell onToggleSidebar={() => {}} />));
    await flush();
    await act(async () => resolveAuth(json({ source: "device", machines: [], scopes_known: true, missing: [{ scope: "repo", affects: [] }] })));
    await flush();

    expect(host.querySelector('[data-testid="delivery-gate-github-auth-status"]')?.getAttribute("data-github-auth-state")).toBe("ready");
    expect(host.querySelector('[data-testid="delivery-gate-github-auth-warning"]')).toBeNull();
    expect(authReads).toHaveLength(1);
  });
});

describe("Settings v2 Automation expert folds", () => {
  it("keeps everyday groups direct, folds expert groups by default, and supports manual round trips", async () => {
    installApiMock();
    await renderAutomation();

    for (const anchor of ["proactive", "conversation-flow", "dispatch-tasks"]) {
      const group = automationGroup(anchor);
      expect(group.querySelector('[data-group-title] button[aria-expanded]'), anchor).toBeNull();
      expect(group.querySelector(".rounded-card")!.closest("[inert]"), anchor).toBeNull();
    }
    for (const anchor of automationFoldAnchors) {
      expectAutomationGroupOpen(anchor, false);
      await expandAutomationGroup(anchor);
      await act(async () => automationGroupToggle(anchor).click());
      await settleAutomationFold();
      expectAutomationGroupOpen(anchor, false);
    }
  });

  it("reveals Workspace naming fields with one outer click", async () => {
    installApiMock();
    await renderAutomation();
    const group = automationGroup("workspace-naming");
    expect(group.querySelector(".workspace-naming-toggle")).toBeNull();
    expectAutomationGroupOpen("workspace-naming", false);

    await expandAutomationGroup("workspace-naming");
    const input = group.querySelector<HTMLInputElement>(".workspace-naming-field input")!;
    expect(input).not.toBeNull();
    expect(input.closest("[inert]")).toBeNull();
    expect(input.disabled).toBe(false);
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "tasks");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(input.value).toBe("tasks");
    expect(group.querySelector(".workspace-naming-toggle")).toBeNull();
  });

  it("shows Workspace naming fields directly from its deep link", async () => {
    installApiMock();
    await renderAutomation("/settings?tab=automation#workspace-naming");
    expectAutomationGroupOpen("workspace-naming", true);
    const group = automationGroup("workspace-naming");
    const input = group.querySelector<HTMLInputElement>(".workspace-naming-field input")!;
    expect(input).not.toBeNull();
    expect(input.closest("[inert]")).toBeNull();
    expect(input.disabled).toBe(false);
    expect(group.querySelector(".workspace-naming-toggle")).toBeNull();
  });

  it.each(automationFoldAnchors)("reveals the folded group for a direct #%s link", async (anchor) => {
    installApiMock();
    await renderAutomation(`/settings?tab=automation#${anchor}`);
    expectAutomationGroupOpen(anchor, true);
  });

  it("reveals Supervision from a Settings search result", async () => {
    await initI18n("zh-Hans");
    installApiMock();
    await renderAutomation("/settings");
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(search, t("settings-assistantsettings.supervision_digest"));
      search.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    const result = [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")]
      .find((button) => button.textContent?.includes(t("settings-assistantsettings.supervision_digest")));
    expect(result).not.toBeUndefined();
    await act(async () => result!.click());
    await act(async () => vi.dynamicImportSettled());
    await flush();

    expect(location.search + location.hash).toBe("?tab=automation#supervision-digest");
    expectAutomationGroupOpen("advanced-automation", true);
    expect(automationGroup("advanced-automation").querySelector('[data-settings-row="supervision-digest"]')!.closest("[inert]")).toBeNull();
  });

  it("reveals every expert fold when Modified only selects Automation", async () => {
    installApiMock();
    Object.assign(getState(), { assistant: { ...fullAssistantProfile, stale_todo_enabled: false } });
    await renderAutomation();
    for (const anchor of automationFoldAnchors) expectAutomationGroupOpen(anchor, false);

    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!.click());
    await flush();
    expect(host.querySelector("[data-settings-modified-filter]")?.getAttribute("aria-pressed")).toBe("true");
    for (const anchor of automationFoldAnchors) expectAutomationGroupOpen(anchor, true);
  });

  it("reveals a Supervision load error and respects a later manual fold during unrelated updates", async () => {
    const baseFetch = installApiMock();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).split("?")[0].endsWith("/assistant/rework-escalation")) return json({ error: "read failed" }, 503);
      return baseFetch(input, init);
    }));
    await renderAutomation();
    expectAutomationGroupOpen("advanced-automation", true);
    const alert = automationGroup("advanced-automation").querySelector('[role="alert"]')!;
    expect(alert.textContent).toContain("read failed");
    expect(alert.closest("[inert]")).toBeNull();

    await act(async () => automationGroupToggle("advanced-automation").click());
    await settleAutomationFold();
    expectAutomationGroupOpen("advanced-automation", false);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-row="quiet-tasks"] [role="switch"]')!.click());
    await flush();
    expectAutomationGroupOpen("advanced-automation", false);
  });

  it("reveals an actionable delivery authentication warning without changing its shared status semantics", async () => {
    installApiMock(undefined, {
      profile: {
        ...fullAssistantProfile,
        delivery_gate: "merged",
        github_auth_status: { state: "missing", reason: "no token" },
      } as typeof fullAssistantProfile,
    });
    await renderAutomation();
    expectAutomationGroupOpen("advanced-automation", true);
    const warning = automationGroup("advanced-automation").querySelector('[data-testid="delivery-gate-github-auth-warning"]')!;
    expect(warning.getAttribute("role")).toBe("status");
    expect(warning.closest("[inert]")).toBeNull();

    await act(async () => automationGroupToggle("advanced-automation").click());
    await settleAutomationFold();
    expectAutomationGroupOpen("advanced-automation", false);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-settings-row="quiet-tasks"] [role="switch"]')!.click());
    await flush();
    expectAutomationGroupOpen("advanced-automation", false);
    expect(warning.getAttribute("role")).toBe("status");
  });

  it("marks compaction validation failures as alerts and reveals a newly invalid folded draft", async () => {
    installApiMock();
    await renderAutomation();
    await expandAutomationGroup("auto-compaction");
    const input = automationGroup("auto-compaction").querySelector<HTMLInputElement>('[data-settings-row="main-compact-window"] input')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    const type = async (value: string) => {
      await act(async () => {
        setter.call(input, value);
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      await flush();
    };

    await type("1");
    const hint = automationGroup("auto-compaction").querySelector('[data-settings-row="main-compact-window"] [role="alert"]')!;
    expect(hint.textContent).toContain(t("settings-autocompact.number_invalid", { range: "" }).trim());
    expect(input.getAttribute("aria-invalid")).toBe("true");

    await type("400000");
    expect(automationGroup("auto-compaction").querySelector('[data-settings-row="main-compact-window"] [role="alert"]')).toBeNull();
    await act(async () => automationGroupToggle("auto-compaction").click());
    await settleAutomationFold();
    expectAutomationGroupOpen("auto-compaction", false);

    await type("1");
    expectAutomationGroupOpen("auto-compaction", true);
    expect(hint.closest("[inert]")).toBeNull();
  });
});

describe("Settings v2 AutomationPage error recovery", () => {
  const findAlert = (needle: string) =>
    [...host.querySelectorAll<HTMLElement>('[role="alert"]')].find((node) =>
      node.textContent?.includes(needle),
    ) ?? null;

  const retryButtonOf = (alert: HTMLElement) =>
    alert.parentElement?.querySelector<HTMLButtonElement>("button") ?? null;

  it("strips the half-width HTTP status tail from the initial load error", async () => {
    installApiMock(undefined, {
      onGet: () => json({ user_message: "The assistant could not be read" }, 500),
    });
    await renderAutomation();

    const alert = findAlert("The assistant could not be read");
    expect(alert).not.toBeNull();
    expect(alert!.textContent).toContain("The assistant could not be read");
    expect(alert!.textContent).not.toMatch(/HTTP\s*\d{3}/);
  });

  it("strips the full-width HTTP status tail from the initial load error in zh-Hans", async () => {
    await initI18n("zh-Hans");
    installApiMock(undefined, { onGet: () => json({}, 500) });
    await renderAutomation();

    const alert = findAlert("服务出现异常");
    expect(alert).not.toBeNull();
    expect(alert!.textContent).not.toMatch(/HTTP\s*\d{3}/);
  });

  it("keeps the error banner mounted and Retry busy while a slow retry is in flight", async () => {
    let retryStarted = false;
    let resolveRetry!: (response: Response) => void;
    const retryResponse = new Promise<Response>((resolve) => {
      resolveRetry = resolve;
    });
    installApiMock(undefined, {
      onGet: () =>
        retryStarted
          ? retryResponse
          : json({ user_message: "The assistant could not be read" }, 500),
    });
    await renderAutomation();

    const alert = findAlert("The assistant could not be read");
    expect(alert).not.toBeNull();
    const retryButton = retryButtonOf(alert!)!;
    expect(retryButton).not.toBeNull();
    expect(retryButton.disabled).toBe(false);

    retryStarted = true;
    await act(async () => retryButton.click());
    await flush(3);

    // The previous error stays mounted; the Retry button reports busy and rejects a second click.
    const pendingAlert = findAlert("The assistant could not be read");
    expect(pendingAlert).not.toBeNull();
    const busyButton = retryButtonOf(pendingAlert!)!;
    expect(busyButton.disabled).toBe(true);
    expect(busyButton.getAttribute("aria-busy")).toBe("true");

    await act(async () => {
      resolveRetry(json(fullAssistantProfile));
      await Promise.resolve();
    });
    await flush();

    expect(findAlert("The assistant could not be read")).toBeNull();
    expect(host.querySelector('[data-settings-row="quiet-tasks"]')).not.toBeNull();
  });
});

describe("Settings v2 Automation profile read mutation fence", () => {
  const automationProfileReadAllowed = (
    AutomationPageModule as unknown as {
      automationProfileReadAllowed?: (
        readSeq: number,
        mutationSeq: number,
        state: { aborted: boolean; mounted: boolean },
      ) => boolean;
    }
  ).automationProfileReadAllowed;

  it("accepts a live read whose mutation sequence is unchanged", () => {
    expect(automationProfileReadAllowed).toBeTypeOf("function");
    expect(automationProfileReadAllowed!(0, 0, { aborted: false, mounted: true })).toBe(true);
  });

  it("rejects a read that overlapped a newer automation mutation", () => {
    expect(automationProfileReadAllowed!(0, 1, { aborted: false, mounted: true })).toBe(false);
    expect(automationProfileReadAllowed!(3, 4, { aborted: false, mounted: true })).toBe(false);
  });

  it("rejects an aborted read or a page that unmounted before it settled", () => {
    expect(automationProfileReadAllowed!(1, 1, { aborted: true, mounted: true })).toBe(false);
    expect(automationProfileReadAllowed!(1, 1, { aborted: false, mounted: false })).toBe(false);
  });
});

describe("Settings v2 Automation compaction robustness, permissions, and draft recovery", () => {
  const inputOf = (anchor: string) =>
    automationGroup("auto-compaction").querySelector<HTMLInputElement>(`[data-settings-row="${anchor}"] input`)!;
  const saveButton = () =>
    [...automationGroup("auto-compaction").querySelectorAll<HTMLButtonElement>('button[type="submit"]')].find(
      (b) => b.textContent === t("settings-autocompact.save"),
    );
  const typeValue = async (input: HTMLInputElement, value: string) => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
  };

  it("blocks same-tick double submit, rejects whitespace, handles malformed/partial replies, and ignores unsubmitted fields", async () => {
    let putReply!: (response: Response) => void;
    const puts: Record<string, unknown>[] = [];
    let mode: "pending" | "null" | "wrong-manager" | "mismatched" | "partial" = "pending";
    const baseFetch = installApiMock();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if ((init?.method ?? "GET").toUpperCase() === "PUT" && path.endsWith("/assistant")) {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        puts.push(body);
        if (mode === "pending") {
          return new Promise<Response>((resolve) => {
            putReply = resolve;
          });
        }
        if (mode === "null") return json(null);
        if (mode === "wrong-manager") return json({ ...fullAssistantProfile, ...body, manager: "other-assistant" });
        if (mode === "mismatched") return json({ manager: "assistant", idle_release_minutes: 54 });
        // Partial reply: confirms idle_release_minutes, omits main_compact_window, and injects unsubmitted idle_auto_compact: false
        return json({ manager: "assistant", idle_release_minutes: body.idle_release_minutes, idle_auto_compact: false });
      }
      return baseFetch(input, init);
    }));

    await renderAutomation();
    await expandAutomationGroup("auto-compaction");

    // Whitespace must be rejected as invalid rather than coerced to 0.
    await typeValue(inputOf("main-compact-window"), "   ");
    expect(inputOf("main-compact-window").getAttribute("aria-invalid")).toBe("true");
    expect(saveButton()?.disabled).toBe(true);
    await typeValue(inputOf("main-compact-window"), "400000");

    // Same-tick double submit sends only one PUT.
    await typeValue(inputOf("idle-release"), "25");
    const form = automationGroup("auto-compaction").closest("form")!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(puts).toHaveLength(1);
    await act(async () => putReply(json({ ...fullAssistantProfile, idle_release_minutes: 25 })));
    await flush();
    expect(inputOf("idle-release").valueAsNumber).toBe(25);

    // Malformed null reply reports unconfirmed without throwing TypeError or disabling main_compact_window.
    mode = "null";
    await typeValue(inputOf("main-compact-window"), "500000");
    await act(async () => saveButton()!.click());
    await flush();
    expect(automationGroup("auto-compaction").querySelector('[role="alert"]')?.textContent).toContain(
      t("settings-autocompact.unconfirmed"),
    );
    expect(inputOf("main-compact-window").disabled).toBe(false);
    expect(inputOf("main-compact-window").value).toBe("500000");

    // Wrong-assistant reply preserves draft and never marks saved.
    mode = "wrong-manager";
    await act(async () => saveButton()!.click());
    await flush();
    expect(automationGroup("auto-compaction").querySelector('[role="alert"]')?.textContent).toContain(
      t("settings-autocompact.wrong_assistant"),
    );
    expect(inputOf("main-compact-window").value).toBe("500000");

    // Mismatched echo (Hub returns 54 when 29 was submitted) must NOT corrupt saved info when canceled.
    mode = "mismatched";
    await typeValue(inputOf("idle-release"), "29");
    await act(async () => saveButton()!.click());
    await flush();
    expect(automationGroup("auto-compaction").querySelector('[role="alert"]')?.textContent).toContain(
      t("settings-autocompact.unconfirmed"),
    );
    const cancelBtn = [...automationGroup("auto-compaction").querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("common.cancel"),
    )!;
    await act(async () => cancelBtn.click());
    await flush();
    expect(inputOf("idle-release").valueAsNumber).toBe(25);

    // Partial reply confirms only submitted+returned fields, ignores unsubmitted fields,
    // keeps unconfirmed user input editable in the draft, and explains why it was not saved.
    mode = "partial";
    await typeValue(inputOf("main-compact-window"), "500000");
    await typeValue(inputOf("idle-release"), "30");
    await act(async () => saveButton()!.click());
    await flush();
    expect(inputOf("idle-release").valueAsNumber).toBe(30);
    expect(inputOf("main-compact-window").disabled).toBe(false);
    expect(inputOf("main-compact-window").value).toBe("500000");
    expect(readCompactionDraft("assistant")?.draft).toEqual({ main_compact_window: "500000" });
    expect(automationGroup("auto-compaction").querySelector('[role="alert"]')?.textContent).toContain(
      t("settings-autocompact.unconfirmed"),
    );
    expect(saveButton()?.disabled).toBe(false);
    const idleSwitch = automationGroup("auto-compaction").querySelector<HTMLButtonElement>('[data-settings-row="idle-auto-compact"] [role="switch"]')!;
    expect(idleSwitch.getAttribute("aria-checked")).toBe("true");
  });

  it("keeps newer edits when an older in-flight save settles after leave and re-enter, and deduplicates cross-instance saves", async () => {
    const replies: Array<(response: Response) => void> = [];
    const puts: Record<string, unknown>[] = [];
    let currentServerProfile = { ...fullAssistantProfile, manager: "assistant" };
    const baseFetch = installApiMock();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if ((init?.method ?? "GET").toUpperCase() === "PUT" && path.endsWith("/assistant")) {
        puts.push(JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>);
        return new Promise<Response>((resolve) => {
          replies.push(resolve);
        });
      }
      if (path.endsWith("/assistant")) return json(currentServerProfile);
      return baseFetch(input, init);
    }));

    // 1. Edit idle_release_minutes to 28 and submit -> leave before reply -> re-enter same Assistant -> edit to 29.
    await renderAutomation("/settings?tab=automation&manager=assistant");
    await expandAutomationGroup("auto-compaction");
    await typeValue(inputOf("idle-release"), "28");
    await act(async () => saveButton()!.click());
    await flush(3);
    expect(puts).toEqual([{ idle_release_minutes: 28 }]);

    await act(async () => navigate("/settings?tab=general"));
    await flush();
    await act(async () => navigate("/settings?tab=automation&manager=assistant"));
    await flush();
    expectAutomationGroupOpen("auto-compaction", true);
    expect(inputOf("idle-release").value).toBe("28");

    // Cross-instance in-flight deduplication: Save stays disabled and programmatic submit sends 0 duplicate PUTs.
    expect(saveButton()?.disabled).toBe(true);
    await act(async () => {
      automationGroup("auto-compaction").closest("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await flush();
    expect(puts).toHaveLength(1);

    // Re-entering allows editing to 29 before the stale reply arrives.
    await typeValue(inputOf("idle-release"), "29");
    expect(inputOf("idle-release").value).toBe("29");
    expect(saveButton()?.disabled).toBe(true);

    // Old reply confirming 28 arrives: MUST NOT clear or overwrite 29.
    currentServerProfile = { ...currentServerProfile, idle_release_minutes: 28 };
    await act(async () => replies.shift()!(json(currentServerProfile)));
    await flush();
    expect(inputOf("idle-release").value).toBe("29");
    expect(readCompactionDraft("assistant")?.draft).toEqual({ idle_release_minutes: "29" });
    expect(saveButton()?.disabled).toBe(false);

    // 2. Partial reply arriving after leave -> re-enter -> edit must not overwrite newer draft with older draft.
    await typeValue(inputOf("main-compact-window"), "500000");
    await act(async () => saveButton()!.click());
    await flush(3);
    expect(puts).toHaveLength(2);

    await act(async () => navigate("/settings?tab=general"));
    await flush();
    await act(async () => navigate("/settings?tab=automation&manager=assistant"));
    await flush();
    await typeValue(inputOf("idle-release"), "31");

    // Partial reply confirms only 29 (stale) and omits main_compact_window: both 500000 and 31 must survive.
    currentServerProfile = { ...currentServerProfile, idle_release_minutes: 29 };
    await act(async () => replies.shift()!(json({ manager: "assistant", idle_release_minutes: 29 })));
    await flush();
    expect(inputOf("main-compact-window").value).toBe("500000");
    expect(inputOf("idle-release").value).toBe("31");
    expect(readCompactionDraft("assistant")?.draft).toEqual({
      main_compact_window: "500000",
      idle_release_minutes: "31",
    });
    expect(saveButton()?.disabled).toBe(false);
  });

  it("preserves unsaved valid and invalid idle inputs when temporarily toggling idle compaction off and back on", async () => {
    const baseFetch = installApiMock();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if ((init?.method ?? "GET").toUpperCase() === "GET" && path.endsWith("/assistant")) {
        return json({ ...fullAssistantProfile, idle_auto_compact: false });
      }
      return baseFetch(input, init);
    }));

    await renderAutomation("/settings?tab=automation&manager=assistant");
    await expandAutomationGroup("auto-compaction");
    const group = automationGroup("auto-compaction");
    const idleSwitch = group.querySelector<HTMLButtonElement>('[data-settings-row="idle-auto-compact"] [role="switch"]')!;
    const idleMinutesInput = [...group.querySelectorAll<HTMLInputElement>("input")][1]!;

    // Turn idle compaction on, enter a valid unsaved value (45), turn off, then turn back on -> 45 is preserved.
    await act(async () => idleSwitch.click());
    await flush();
    await typeValue(idleMinutesInput, "45");
    expect(idleMinutesInput.value).toBe("45");

    await act(async () => idleSwitch.click());
    await flush();
    expect(idleSwitch.getAttribute("aria-checked")).toBe("false");
    expect(readCompactionDraft("assistant")?.draft.idle_auto_compact_minutes).toBe("45");

    await act(async () => idleSwitch.click());
    await flush();
    expect(idleMinutesInput.value).toBe("45");

    // Enter an invalid unsaved value (0), temporarily toggle off, then toggle back on -> 0 and invalid state return.
    await typeValue(idleMinutesInput, "0");
    expect(idleMinutesInput.getAttribute("aria-invalid")).toBe("true");
    await act(async () => idleSwitch.click());
    await flush();
    expect(readCompactionDraft("assistant")?.draft.idle_auto_compact_minutes).toBe("0");

    await act(async () => idleSwitch.click());
    await flush();
    expect(idleMinutesInput.value).toBe("0");
    expect(idleMinutesInput.getAttribute("aria-invalid")).toBe("true");
  });

  it("does not write back after unmount, clears confirmed drafts on late success, and blocks late old-assistant GET/PUT replies from overwriting another assistant", async () => {
    let putReply!: (response: Response) => void;
    let lateOldGetReply!: (response: Response) => void;
    let holdAssistantGet = false;
    const baseFetch = installApiMock();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      const mgr = new Headers(init?.headers).get("X-Persona-Manager") ?? "assistant";
      if ((init?.method ?? "GET").toUpperCase() === "PUT" && path.endsWith("/assistant")) {
        return new Promise<Response>((resolve) => {
          putReply = resolve;
        });
      }
      if (path.endsWith("/assistant")) {
        if (mgr === "assistant" && holdAssistantGet) {
          return new Promise<Response>((resolve) => {
            lateOldGetReply = resolve;
          });
        }
        return json({ ...fullAssistantProfile, manager: mgr, idle_release_minutes: mgr === "assistant" ? 20 : 42 });
      }
      return baseFetch(input, init);
    }));

    // 1. Late PUT from old assistant after switching to work must not overwrite work and must clear confirmed draft.
    await renderAutomation("/settings?tab=automation&manager=assistant");
    await expandAutomationGroup("auto-compaction");
    await typeValue(inputOf("idle-release"), "28");
    const warn = vi.spyOn(console, "error").mockImplementation(() => {});
    await act(async () => saveButton()!.click());
    await flush(3);

    await act(async () => navigate("/settings?tab=automation&manager=work"));
    await flush();
    await expandAutomationGroup("auto-compaction");
    expect(inputOf("idle-release").valueAsNumber).toBe(42);

    await act(async () => putReply(json({ ...fullAssistantProfile, manager: "assistant", idle_release_minutes: 28 })));
    await flush();
    expect(inputOf("idle-release").valueAsNumber).toBe(42);
    expect(readCompactionDraft("assistant")).toBeNull();

    // 2. Late GET from old assistant settling after switching to work must not overwrite work.
    holdAssistantGet = true;
    await act(async () => navigate("/settings?tab=automation&manager=assistant"));
    await flush(3);
    await act(async () => navigate("/settings?tab=automation&manager=work"));
    await flush();
    await expandAutomationGroup("auto-compaction");
    expect(inputOf("idle-release").valueAsNumber).toBe(42);

    await act(async () => lateOldGetReply(json({ ...fullAssistantProfile, manager: "assistant", idle_release_minutes: 15 })));
    await flush();
    expect(inputOf("idle-release").valueAsNumber).toBe(42);
    expect(warn).not.toHaveBeenCalled();
    warn.mockRestore();
  });

  it("hides saveable state and blocks write requests in read-only sessions, read-only + retained draft, and Hub 403 refusal", async () => {
    const puts: Record<string, unknown>[] = [];
    const baseFetch = installApiMock();
    let forbidWrite = false;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      const mgr = new Headers(init?.headers).get("X-Persona-Manager") ?? "assistant";
      if ((init?.method ?? "GET").toUpperCase() === "PUT" && path.endsWith("/assistant")) {
        puts.push(JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>);
        if (forbidWrite) return json({ error: "forbidden", user_message: "Read-only permission" }, 403);
      }
      if ((init?.method ?? "GET").toUpperCase() === "GET" && path.endsWith("/assistant")) {
        return json({ ...fullAssistantProfile, manager: mgr });
      }
      return baseFetch(input, init);
    }));

    // 1. Read-only session with a pre-existing draft: inputs/switches disabled and show saved values, no Save/Continue, Discard works, zero PUTs.
    writeCompactionDraft("assistant", { idle_auto_compact: false, idle_release_minutes: "39" }, "automation");
    Object.assign(getState(), { readOnlySession: true });
    await renderAutomation();
    expectAutomationGroupOpen("auto-compaction", true);
    expect(automationGroup("auto-compaction").textContent).toContain(t("settings-autocompact.read_only"));
    expect(automationGroup("auto-compaction").textContent).not.toContain(t("settings-autocompact.legacy"));
    expect(inputOf("idle-release").disabled).toBe(true);
    expect(inputOf("idle-release").valueAsNumber).toBe(20);
    const idleSwitch = automationGroup("auto-compaction").querySelector<HTMLButtonElement>('[data-settings-row="idle-auto-compact"] [role="switch"]')!;
    expect(idleSwitch.disabled).toBe(true);
    expect(idleSwitch.getAttribute("aria-checked")).toBe("true");
    expect(saveButton()).toBeUndefined();
    expect(host.querySelector("[data-compaction-draft-continue]")).toBeNull();
    expect(host.querySelector("[data-compaction-draft-discard]")).not.toBeNull();
    const form = automationGroup("auto-compaction").closest("form")!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await flush();
    expect(puts).toHaveLength(0);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-compaction-draft-discard]")!.click());
    await flush();
    expect(readCompactionDraft("assistant")).toBeNull();

    // 2. Writable session where Hub refuses with 403: Hub refusal is final, draft kept, Save disappears, 2nd submit blocked, Cancel clears draft.
    Object.assign(getState(), { readOnlySession: false });
    forbidWrite = true;
    await act(async () => navigate("/settings?tab=general"));
    await flush();
    await act(async () => navigate("/settings?tab=automation"));
    await flush();
    await expandAutomationGroup("auto-compaction");
    await typeValue(inputOf("idle-release"), "31");
    await act(async () => saveButton()!.click());
    await flush();
    expect(puts).toHaveLength(1);
    expect(automationGroup("auto-compaction").querySelector('[role="alert"]')?.textContent).toContain("Read-only permission");
    expect(automationGroup("auto-compaction").textContent).toContain(t("settings-autocompact.read_only"));
    expect(inputOf("idle-release").value).toBe("31");
    expect(saveButton()).toBeUndefined();

    // A second form submit after 403 must not send another PUT.
    const refusedForm = automationGroup("auto-compaction").closest("form")!;
    await act(async () => {
      refusedForm.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await flush();
    expect(puts).toHaveLength(1);

    // Cancel after 403 reverts value and clears persisted draft.
    const cancelBtn = [...automationGroup("auto-compaction").querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("common.cancel"),
    )!;
    await act(async () => cancelBtn.click());
    await flush();
    expect(inputOf("idle-release").valueAsNumber).toBe(20);
    expect(readCompactionDraft("assistant")).toBeNull();

    // 3. Navigating away and returning after 403 MUST remember write refusal until credential changes or server confirms writable.
    await act(async () => navigate("/settings?tab=general"));
    await flush();
    await act(async () => navigate("/settings?tab=automation&manager=assistant"));
    await flush();
    await expandAutomationGroup("auto-compaction");
    expect(automationGroup("auto-compaction").textContent).toContain(t("settings-autocompact.read_only"));
    expect(inputOf("idle-release").disabled).toBe(true);
    expect(saveButton()).toBeUndefined();
    await act(async () => {
      automationGroup("auto-compaction").closest("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await flush();
    expect(puts).toHaveLength(1);

    // Another assistant is not blocked by assistant's 403 refusal.
    await act(async () => navigate("/settings?tab=automation&manager=work"));
    await flush();
    await expandAutomationGroup("auto-compaction");
    expect(inputOf("idle-release").disabled).toBe(false);
    expect(saveButton()).not.toBeUndefined();

    // Switching credentials clears assistant's 403 refusal.
    await act(async () => {
      setToken("fresh-writable-token", "tok-fresh");
      navigate("/settings?tab=automation&manager=assistant");
    });
    await flush();
    await expandAutomationGroup("auto-compaction");
    expect(inputOf("idle-release").disabled).toBe(false);
    expect(saveButton()).not.toBeUndefined();
  });

  it("recovers valid and invalid drafts across desktop navigation, mobile back, real sessionStorage reload, and trial switches without auto-saving or leaking", async () => {
    const puts: Record<string, unknown>[] = [];
    const baseFetch = installApiMock((_url, body) => {
      puts.push(body);
      return { ...fullAssistantProfile, ...body };
    });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      const mgr = new Headers(init?.headers).get("X-Persona-Manager") ?? "assistant";
      if ((init?.method ?? "GET").toUpperCase() === "GET" && path.endsWith("/assistant")) {
        return json({ ...fullAssistantProfile, manager: mgr, main_compact_window: mgr === "assistant" ? 400_000 : 600_000 });
      }
      return baseFetch(input, init);
    }));

    await renderAutomation("/settings?tab=automation&manager=assistant");
    await expandAutomationGroup("auto-compaction");
    await typeValue(inputOf("main-compact-window"), "1");
    await typeValue(inputOf("idle-release"), "33");

    // 1. Leave to another Settings tab and come back: draft (including invalid input) is recovered without auto-save.
    await act(async () => navigate("/settings?tab=general"));
    await flush();
    await act(async () => navigate("/settings?tab=automation&manager=assistant"));
    await flush();
    expectAutomationGroupOpen("auto-compaction", true);
    expect(inputOf("main-compact-window").value).toBe("1");
    expect(inputOf("main-compact-window").getAttribute("aria-invalid")).toBe("true");
    expect(inputOf("idle-release").value).toBe("33");
    expect(host.querySelector("[data-compaction-draft-recovered]")).not.toBeNull();
    expect(host.querySelector("[data-compaction-draft-continue]")).not.toBeNull();
    expect(host.querySelector("[data-compaction-draft-discard]")).not.toBeNull();
    expect(puts).toHaveLength(0);

    // 2. Another assistant does NOT see assistant's draft.
    await act(async () => navigate("/settings?tab=automation&manager=work"));
    await flush();
    expectAutomationGroupOpen("auto-compaction", false);
    expect(host.querySelector("[data-compaction-draft-recovered]")).toBeNull();
    expect(inputOf("main-compact-window").valueAsNumber).toBe(600_000);

    // 3. Toggling the Labs trial + real reload (wipe in-memory cache so sessionStorage MUST back recovery).
    await act(async () => {
      writeCompactionSingleEditorLab(true);
    });
    expect(sessionStorage.length).toBeGreaterThan(0);
    act(() => root.unmount());
    resetCompactionDraftMemoryForTest();
    root = createRoot(host);
    await renderAutomation("/settings?tab=automation&manager=assistant");
    expectAutomationGroupOpen("auto-compaction", true);
    expect(inputOf("main-compact-window").value).toBe("1");
    expect(inputOf("idle-release").value).toBe("33");
    expect(puts).toHaveLength(0);

    // 4. Choosing Continue editing focuses the invalid input and keeps the draft.
    await act(async () => host.querySelector<HTMLButtonElement>("[data-compaction-draft-continue]")!.click());
    await flush();
    expect(host.querySelector("[data-compaction-draft-recovered]")).toBeNull();
    expect(document.activeElement).toBe(inputOf("main-compact-window"));
    expect(inputOf("idle-release").value).toBe("33");

    // 5. Mobile back button to Settings list -> reopen Automation recovers draft without auto-saving.
    mediaState.phone = true;
    act(() => root.unmount());
    root = createRoot(host);
    await renderAutomation("/settings?tab=automation&manager=assistant");
    const backBtn = host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("settings.back")}"]`)!;
    expect(backBtn).not.toBeNull();
    await act(async () => backBtn.click());
    await flush();
    expect(host.querySelector("[data-settings-v2-mobile-list]")).not.toBeNull();
    await act(async () => navigate("/settings?tab=automation&manager=assistant"));
    await flush();
    expectAutomationGroupOpen("auto-compaction", true);
    expect(inputOf("main-compact-window").value).toBe("1");
    expect(inputOf("idle-release").value).toBe("33");

    // 6. Choosing Discard clears draft, storage, and beforeunload.
    await act(async () => host.querySelector<HTMLButtonElement>("[data-compaction-draft-discard]")!.click());
    await flush();
    expect(host.querySelector("[data-compaction-draft-recovered]")).toBeNull();
    expect(inputOf("main-compact-window").valueAsNumber).toBe(400_000);
    expect(inputOf("idle-release").valueAsNumber).toBe(20);
    expect(readCompactionDraft("assistant")).toBeNull();
    const unload = new Event("beforeunload", { cancelable: true }) as BeforeUnloadEvent;
    window.dispatchEvent(unload);
    expect(unload.defaultPrevented).toBe(false);
    expect(puts).toHaveLength(0);
  });

  it("updates SettingsV2Shell search results and Modified-only live when toggling the single-editor trial", async () => {
    await initI18n("zh-Hans");
    installApiMock();
    Object.assign(getState(), { assistant: { ...fullAssistantProfile, main_compact_window: 250_000 } });
    writeCompactionSingleEditorLab(false);
    await renderAutomation("/settings?tab=general");

    // Modified-only while trial is OFF marks Models, not Automation.
    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!.click());
    await flush();
    expect(host.querySelector('[data-settings-v2-tab="models"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-v2-tab="automation"]')).toBeNull();

    // Live toggle ON updates Modified-only immediately without remounting.
    await act(async () => {
      writeCompactionSingleEditorLab(true);
    });
    await flush();
    expect(host.querySelector('[data-settings-v2-tab="automation"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-v2-tab="models"]')).toBeNull();

    // Live search points to Automation while ON, and switches back to Models when toggled OFF.
    const search = host.querySelector<HTMLInputElement>("[data-settings-search-input]")!;
    await typeValue(search, t("settings-autocompact.release_title"));
    const findHit = () => [...host.querySelectorAll<HTMLButtonElement>(".sv2-search-result")].find(
      (b) => b.textContent?.includes(t("settings-autocompact.release_title")),
    );
    expect(findHit()?.textContent).toContain(t("settings-v2.cat_automation"));

    await act(async () => {
      writeCompactionSingleEditorLab(false);
    });
    await flush();
    expect(findHit()?.textContent).toContain(t("settings-v2.cat_models"));
  });

  it("evaluates Modified only against the verified ?manager= assistant when it differs from the global selected assistant", async () => {
    writeCompactionSingleEditorLab(true);
    const profiles: Record<string, Record<string, unknown>> = {
      assistant: { ...fullAssistantProfile, manager: "assistant", main_compact_window: 250_000 },
      work: { ...fullAssistantProfile, manager: "work", main_compact_window: 400_000, idle_release_minutes: 20 },
    };
    const baseFetch = installApiMock();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      const mgr = new Headers(init?.headers).get("X-Persona-Manager") ?? "assistant";
      if ((init?.method ?? "GET").toUpperCase() === "GET" && path.endsWith("/assistant")) {
        return json(profiles[mgr] ?? profiles.assistant);
      }
      return baseFetch(input, init);
    }));

    // Global store holds modified "assistant", while URL targets default "work": Modified only must NOT blame work.
    Object.assign(getState(), { assistant: profiles.assistant });
    await renderAutomation("/settings?tab=automation&manager=work");
    await act(async () => host.querySelector<HTMLButtonElement>("[data-settings-modified-filter]")!.click());
    await flush();
    expect(host.querySelector('[data-settings-v2-tab="automation"]')).toBeNull();
    expect(host.querySelector('[data-settings-v2-tab="models"]')).toBeNull();

    // Reverse: global store holds default "assistant", while ?manager=work has modified idle_release_minutes (35).
    profiles.assistant = { ...fullAssistantProfile, manager: "assistant", main_compact_window: 400_000, idle_release_minutes: 20 };
    profiles.work = { ...fullAssistantProfile, manager: "work", main_compact_window: 400_000, idle_release_minutes: 35 };
    Object.assign(getState(), { assistant: profiles.assistant });
    await act(async () => navigate("/settings?tab=general&manager=work"));
    await flush();
    // Modified-only on General lazily fetches & verifies "work", marking Automation modified.
    expect(host.querySelector('[data-settings-v2-tab="automation"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-v2-tab="models"]')).toBeNull();
  });

  it("carries an unsaved Models compaction draft over to Automation when enabling the single-editor trial", async () => {
    const puts: Record<string, unknown>[] = [];
    installApiMock((_url, body) => {
      puts.push(body);
      return { ...fullAssistantProfile, ...body };
    });

    // Trial OFF: edit in Models without saving.
    writeCompactionSingleEditorLab(false);
    await renderAutomation("/settings?tab=models&manager=assistant");
    const modelsGroup = host.querySelector<HTMLElement>('[data-settings-group="auto-compaction"]')!;
    const modelsToggle = modelsGroup.querySelector<HTMLButtonElement>('[data-group-title] button[aria-expanded]')!;
    await act(async () => modelsToggle.click());
    await flush();
    const modelsReleaseInput = modelsGroup.querySelector<HTMLInputElement>('[data-settings-group="idle-release"] input')!;
    await typeValue(modelsReleaseInput, "37");

    // Flip trial ON: Models removes duplicate form, and Automation recovers the exact draft without auto-saving.
    await act(async () => {
      writeCompactionSingleEditorLab(true);
    });
    await flush();
    expect(host.querySelector("[data-sv2-models-compaction]")).toBeNull();

    await act(async () => navigate("/settings?tab=automation&manager=assistant"));
    await flush();
    expectAutomationGroupOpen("auto-compaction", true);
    expect(inputOf("idle-release").value).toBe("37");
    expect(host.querySelector("[data-compaction-draft-recovered]")).not.toBeNull();
    expect(puts).toHaveLength(0);
  });
});
