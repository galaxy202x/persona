// @vitest-environment jsdom
// Pilot project view (#45441): when a project has loaded direction workspace briefs, demote the background auto
// `e.one_line` out of the top header into the collapsed Profile disclosure so workspace briefs stay primary; keep
// existing header placement when pilot is off or no direction workspace is loaded.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { refreshAssistant, reset as resetStore } from "../../lib/store";
import { EntryDetail } from "./KBDetail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ONE_LINE = "Background auto guess from last month.";
const PROFILE_BODY = "Detailed background profile paragraphs.";
const DESKS = [
  { project: "site", name: "Launch readiness", direction_id: "dir-01", folder: "site/directions/launch" },
];
const CURRENT_MD = "# Current\n\nRelease checklist is nearly complete.";
const DECISIONS_MD = [
  "## Superseded",
  "- Use legacy manual deploy",
  "## Decisions",
  "- ~~Freeze UI tweaks early~~",
  "- [proposed] Defer telemetry cleanup",
  "- Ship workspace brief ahead of auto profile",
].join("\n");

let host: HTMLDivElement;
let root: Root;

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

const flush = async (rounds = 12) => {
  for (let i = 0; i < rounds; i++) await act(async () => { await Promise.resolve(); });
};

const profileDisclosure = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")]
    .find((b) => b.textContent?.trim() === t("knowledge-kbdetail.profile"));

function installFetch(opts: { summary: string; oneLine?: string; desks?: typeof DESKS }) {
  const detail = {
    detail: {
      kind: "projects",
      id: "site",
      path: "/kb/projects/site",
      meta: { name: "Website", ...(opts.oneLine ? { one_line: opts.oneLine } : {}) },
      summary: opts.summary,
    },
  };
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit = {}) => {
    const u = String(url);
    if (u.endsWith("/assistant") && !init.method) {
      return Promise.resolve(json({
        machine_id: "hub-mac",
        cwd: "/assistant",
        manager: "assistant",
        conversations: [],
      }));
    }
    if (u.endsWith("/kb/projects/site") && !init.method) return Promise.resolve(json(detail));
    if (u.endsWith("/lessons") && !init.method) return Promise.resolve(json({ enabled: true, lessons: [] }));
    if (u.endsWith("/memory") && !init.method) return Promise.resolve(json({ records: [] }));
    if (u.includes("projects.json")) return Promise.resolve(json({ text: JSON.stringify(opts.desks ?? []) }));
    if (u.includes("CURRENT.md")) return Promise.resolve(json({ text: CURRENT_MD }));
    if (u.includes("DECISIONS.md")) return Promise.resolve(json({ text: DECISIONS_MD }));
    return Promise.resolve(json({}));
  }));
}

async function mountDetail(opts: { pilot: boolean; summary: string; oneLine?: string; desks?: typeof DESKS }) {
  if (opts.pilot) localStorage.setItem("persona.labs.project_workspace", "1");
  else localStorage.removeItem("persona.labs.project_workspace");
  installFetch(opts);
  await refreshAssistant();
  act(() => root.render(
    <EntryDetail kind="projects" id="site" reloadKey={0} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />,
  ));
  await flush();
}

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetStore();
  resetManagerChoice();
  setToken("synthetic-owner-a");
  setRosterDefault("assistant");
  history.replaceState(null, "", "/kb/projects/site");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetStore();
  resetManagerChoice();
  vi.unstubAllGlobals();
  history.replaceState(null, "", "/");
});

describe("project detail auto one_line demotion with direction workspaces", () => {
  it("demotes auto one_line into the collapsed Profile disclosure when pilot and workspace desks are active", async () => {
    await mountDetail({
      pilot: true,
      oneLine: ONE_LINE,
      summary: `# Website\n\n${ONE_LINE}\n\n${PROFILE_BODY}`,
      desks: DESKS,
    });

    // Direction workspace brief is primary and filters out stale/proposed decisions.
    expect(host.textContent).toContain("Launch readiness");
    expect(host.textContent).toContain("Release checklist is nearly complete.");
    expect(host.textContent).toContain("Ship workspace brief ahead of auto profile");
    expect(host.textContent).not.toContain("Use legacy manual deploy");
    expect(host.textContent).not.toContain("Freeze UI tweaks early");
    expect(host.textContent).not.toContain("Defer telemetry cleanup");

    // Auto one_line is not shown above the tabs/workspace while Profile is collapsed.
    expect(host.textContent).not.toContain(ONE_LINE);
    const toggle = profileDisclosure();
    expect(toggle).toBeDefined();
    expect(toggle!.getAttribute("aria-expanded")).toBe("false");

    // Expanding Profile reveals both the demoted one_line and the profile body once.
    await act(async () => toggle!.click());
    await flush(4);
    expect(toggle!.getAttribute("aria-expanded")).toBe("true");
    expect(host.textContent).toContain(ONE_LINE);
    expect(host.textContent).toContain(PROFILE_BODY);
    expect(host.textContent!.split(ONE_LINE).length - 1).toBe(1);
  });

  it("keeps the Profile disclosure expandable when one_line exists without additional profile body", async () => {
    await mountDetail({
      pilot: true,
      oneLine: ONE_LINE,
      summary: `# Website\n\n${ONE_LINE}`,
      desks: DESKS,
    });

    expect(host.textContent).toContain("Launch readiness");
    expect(host.textContent).not.toContain(ONE_LINE);

    const toggle = profileDisclosure();
    expect(toggle).toBeDefined();
    expect(toggle!.getAttribute("aria-expanded")).toBe("false");

    await act(async () => toggle!.click());
    await flush(4);
    expect(host.textContent).toContain(ONE_LINE);
  });

  it("keeps one_line in the primary header when pilot is on but the project has no direction workspace", async () => {
    await mountDetail({
      pilot: true,
      oneLine: ONE_LINE,
      summary: `# Website\n\n${ONE_LINE}`,
      desks: [],
    });

    expect(host.textContent).toContain(ONE_LINE);
    expect(profileDisclosure()).toBeUndefined();
  });

  it("keeps existing layout unchanged when pilot is off", async () => {
    await mountDetail({
      pilot: false,
      oneLine: ONE_LINE,
      summary: `# Website\n\n${ONE_LINE}\n\n${PROFILE_BODY}`,
      desks: DESKS,
    });

    expect(host.textContent).toContain(ONE_LINE);
    expect(host.textContent).toContain(PROFILE_BODY);
    expect(host.textContent).not.toContain("Launch readiness");
    expect(profileDisclosure()).toBeUndefined();
  });
});
