// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { initI18n } from "../i18n";
import { USAGE_TIMELINE_OPEN_KEY, USAGE_UNCONNECTED_OPEN_KEY } from "../lib/usage-popover-model";
import type { UnconnectedProvider, UsageAccount } from "../lib/usage-windows";
import { UsagePanel, UsagePopover } from "./UsagePopover";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const now = Date.UTC(2026, 11, 11);
const email = "subscription.account@example.com";
const computers = ["Long name for the studio computer", "Long name for the notebook computer"];
const account: UsageAccount = {
  id: "example-account",
  provider: "antigravity",
  name: "Antigravity Ultra",
  account_label: email,
  plan: "ultra",
  local: true,
  machines: computers,
  use: { state: "active", active_on: [computers[1]] },
  sampled_at: new Date(now - 60_000).toISOString(),
  windows: [{ label: "5h", window_minutes: 300, used_percent: 35, resets_at: new Date(now + 3600_000).toISOString() }],
};
const accounts = [account];
const unconnected: UnconnectedProvider[] = [{ id: "claude", title: "Claude Code", agent: "claude" }];

describe("sidebar subscription usage", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    await initI18n("en");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    localStorage.clear();
    await initI18n("zh-Hans");
  });

  const button = (selector: string) => host.querySelector<HTMLButtonElement>(selector)!;
  const timeline = () => button("[data-usage-timeline-toggle]");
  const setup = () => button("[data-usage-unconnected-toggle]");

  it("opens both footer sections by default and remembers each choice across mounts", () => {
    act(() => root.render(<UsagePopover key="first" fitAnchor accounts={accounts} unconnected={unconnected} now={now} />));
    expect(timeline().getAttribute("aria-expanded")).toBe("true");
    expect(setup().getAttribute("aria-expanded")).toBe("true");
    expect(document.getElementById(timeline().getAttribute("aria-controls")!)?.querySelector("[data-usage-timeline]")).toBeTruthy();
    expect(document.getElementById(setup().getAttribute("aria-controls")!)?.querySelector("[data-usage-unconnected-list]")).toBeTruthy();

    act(() => timeline().click());
    expect(localStorage.getItem(USAGE_TIMELINE_OPEN_KEY)).toBe("0");
    expect(localStorage.getItem(USAGE_UNCONNECTED_OPEN_KEY)).toBeNull();

    act(() => root.render(<UsagePopover key="second" fitAnchor accounts={accounts} unconnected={unconnected} now={now} />));
    expect(timeline().getAttribute("aria-expanded")).toBe("false");
    expect(setup().getAttribute("aria-expanded")).toBe("true");
    act(() => setup().click());
    expect(localStorage.getItem(USAGE_UNCONNECTED_OPEN_KEY)).toBe("0");

    act(() => root.render(<UsagePopover key="unconnected-only" fitAnchor accounts={[]} unconnected={unconnected} now={now} />));
    expect(setup().getAttribute("aria-expanded")).toBe("false");
    act(() => setup().click());
    expect(setup().getAttribute("aria-expanded")).toBe("true");
    expect(localStorage.getItem(USAGE_UNCONNECTED_OPEN_KEY)).toBe("1");
    expect(localStorage.getItem(USAGE_TIMELINE_OPEN_KEY)).toBe("0");
  });

  it("keeps quota and reset visible while full email, sources and current use are one disclosure away", () => {
    act(() => root.render(<UsagePopover fitAnchor accounts={accounts} unconnected={unconnected} now={now} />));
    const card = host.querySelector('[data-usage-provider="antigravity"]')!;
    const details = button("[data-usage-account-details] button");
    expect(card.querySelector('[role="progressbar"]')).not.toBeNull();
    expect(card.querySelector("[data-usage-reset]")).not.toBeNull();
    expect(card.querySelector("[data-usage-plan]")?.textContent).toBe("Ultra");
    expect(card.querySelectorAll("h3")).toHaveLength(1);
    expect(card.textContent).not.toContain(computers[1]);
    expect(details.textContent).toBe("Account details");
    expect(details.querySelector("span[title]")?.getAttribute("title")).toBe(email);
    expect(details.getAttribute("aria-expanded")).toBe("false");

    act(() => details.click());
    const body = document.getElementById(details.getAttribute("aria-controls")!)!;
    expect(body.querySelector("[data-usage-account-label]")?.textContent).toBe(email);
    expect(body.querySelector("[data-usage-source]")?.textContent).toContain(computers.join(" · "));
    expect(body.querySelector('[data-usage-account-use="active"]')?.textContent).toBe(`In use on ${computers[1]}`);
    expect(host.querySelector("[data-usage-timeline] [data-usage-account-label]")?.classList.contains("truncate")).toBe(false);
  });

  it("keeps the wide page and side panel layout and honors a previously saved timeline preference", () => {
    localStorage.setItem(USAGE_TIMELINE_OPEN_KEY, "true");
    act(() => root.render(<UsagePanel inPage accounts={accounts} unconnected={unconnected} now={now} onClose={() => {}} />));
    expect(host.querySelector("[data-usage-panel]")?.hasAttribute("data-in-page")).toBe(true);
    expect(host.querySelector("[data-usage-account-details]")).toBeNull();
    expect(host.querySelector("[data-usage-source]")?.textContent).toBe(computers.join(" · "));
    expect(timeline().getAttribute("aria-expanded")).toBe("true");
    expect(setup().getAttribute("aria-expanded")).toBe("false");

    act(() => timeline().click());
    act(() => root.render(<UsagePanel key="side-panel" accounts={accounts} unconnected={unconnected} now={now} onClose={() => {}} />));
    expect(host.querySelector("[data-usage-panel]")?.hasAttribute("data-in-page")).toBe(false);
    expect(host.querySelector("[data-usage-account-details]")).toBeNull();
    expect(timeline().getAttribute("aria-expanded")).toBe("false");
  });
});
