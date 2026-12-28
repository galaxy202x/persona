// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";
import { AUTO_POPUP_SETTING, MANUAL_READ_SETTING, type Changelog, type Highlight } from "./hub-changelog";

interface DeferredChangelog {
  since?: string;
  lang: string;
  ownerAtStart: string;
  signal: AbortSignal;
  aborted: boolean;
  resolve: (c: Changelog) => void;
  reject: (err: unknown) => void;
}

interface DeferredPrefWrite {
  kind: "auto" | "manual";
  enabled: boolean;
  ownerAtStart: string;
  resolve: (ok: boolean) => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  reads: [] as DeferredChangelog[],
  writes: [] as DeferredPrefWrite[],
  toasts: [] as { text: string; tone?: string }[],
  manualValue: false,
}));

const setOwner = (next: string) => {
  harness.currentOwner = next;
  harness.ownerListeners.forEach((fn) => fn());
};

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => harness.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    harness.ownerListeners.add(listener);
    return () => harness.ownerListeners.delete(listener);
  },
}));

vi.mock("../../lib/read-setting", async (orig) => ({
  ...(await orig<typeof import("../../lib/read-setting")>()),
  getReadSetting: () => ({ manual: harness.manualValue }),
  setManualRead: (enable: boolean) =>
    new Promise<void>((resolve, reject) => {
      harness.writes.push({
        kind: "manual",
        enabled: enable,
        ownerAtStart: harness.currentOwner,
        resolve: () => {
          harness.manualValue = enable;
          resolve();
        },
        reject,
      });
    }),
}));

vi.mock("./hub-changelog", async (orig) => ({
  ...(await orig<typeof import("./hub-changelog")>()),
  useAutoPopupPreference: () => ({ enabled: true, saving: false }),
  loadChangelog: (since: string | undefined, lang: string, signal: AbortSignal) =>
    new Promise<Changelog>((resolve, reject) => {
      const req: DeferredChangelog = {
        since,
        lang,
        ownerAtStart: harness.currentOwner,
        signal,
        aborted: signal.aborted,
        resolve,
        reject,
      };
      signal.addEventListener("abort", () => {
        req.aborted = true;
        reject(new DOMException("Aborted", "AbortError"));
      });
      harness.reads.push(req);
    }),
  saveAutoPopupPreference: (enabled: boolean) =>
    new Promise<boolean>((resolve, reject) => {
      harness.writes.push({
        kind: "auto",
        enabled,
        ownerAtStart: harness.currentOwner,
        resolve,
        reject,
      });
    }),
}));

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => {
    harness.toasts.push({ text, tone });
  },
}));

const { default: WhatsNewDialog } = await import("./WhatsNewDialog");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const manualHighlight: Highlight = {
  title: "Manual Read",
  description: "Keep unread until marked.",
  try_it: { action: "toggle", setting_key: MANUAL_READ_SETTING, settings_path: "/settings/hub#read-group", enabled: false },
};

const makeChangelog = (tag: string, headSha = "a".repeat(40)): Changelog => ({
  head_sha: headSha,
  since_sha: "0".repeat(40),
  locale: "en",
  has_user_facing_changes: true,
  summary_status: "cached",
  summary_pending: false,
  truncated: false,
  highlights: [{ ...manualHighlight, title: `Highlight ${tag}` }],
  changes: [{ kind: "feature", title: `Change ${tag}` }],
  auto_popup_enabled: true,
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
};

const dialog = () => document.body.querySelector<HTMLElement>('[role="dialog"]');
const btnByText = (label: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

beforeEach(async () => {
  await initI18n("en");
  harness.currentOwner = "owner-a";
  harness.ownerListeners.clear();
  harness.reads.length = 0;
  harness.writes.length = 0;
  harness.toasts.length = 0;
  harness.manualValue = false;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("WhatsNewDialog concurrency and scope fencing", () => {
  it("resets stale changelog data and error immediately when reopened with a different request", async () => {
    const onDismiss = vi.fn();
    const clA = makeChangelog("RELEASE-A", "1".repeat(40));

    act(() =>
      root.render(
        <WhatsNewDialog
          open
          request={{ initial: clA, since: "a", lang: "en", onDismiss }}
          onDismiss={onDismiss}
        />,
      ),
    );
    await flush();
    expect(dialog()!.textContent).toContain("Highlight RELEASE-A");

    // Close and reopen without `initial` for a new `since` ("b"): stale RELEASE-A must NOT stay visible or be passed to onDismiss!
    act(() =>
      root.render(
        <WhatsNewDialog
          open={false}
          request={{ initial: clA, since: "a", lang: "en", onDismiss }}
          onDismiss={onDismiss}
        />,
      ),
    );
    act(() =>
      root.render(
        <WhatsNewDialog
          open
          request={{ since: "b", lang: "en", onDismiss }}
          onDismiss={onDismiss}
        />,
      ),
    );
    await flush();
    expect(dialog()!.textContent).not.toContain("Highlight RELEASE-A");
    expect(harness.reads).toHaveLength(1);

    // Dismissing while Request B is loading must pass undefined, NOT stale clA.
    act(() => btnByText(t("settings-hubsettings.got_it"))!.click());
    expect(onDismiss).toHaveBeenCalledWith(undefined);
  });

  it("serializes disableAutoPopup and suppresses post-unmount/cross-owner toasts for both footer opt-out and highlight toggles", async () => {
    const cl = makeChangelog("R1");
    act(() =>
      root.render(
        <WhatsNewDialog
          open
          request={{ initial: cl, since: "a", lang: "en", onDismiss: () => {} }}
          onDismiss={() => {}}
        />,
      ),
    );
    await flush();

    // Rapid double-click on "Don't show automatically" must invoke saveAutoPopupPreference only once.
    const optOut = btnByText(t("whats-new.disable_auto"))!;
    act(() => {
      optOut.click();
      optOut.click();
    });
    expect(harness.writes.filter((w) => w.kind === "auto")).toHaveLength(1);

    // Unmount while opt-out write is in flight -> late resolve/reject must emit zero toasts.
    const autoOp = harness.writes.shift()!;
    act(() => root.unmount());
    autoOp.resolve(true);
    await flush();
    expect(harness.toasts).toHaveLength(0);

    // Remount, click Highlight "Try it", switch credential owner while in flight -> failure must NOT toast.
    root = createRoot(host);
    act(() =>
      root.render(
        <WhatsNewDialog
          open
          request={{ initial: cl, since: "a", lang: "en", onDismiss: () => {} }}
          onDismiss={() => {}}
        />,
      ),
    );
    await flush();

    const tryBtn = btnByText(t("whats-new.try_it"))!;
    act(() => {
      tryBtn.click();
      tryBtn.click();
    });
    expect(harness.writes.filter((w) => w.kind === "manual")).toHaveLength(1);
    const manualOp = harness.writes.shift()!;

    await act(async () => setOwner("owner-b"));
    await flush();
    manualOp.reject(new Error("stale owner failure"));
    await flush();
    expect(harness.toasts).toHaveLength(0);
    // Unused import check: reference AUTO_POPUP_SETTING cleanly.
    expect(AUTO_POPUP_SETTING).toBe("hub.changelog_auto_popup");
  });

  it("satisfies single-flight and scope-reset invariants across bounded interleavings (16 seeds)", async () => {
    const requests = [
      { since: "s1", lang: "en" },
      { since: "s2", lang: "ja" },
    ];
    const hits = {
      dupOptOutBlocked: 0,
      dupToggleBlocked: 0,
      liveAutoToast: 0,
      staleWriteDropped: 0,
      staleReadDropped: 0,
      ownerSwitch: 0,
      requestSwitch: 0,
      unmountDrop: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 4519);
      harness.currentOwner = "owner-a";
      harness.reads.length = 0;
      harness.writes.length = 0;
      harness.toasts.length = 0;
      harness.manualValue = false;

      let reqIdx = 0;
      let isOpen = true;
      let mounted = true;
      let scopeGen = 0;
      const opGen = new WeakMap<object, { gen: number; owner: string }>();
      const tag = () => {
        for (const r of harness.reads) if (!opGen.has(r)) opGen.set(r, { gen: scopeGen, owner: harness.currentOwner });
        for (const w of harness.writes) if (!opGen.has(w)) opGen.set(w, { gen: scopeGen, owner: harness.currentOwner });
      };

      const renderCur = () => {
        const req = requests[reqIdx]!;
        act(() =>
          root.render(
            <WhatsNewDialog
              open={isOpen}
              request={{ since: req.since, lang: req.lang, onDismiss: () => {} }}
              onDismiss={() => {}}
            />,
          ),
        );
      };

      renderCur();
      await flush();
      tag();

      for (let step = 0; step < 36; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (harness.writes.length > 0 && rng.bool(0.75)) {
            const [w] = harness.writes.splice(0, 1);
            const toastsBefore = harness.toasts.length;
            if (rng.bool(0.4)) w!.reject(new Error("boom"));
            else w!.resolve(true);
            await flush();
            expect(harness.toasts.length).toBe(toastsBefore);
            hits.unmountDrop += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            isOpen = true;
            scopeGen += 1;
            renderCur();
            await flush();
            tag();
          }
          continue;
        }

        if (roll < 12) {
          reqIdx = reqIdx === 0 ? 1 : 0;
          scopeGen += 1;
          hits.requestSwitch += 1;
          renderCur();
          await flush();
          tag();
        } else if (roll < 20) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          scopeGen += 1;
          hits.ownerSwitch += 1;
          await act(async () => setOwner(nextOwner));
          await flush();
          tag();
        } else if (roll < 26 || (roll < 34 && harness.writes.length > 0)) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          scopeGen += 1;
        } else if (roll < 48) {
          const optOut = btnByText(t("whats-new.disable_auto"));
          if (optOut && !optOut.disabled) {
            const before = harness.writes.filter((w) => w.kind === "auto").length;
            act(() => {
              optOut.click();
              optOut.click();
            });
            const added = harness.writes.filter((w) => w.kind === "auto").length - before;
            expect(added).toBeLessThanOrEqual(1);
            if (added === 1) hits.dupOptOutBlocked += 1;
            await flush();
            tag();
          }
        } else if (roll < 62) {
          const tryBtn = btnByText(t("whats-new.try_it")) ?? btnByText(t("whats-new.undo"));
          if (tryBtn && !tryBtn.disabled) {
            const before = harness.writes.filter((w) => w.kind === "manual").length;
            act(() => {
              tryBtn.click();
              tryBtn.click();
            });
            const added = harness.writes.filter((w) => w.kind === "manual").length - before;
            expect(added).toBeLessThanOrEqual(1);
            if (added === 1) hits.dupToggleBlocked += 1;
            await flush();
            tag();
          }
        } else if (harness.reads.length > 0 && rng.bool(0.5)) {
          const liveIdx = harness.reads.findIndex((r) => !r.aborted);
          const idx = liveIdx >= 0 && rng.bool(0.75) ? liveIdx : rng.int(harness.reads.length);
          const [r] = harness.reads.splice(idx, 1);
          const meta = opGen.get(r!)!;
          const isCur = isOpen && meta.gen === scopeGen && meta.owner === harness.currentOwner;
          if (r!.aborted) {
            if (!isCur) hits.staleReadDropped += 1;
            continue;
          }
          const tagStr = `S${seed}T${step}`;
          r!.resolve(makeChangelog(tagStr));
          await flush();
          if (!isCur) {
            expect(dialog()?.textContent ?? "").not.toContain(`Highlight ${tagStr}`);
            hits.staleReadDropped += 1;
          }
        } else if (harness.writes.length > 0) {
          const [w] = harness.writes.splice(rng.int(harness.writes.length), 1);
          const meta = opGen.get(w!)!;
          const isCur = isOpen && meta.gen === scopeGen && meta.owner === harness.currentOwner;
          const toastsBefore = harness.toasts.length;
          const fail = rng.bool(0.3);
          if (fail) w!.reject(new Error("write failed"));
          else w!.resolve(true);
          await flush();

          if (!isCur) {
            expect(harness.toasts.length).toBe(toastsBefore);
            hits.staleWriteDropped += 1;
          } else if (w!.kind === "auto") {
            expect(harness.toasts.length).toBe(toastsBefore + 1);
            hits.liveAutoToast += 1;
          } else if (fail) {
            expect(harness.toasts.length).toBe(toastsBefore + 1);
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.dupOptOutBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.dupToggleBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.liveAutoToast).toBeGreaterThanOrEqual(4);
    expect(hits.staleWriteDropped).toBeGreaterThanOrEqual(3);
    expect(hits.staleReadDropped).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.requestSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountDrop).toBeGreaterThanOrEqual(1);
  });
});
