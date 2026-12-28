// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  conversations: [
    { machine_id: "m1", session_id: "conv-a", title: "Assistant Alpha" },
    { machine_id: "m1", session_id: "conv-b", title: "Assistant Beta" },
    { machine_id: "m1", session_id: "conv-c", title: "Assistant Gamma" },
  ],
  createCollabGroup: vi.fn(),
}));

vi.mock("../../lib/store", () => ({
  useStore: <T,>(select: (s: {
    assistant: { conversations: typeof mocks.conversations };
    sessions: Record<string, never[]>;
    sessionSummaries: never[];
  }) => T) => select({
    assistant: { conversations: mocks.conversations },
    sessions: {},
    sessionSummaries: [],
  }),
}));

vi.mock("../../lib/agents", () => ({
  providerLabel: (p: string) => p,
  refreshAgentSessions: vi.fn(() => Promise.resolve()),
  useAgentList: () => ({ loaded: true, sessions: [], error: "" }),
}));

vi.mock("../palette/hub-agent-search", () => ({
  useHubAgentSearch: () => ({ finds: [], state: "idle", query: "" }),
}));

vi.mock("../palette/HubSearchStatus", () => ({
  HubSearchStatus: () => null,
  hubSettled: () => true,
}));

vi.mock("../../lib/collab", async (orig) => {
  const real = await orig<typeof import("../../lib/collab")>();
  return {
    ...real,
    createCollabGroup: (...args: unknown[]) => mocks.createCollabGroup(...args),
  };
});

import { initI18n, t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";
import { CollabGroupModal } from "./CollabGroupModal";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const setInput = (el: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

beforeEach(async () => {
  await initI18n("en");
  mocks.createCollabGroup.mockReset();
  vi.stubGlobal("matchMedia", (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

describe("CollabGroupModal fencing", () => {
  it("blocks duplicate synchronous Create clicks, syncs initialMemberKey, and suppresses stale onCreated/errors across close and unmount", async () => {
    const pending: Array<{
      name: string;
      resolve: (v: { group: { id: string } }) => void;
      reject: (e: unknown) => void;
    }> = [];
    mocks.createCollabGroup.mockImplementation((body: { name: string }) => new Promise((resolve, reject) => {
      pending.push({ name: body.name, resolve, reject });
    }));

    const onClose = vi.fn();
    const onCreated = vi.fn();

    await act(async () => root.render(
      <CollabGroupModal open initialMemberKey="persona:m1/conv-a" onClose={onClose} onCreated={onCreated} />,
    ));
    await flush();

    expect(document.querySelector('[data-collab-selected="persona:m1/conv-a"]')).not.toBeNull();
    const nameInput = document.querySelector<HTMLInputElement>(`input[placeholder="${t("messages.collab_group_name_placeholder")}"]`)!;
    await act(async () => setInput(nameInput, "Design Review"));

    const createBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("messages.collab_create"),
    )!;

    // 1. Same-tick double-click on Create must send ONLY ONE POST /collab/groups.
    act(() => {
      createBtn.click();
      createBtn.click();
    });
    expect(pending).toHaveLength(1);

    // 2. Switching initialMemberKey (e.g. closing & reopening for another member) while create is pending:
    //    must reset selection to conv-b and drop late conv-a settlement!
    await act(async () => root.render(
      <CollabGroupModal open initialMemberKey="persona:m1/conv-b" onClose={onClose} onCreated={onCreated} />,
    ));
    await flush();
    expect(document.querySelector('[data-collab-selected="persona:m1/conv-b"]')).not.toBeNull();
    expect(document.querySelector('[data-collab-selected="persona:m1/conv-a"]')).toBeNull();

    // Late resolution of first create must NOT invoke onCreated while viewing the new modal scope.
    pending[0]!.resolve({ group: { id: "grp-stale-1" } });
    await flush();
    expect(onCreated).not.toHaveBeenCalled();

    // 3. Start a second create, unmount before settlement, then resolve late: must NOT call onCreated!
    const nameInput2 = document.querySelector<HTMLInputElement>(`input[placeholder="${t("messages.collab_group_name_placeholder")}"]`)!;
    await act(async () => setInput(nameInput2, "Release Squad"));
    const createBtn2 = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("messages.collab_create"),
    )!;
    act(() => createBtn2.click());
    expect(pending).toHaveLength(2);

    act(() => root.unmount());
    pending[1]!.resolve({ group: { id: "grp-unmounted" } });
    await flush();
    expect(onCreated).not.toHaveBeenCalled();
  });

  it("enforces single-flight group creation and scope/unmount isolation across seeded interleavings", async () => {
    const memberKeys = ["persona:m1/conv-a", "persona:m1/conv-b", "persona:m1/conv-c"] as const;
    const hits = {
      duplicateCreateBlocked: 0,
      staleCreateDropped: 0,
      createSucceeded: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6421);

      interface PendingCreate {
        name: string;
        epoch: number;
        resolve: (v: { group: { id: string } }) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingCreate[] = [];
      let mounted = true;
      let open = true;
      let memberKey: string = memberKeys[0];
      let prevMemberKey = "";
      let epoch = 1;
      const createdIds: Array<{ epoch: number; id: string }> = [];

      mocks.createCollabGroup.mockImplementation((body: { name: string }) => new Promise((resolve, reject) => {
        pending.push({ name: body.name, epoch, resolve, reject });
      }));

      const renderModal = () => {
        const activeEpoch = epoch;
        act(() => root.render(
          <CollabGroupModal
            open={open}
            initialMemberKey={memberKey}
            onClose={() => {}}
            onCreated={(id) => createdIds.push({ epoch: activeEpoch, id })}
          />,
        ));
      };

      renderModal();
      await flush();

      for (let step = 0; step < 24; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.75)) {
            const [req] = pending.splice(rng.int(pending.length), 1);
            const before = createdIds.length;
            if (rng.bool(0.4)) req!.reject(new Error("unmounted-err"));
            else req!.resolve({ group: { id: `grp-${req!.name}` } });
            await flush();
            expect(createdIds.length).toBe(before);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            open = true;
            epoch += 1;
            renderModal();
            await flush();
          }
          continue;
        }

        if (roll < 22) {
          // Switch initialMemberKey or toggle open (including ABA).
          if (open && rng.bool(0.3)) {
            open = false;
          } else {
            const others = memberKeys.filter((k) => k !== memberKey);
            const next = prevMemberKey && prevMemberKey !== memberKey && rng.bool(0.45)
              ? prevMemberKey
              : rng.pick(others);
            if (next === prevMemberKey) hits.abaSwitch += 1;
            prevMemberKey = memberKey;
            memberKey = next;
            open = true;
          }
          epoch += 1;
          renderModal();
          await flush();
        } else if (roll < 28) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          epoch += 1;
        } else if (roll < 60 && open) {
          const nameInput = document.querySelector<HTMLInputElement>(`input[placeholder="${t("messages.collab_group_name_placeholder")}"]`);
          if (nameInput && !nameInput.closest("fieldset")?.disabled) {
            await act(async () => setInput(nameInput, `Grp-${seed}-${step}`));
            const createBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
              (b) => b.textContent?.trim() === t("messages.collab_create"),
            );
            if (createBtn && !createBtn.disabled) {
              const before = pending.length;
              act(() => {
                createBtn.click();
                createBtn.click();
              });
              expect(pending.length - before).toBeLessThanOrEqual(1);
              if (pending.length - before === 1) hits.duplicateCreateBlocked += 1;
              await flush();
            }
          }
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => !open || p.epoch !== epoch);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(pending.length);
          const [req] = pending.splice(idx, 1);
          const isStale = !open || req!.epoch !== epoch;
          const fail = rng.bool(0.35);
          const before = createdIds.length;
          if (fail) req!.reject(new Error(`err-${req!.name}`));
          else req!.resolve({ group: { id: `grp-${req!.name}` } });
          await flush();

          if (isStale) {
            expect(createdIds.length).toBe(before);
            hits.staleCreateDropped += 1;
          } else if (!fail) {
            expect(createdIds.length).toBe(before + 1);
            hits.createSucceeded += 1;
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

    expect(hits.duplicateCreateBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.staleCreateDropped).toBeGreaterThanOrEqual(3);
    expect(hits.createSucceeded).toBeGreaterThanOrEqual(3);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
