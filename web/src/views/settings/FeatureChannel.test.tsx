// @vitest-environment jsdom
// Settings › Labs › New features (#35374, docs/architecture/feature-channels.md): the channel at the top while the
// manager names feature_channels, a confirmation listing what a switch turns on and off with the model-quota mark,
// and each registered lab's stage, own choice and way back to the default.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { hasKey, t } from "../../i18n";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetRoster } from "../../lib/managers";
import { getState, reset as resetStore } from "../../lib/store";
import { createPrng } from "../../test/mbt-engine";
import type { FeatureChannel, FeatureDecision } from "../../lib/types";
import { BROWSER_FEATURES, FEATURE_CHANNELS, FeatureChannelChoice, useFeatureMarks, useFeatureChannels, WEB_FEATURES } from "./FeatureChannel";
import { LabsSettings } from "./Labs";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let puts: Record<string, unknown>[];

beforeEach(() => {
  localStorage.clear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  puts = [];
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  resetStore();
  resetRoster();
  resetManagerChoice();
  localStorage.clear();
});

const settle = async () => {
  for (let i = 0; i < 4; i++) await act(async () => {});
};
const decision = (id: string, stage: FeatureDecision["stage"], effective: boolean, source: FeatureDecision["source"] = "channel",
  cost: FeatureDecision["cost"] = "none"): FeatureDecision => ({ id, stage, effective, source, cost });
const FEATURES = [
  decision("verify_drawer", "beta", false),
  decision("review_report", "beta", true, "override"),
  decision("timeline_highlights", "beta", false, "channel", "model"),
  decision("main_context_menu", "beta", true, "override"),
  decision("visual_answers_lane2b", "dev", false),
  decision("graph_narrow", "beta", false),
  decision("terminal_native_vt", "beta", false),
  decision("hide_leader_view_bar", "beta", false),
];
const CHANGES = {
  beta: { on: ["verify_drawer", "timeline_highlights", "graph_narrow", "terminal_native_vt", "hide_leader_view_bar"], off: [] },
  dev: { on: ["verify_drawer", "timeline_highlights", "visual_answers_lane2b", "graph_narrow", "terminal_native_vt"], off: [] },
};

/** Labs for the default assistant "assistant" on `channel`; the hub names feature_channels unless `capability` is false. */
async function render({ channel = "stable" as FeatureChannel, features = FEATURES, capability = true } = {}) {
  setRosterDefault("assistant");
  const view = { manager: "assistant", feature_channel: channel, features, feature_channel_changes: CHANGES, review_report: true, main_context_menu: true };
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (url.endsWith("/api/v1/assistant") && init?.method === "PUT") {
      puts.push({ ...JSON.parse(String(init.body)), manager: new Headers(init.headers).get(MANAGER_HEADER) });
      return Response.json(view);
    }
    return Response.json(url.endsWith("/api/v1/assistant") ? view : { manager: "assistant" });
  });
  Object.assign(getState(), {
    features: capability ? [FEATURE_CHANNELS] : [],
    labsSeen: undefined,
    assistant: { machine_id: "m", conversations: [], ...view },
  });
  act(() => root.render(<LabsSettings />));
  await settle();
}
const choice = () => host.querySelector<HTMLElement>("[data-feature-channel]");
const radio = (label: string) => [...choice()!.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((r) => r.textContent === label)!;
const row = (field: string, doc: string) => host.querySelector<HTMLElement>(`[data-configuration="${doc}"] [data-configuration-field="${field}"]`)!;
const click = async (el: HTMLElement) => {
  act(() => el.click());
  await settle();
};

describe("Labs › New features", () => {
  it("needs the manager to name feature_channels", async () => {
    await render({ capability: false });
    expect(choice()).toBeNull();
    expect(row("enabled", "verify-drawer").querySelector("[data-feature-stage]")).toBeNull();
  });

  it("offers Stable and Early access, and In development only with Developing Persona or when already on it", async () => {
    await render();
    const labels = () => [...choice()!.querySelectorAll('[role="radio"]')].map((r) => r.textContent);
    expect(labels()).toEqual([t("settings-labs.channel_stable"), t("settings-labs.channel_beta")]);
    expect(host.textContent).toContain(t("settings-labs.channel_footer_stable"));
    act(() => root.unmount());
    root = createRoot(host);
    localStorage.setItem("persona.devMode", "2026-12-19T00:00:00.000Z");
    await render();
    expect(labels()).toEqual([t("settings-labs.channel_stable"), t("settings-labs.channel_beta"), t("settings-labs.channel_dev")]);
    act(() => root.unmount());
    root = createRoot(host);
    localStorage.clear();
    await render({ channel: "dev" });
    expect(labels()).toContain(t("settings-labs.channel_dev"));
  });

  it("counts the labs still in testing that the channel has on, leaving out a browser's own", async () => {
    await render({ channel: "beta", features: [decision("verify_drawer", "beta", true), decision("graph_narrow", "beta", true), decision("review_report", "beta", false, "override")] });
    expect(host.textContent).toContain(t("settings-labs.channel_footer_beta", { count: 1 }));
  });

  it("asks before switching, listing what turns on with the model-quota mark, then writes the channel", async () => {
    await render();
    await click(radio(t("settings-labs.channel_beta")));
    const dialog = document.querySelector<HTMLElement>('[data-feature-channel-confirm="beta"]')!;
    expect(dialog.textContent).toContain(t("settings-labs.channel_confirm_note"));
    expect([...dialog.querySelectorAll("[data-feature-change]")].map((li) => li.getAttribute("data-feature-change")))
      .toEqual(["verify_drawer", "timeline_highlights"]);
    // A browser's own labs, another client's, and the direction bar (not on the channel here yet) are not listed.
    expect(dialog.querySelector('[data-feature-change="timeline_highlights"]')!.textContent).toContain(t("settings-labs.uses_model"));
    expect(dialog.querySelector('[data-feature-change="verify_drawer"]')!.textContent).not.toContain(t("settings-labs.uses_model"));
    expect(puts).toEqual([]);
    const confirm = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-labs.channel_confirm_switch"))!;
    await click(confirm);
    expect(puts).toEqual([{ feature_channel: "beta", expected_feature_channel: "stable", manager: "assistant" }]);
    expect(document.querySelector("[data-feature-channel-confirm]")).toBeNull();
  });

  it("marks each lab's stage and a choice of the owner's own, with the way back to the default", async () => {
    await render();
    expect(row("enabled", "verify-drawer").querySelector("[data-feature-stage]")?.textContent).toBe(t("settings-labs.channel_beta"));
    expect(row("enabled", "verify-drawer").querySelector("[data-feature-own]")).toBeNull();
    const review = row("review_report", "review-report");
    expect(review.querySelector("[data-feature-own]")?.getAttribute("aria-label")).toBe(t("settings-labs.set_by_you"));
    act(() => review.querySelector<HTMLButtonElement>("[data-configuration-details] button")!.click());
    expect(review.textContent).toContain(t("settings-labs.default_beta"));
    await click(review.querySelector<HTMLButtonElement>('[data-testid="feature-default"]')!);
    expect(puts).toEqual([{ feature_overrides: { review_report: null }, expected_feature_overrides: { review_report: true }, manager: "assistant" }]);
    const menu = row("main_context_menu", "assistant-main-context-menu");
    act(() => menu.querySelector<HTMLButtonElement>("[data-configuration-details] button")!.click());
    await click(menu.querySelector<HTMLButtonElement>('[data-testid="feature-default"]')!);
    expect(puts[1]).toEqual({ main_context_menu: null, expected_ui_labs: { main_context_menu: true }, manager: "assistant" });
  });

  it("offers the new version of a lab kept on its previous one", async () => {
    await render({ features: [decision("verify_drawer", "stable", false, "kept_previous")] });
    const kept = row("enabled", "verify-drawer").querySelector<HTMLElement>("[data-feature-kept]")!;
    expect(kept.textContent).toContain(t("settings-labs.kept_previous"));
    expect(row("enabled", "verify-drawer").querySelector("[data-feature-stage]")).toBeNull();
    await click(kept.querySelector("button")!);
    expect(puts).toEqual([{ feature_overrides: { verify_drawer: true }, expected_feature_overrides: { verify_drawer: null }, manager: "assistant" }]);
  });
});

describe("the labs the web shows", () => {
  // spec/features.yaml, read the way scripts/gen/feature_registry_go.py lists what a manager decides.
  const registry = readFileSync(resolve(import.meta.dirname, "../../../../spec/features.yaml"), "utf8")
    .split(/\n  - id: /).slice(1).map((entry) => {
      const value = (key: string) => entry.match(new RegExp(`\\n    ${key}: (.*)`))?.[1];
      return {
        id: entry.split("\n")[0].trim(), stage: value("stage"), scope: value("scope"), clients: value("clients") ?? "",
        decided: value("scope") === "device" || (/\{field: /.test(value("stored") ?? "") && !value("lock") && !value("file_default")),
      };
    });
  const web = registry.filter((f) => f.stage !== "removed" && f.decided && /\bweb\b/.test(f.clients));

  it("are every registered lab the manager decides that shows on the web, with a title in each language", () => {
    expect(Object.keys(WEB_FEATURES).sort()).toEqual(web.map((f) => f.id).sort());
    for (const { title } of Object.values(WEB_FEATURES)) expect(hasKey(title), title).toBe(true);
  });

  it("name the browser's own labs as the registry scopes them", () => {
    expect([...BROWSER_FEATURES].sort()).toEqual(web.filter((f) => f.scope === "device").map((f) => f.id).sort());
  });
});

describe("FeatureChannel concurrency and scope fencing", () => {
  const deferred = <T,>() => {
    let resolve!: (value: T) => void;
    let reject!: (reason: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  };

  const clickSync = (el: HTMLElement) => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };

  it("blocks duplicate channel switch and mark writes, resets confirm dialog on manager switch, and sequences linked reads", async () => {
    setRosterDefault("assistant");
    const putGate1 = deferred<Response>();
    const putGate2 = deferred<Response>();
    let putCalls = 0;

    const makeView = (manager: string, channel: FeatureChannel) => ({
      manager,
      feature_channel: channel,
      features: FEATURES,
      feature_channel_changes: CHANGES,
      review_report: true,
      main_context_menu: true,
    });

    const linkedGet1 = deferred<Response>();
    let linkedGets = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER) ?? "assistant";
      if (url.endsWith("/api/v1/assistant") && init?.method === "PUT") {
        putCalls++;
        puts.push({ ...JSON.parse(String(init.body)), manager: mgr });
        return putCalls === 1 ? putGate1.promise : putGate2.promise;
      }
      if (url.endsWith("/api/v1/assistant") && mgr === "linked-mgr") {
        linkedGets++;
        return linkedGet1.promise;
      }
      return Response.json(makeView(mgr, mgr === "mgr-b" ? "beta" : "stable"));
    });

    Object.assign(getState(), {
      features: [FEATURE_CHANNELS],
      labsSeen: undefined,
      assistant: { machine_id: "m", conversations: [], ...makeView("assistant", "stable") },
    });

    // 1. ChannelConfirm double-click + same-tick Cancel + manager switch clearing target.
    function Host({ manager }: { manager: string }) {
      const marks = useFeatureMarks(manager);
      const reviewMark = marks?.("review-report", "review_report");
      const menuMark = marks?.("assistant-main-context-menu", "main_context_menu");
      return (
        <div>
          <FeatureChannelChoice manager={manager} />
          <div data-mark="review">{reviewMark?.details}{reviewMark?.notice}</div>
          <div data-mark="menu">{menuMark?.details}{menuMark?.notice}</div>
        </div>
      );
    }

    await act(async () => root.render(<Host manager="assistant" />));
    await settle();

    await click(radio(t("settings-labs.channel_beta")));
    expect(document.querySelector('[data-feature-channel-confirm="beta"]')).not.toBeNull();
    const confirmBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-labs.channel_confirm_switch"))!;
    const cancelBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("common.cancel"))!;

    await act(async () => {
      clickSync(confirmBtn);
      clickSync(confirmBtn);
      clickSync(cancelBtn);
    });
    expect(putCalls).toBe(1);
    expect(document.querySelector('[data-feature-channel-confirm="beta"]')).not.toBeNull();

    // Switch manager while confirm dialog is open: dialog must close and stale failure must NOT leak.
    await act(async () => root.render(<Host manager="mgr-b" />));
    await settle();
    expect(document.querySelector("[data-feature-channel-confirm]")).toBeNull();
    await act(async () => putGate1.reject(new Error("late mgr-a channel fail")));
    await settle();

    // 2. useFeatureMarks synchronous double-click across two feature rows must issue only 1 PUT.
    const reviewResetBtn = host.querySelector<HTMLButtonElement>('[data-mark="review"] [data-testid="feature-default"]')!;
    const menuResetBtn = host.querySelector<HTMLButtonElement>('[data-mark="menu"] [data-testid="feature-default"]')!;
    await act(async () => {
      clickSync(reviewResetBtn);
      clickSync(reviewResetBtn);
      clickSync(menuResetBtn);
    });
    expect(putCalls).toBe(2);

    // Switch back to assistant while mgr-b mark PUT is in flight, then reject mgr-b PUT:
    // mgr-b's error must NOT render inside assistant's review row!
    await act(async () => root.render(<Host manager="assistant" />));
    await settle();
    await act(async () => putGate2.reject(new Error("late mgr-b override fail")));
    await settle();
    expect(host.querySelector('[data-mark="review"] [role="alert"]')).toBeNull();

    // 3. Linked manager read settles cleanly when current.
    function LinkedProbe() {
      const ch = useFeatureChannels("linked-mgr");
      return <div data-linked-channel={ch?.channel ?? "none"} />;
    }
    await act(async () => root.render(<LinkedProbe />));
    await settle();
    expect(linkedGets).toBe(1);
    await act(async () => linkedGet1.resolve(Response.json(makeView("linked-mgr", "dev"))));
    await settle();
    expect(host.querySelector("[data-linked-channel]")?.getAttribute("data-linked-channel")).toBe("dev");
  });

  it("preserves single-flight channel/mark writes and manager isolation across seeded interleavings", async () => {
    setRosterDefault("assistant");
    const clickSync = (el: HTMLElement) => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    };
    const managers = ["assistant", "mgr-b"] as const;

    const hits = {
      duplicateChannelConfirmBlocked: 0,
      closeBlockedDuringConfirm: 0,
      duplicateMarkWriteBlocked: 0,
      managerSwitchDuringConfirm: 0,
      managerSwitchDuringMark: 0,
      staleErrorSuppressed: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 9137);
      const makeView = (manager: string) => ({
        manager,
        feature_channel: "stable" as FeatureChannel,
        features: FEATURES,
        feature_channel_changes: CHANGES,
        review_report: true,
        main_context_menu: true,
      });

      interface PendingPut {
        kind: "channel" | "mark";
        manager: string;
        epoch: number;
        resolve: (r: Response) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingPut[] = [];
      let mounted = true;
      let activeMgr: string = "assistant";
      let epoch = 0;
      let channelPutsInEpoch = 0;
      let markPutsInEpoch = 0;

      vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
        const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
        const mgr = new Headers(init?.headers).get(MANAGER_HEADER) ?? activeMgr;
        if (url.endsWith("/api/v1/assistant") && init?.method === "PUT") {
          const body = JSON.parse(String(init.body)) as Record<string, unknown>;
          const kind = "feature_channel" in body ? "channel" : "mark";
          if (kind === "channel") channelPutsInEpoch++;
          else markPutsInEpoch++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind, manager: mgr, epoch, resolve, reject });
          });
        }
        return Response.json(makeView(mgr));
      });

      Object.assign(getState(), {
        features: [FEATURE_CHANNELS],
        labsSeen: undefined,
        assistant: { machine_id: "m", conversations: [], ...makeView("assistant") },
      });

      function Host({ manager }: { manager: string }) {
        const marks = useFeatureMarks(manager);
        const reviewMark = marks?.("review-report", "review_report");
        const menuMark = marks?.("assistant-main-context-menu", "main_context_menu");
        return (
          <div>
            <FeatureChannelChoice manager={manager} />
            <div data-mark="review">{reviewMark?.details}{reviewMark?.notice}</div>
            <div data-mark="menu">{menuMark?.details}{menuMark?.notice}</div>
          </div>
        );
      }

      await act(async () => root.render(<Host manager={activeMgr} />));
      await settle();

      const settlePut = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const stale = !mounted || item.epoch !== epoch || item.manager !== activeMgr;
        const fail = rng.bool(0.5);
        await act(async () => {
          if (fail) item.reject(new Error(`fail-${item.kind}-${item.manager}`));
          else item.resolve(Response.json(makeView(item.manager)));
        });
        await settle();

        if (!mounted) {
          hits.unmountSettledSafely++;
        } else if (stale && fail) {
          expect(host.querySelector('[data-mark="review"] [role="alert"]'), `seed=${seed}: stale mark error leaked`).toBeNull();
          expect(host.querySelector('[data-mark="menu"] [role="alert"]'), `seed=${seed}: stale mark error leaked`).toBeNull();
          hits.staleErrorSuppressed++;
        }
      };

      for (let step = 0; step < 14; step++) {
        if (seed % 2 === 0 && step >= 6 && pending.length > 0) break;
        const roll = rng.next();
        const hasChannelPending = pending.some((p) => p.kind === "channel" && p.epoch === epoch);
        const hasMarkPending = pending.some((p) => p.kind === "mark" && p.epoch === epoch);
        const hasConfirmDialog = document.querySelector("[data-feature-channel-confirm]") !== null;

        if (!hasConfirmDialog && !hasChannelPending && roll < 0.35 && choice()) {
          await click(radio(t("settings-labs.channel_beta")));
          const confirmBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-labs.channel_confirm_switch"));
          const cancelBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("common.cancel"));
          if (confirmBtn && cancelBtn) {
            const before = channelPutsInEpoch;
            await act(async () => {
              clickSync(confirmBtn);
              clickSync(confirmBtn);
              clickSync(cancelBtn);
            });
            expect(channelPutsInEpoch).toBe(before + 1);
            expect(document.querySelector("[data-feature-channel-confirm]")).not.toBeNull();
            hits.duplicateChannelConfirmBlocked++;
            hits.closeBlockedDuringConfirm++;
          }
        } else if (!hasMarkPending && roll < 0.65) {
          const b1 = host.querySelector<HTMLButtonElement>('[data-mark="review"] [data-testid="feature-default"]');
          const b2 = host.querySelector<HTMLButtonElement>('[data-mark="menu"] [data-testid="feature-default"]');
          if (b1 && b2) {
            const before = markPutsInEpoch;
            await act(async () => {
              clickSync(b1);
              clickSync(b1);
              clickSync(b2);
            });
            expect(markPutsInEpoch).toBe(before + 1);
            hits.duplicateMarkWriteBlocked++;
          }
        } else if (roll < 0.85) {
          if (hasChannelPending) hits.managerSwitchDuringConfirm++;
          if (hasMarkPending) hits.managerSwitchDuringMark++;
          activeMgr = managers.find((m) => m !== activeMgr)!;
          epoch++;
          channelPutsInEpoch = 0;
          markPutsInEpoch = 0;
          await act(async () => root.render(<Host manager={activeMgr} />));
          await settle();
          expect(document.querySelector("[data-feature-channel-confirm]")).toBeNull();
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.epoch !== epoch);
          await settlePut(staleIdx >= 0 && rng.bool(0.7) ? staleIdx : rng.int(pending.length));
        }
      }

      if (pending.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (pending.length > 0) await settlePut(0);
      } else {
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateChannelConfirmBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.closeBlockedDuringConfirm).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateMarkWriteBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.managerSwitchDuringConfirm + hits.managerSwitchDuringMark).toBeGreaterThanOrEqual(4);
    expect(hits.staleErrorSuppressed).toBeGreaterThanOrEqual(2);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
