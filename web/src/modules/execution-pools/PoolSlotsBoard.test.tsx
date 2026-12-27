// @vitest-environment jsdom
import { act, type ComponentType } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { POOL_SLOTS_FOLD_KEY, PoolSlotsBoard, SlotRow, usePoolSlots } from "./PoolSlotsBoard";
import {
  registerPoolBindingSlot,
  registerPoolPanel,
  registerPoolSlotGroup,
  resetPoolSlotsForTest,
  type PoolBindingContext,
  type PoolPanelProps,
} from "./pool-slots";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetPoolSlotsForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetPoolSlotsForTest();
});

function Harness({ ctx }: { ctx: PoolBindingContext }) {
  const slots = usePoolSlots(ctx);
  return (
    <PoolSlotsBoard
      slots={slots}
      ctx={ctx}
      pools={[{ id: "p1", name: "Pool 1", kind: "node" }]}
      renderBinding={(slot) => (
        <SlotRow key={slot.id} slotId={slot.id} label={slot.labelKey} hint={slot.hintKey}>
          <span>{slot.read(ctx) || "unset"}</span>
        </SlotRow>
      )}
    />
  );
}

describe("PoolSlotsBoard", () => {
  it("opens groups by default, persists folding in localStorage, and lazily loads panels on expand", async () => {
    const loadPanel = vi.fn(async () => () => <div data-testid="lazy-panel-body">Loaded panel</div>);
    registerPoolSlotGroup({ id: "core", labelKey: "Core", order: 10, defaultOpen: true });
    registerPoolBindingSlot({
      id: "chat",
      group: "core",
      labelKey: "Main chat",
      hintKey: "Everyday chat",
      requiredKind: "node",
      purposeIds: [],
      read: () => "p1",
      write: async () => undefined,
    });
    registerPoolPanel({
      id: "projects",
      group: "core",
      titleKey: "Projects",
      hintKey: "Per-project pool",
      references: async () => [{ poolId: "p1", label: "Demo" }],
      load: loadPanel,
    });

    await act(async () => {
      root.render(<Harness ctx={{ purposes: [] }} />);
    });
    await flush();

    // Group starts open, panel starts folded and unloaded.
    expect(host.querySelector('[data-pool-slot="chat"]')).toBeTruthy();
    expect(loadPanel).not.toHaveBeenCalled();

    // Expanding the panel lazily loads and renders it.
    const panelBtn = host.querySelector<HTMLButtonElement>('[data-testid="pool-panel-toggle-projects"]')!;
    await act(async () => {
      panelBtn.click();
    });
    await flush();
    expect(loadPanel).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[data-testid="lazy-panel-body"]')?.textContent).toBe("Loaded panel");

    // Folding the group hides its body and persists to localStorage.
    const groupBtn = host.querySelector<HTMLButtonElement>('[data-testid="pool-slot-group-toggle-core"]')!;
    await act(async () => {
      groupBtn.click();
    });
    await flush();
    expect(host.querySelector('[data-pool-slot="chat"]')).toBeNull();
    expect(JSON.parse(localStorage.getItem(POOL_SLOTS_FOLD_KEY) || "{}")).toMatchObject({
      "group:core": false,
      "panel:projects": true,
    });
  });

  it("ignores stale out-of-order reloadRefs results when a newer panel list loads first", async () => {
    let resolveFirst!: (refs: { poolId: string; label: string }[]) => void;
    let resolveSecond!: (refs: { poolId: string; label: string }[]) => void;
    let calls = 0;
    let observed!: ReturnType<typeof usePoolSlots>;
    function ObservingHarness({ ctx }: { ctx: PoolBindingContext }) {
      const slots = usePoolSlots(ctx);
      observed = slots;
      return (
        <PoolSlotsBoard
          slots={slots}
          ctx={ctx}
          pools={[{ id: "p1", name: "Pool 1", kind: "node" }]}
          renderBinding={() => null}
        />
      );
    }
    registerPoolSlotGroup({ id: "core", labelKey: "Core", order: 10, defaultOpen: true });
    registerPoolPanel({
      id: "projects",
      group: "core",
      titleKey: "Projects",
      hintKey: "Per-project pool",
      references: () =>
        new Promise((resolve) => {
          calls += 1;
          if (calls === 1) resolveFirst = resolve;
          else resolveSecond = resolve;
        }),
      load: async () => () => null,
    });

    await act(async () => {
      root.render(<ObservingHarness ctx={{ purposes: [] }} />);
    });
    await flush();

    // Register a second lazy panel while the first reloadRefs() is still in flight.
    await act(async () => {
      registerPoolPanel({
        id: "routines",
        group: "core",
        titleKey: "Routines",
        hintKey: "Per-routine pool",
        references: async () => [{ poolId: "p1", label: "Morning" }],
        load: async () => () => null,
      });
    });
    await flush();

    // Newer reload settles first with both panels' refs.
    await act(async () => {
      resolveSecond([
        { poolId: "p1", label: "New A" },
        { poolId: "p1", label: "New B" },
      ]);
    });
    await flush();
    expect(observed.panelRefs).toEqual({
      projects: [
        { poolId: "p1", label: "New A" },
        { poolId: "p1", label: "New B" },
      ],
      routines: [{ poolId: "p1", label: "Morning" }],
    });
    expect(host.querySelector('[data-testid="pool-panel-summary-routines"]')).toBeTruthy();

    // Older in-flight reload settles afterwards and must NOT overwrite newer refs or drop `routines`.
    await act(async () => {
      resolveFirst([{ poolId: "p1", label: "Stale" }]);
    });
    await flush();
    expect(observed.panelRefs).toEqual({
      projects: [
        { poolId: "p1", label: "New A" },
        { poolId: "p1", label: "New B" },
      ],
      routines: [{ poolId: "p1", label: "Morning" }],
    });
    expect(host.querySelector('[data-testid="pool-panel-summary-routines"]')).toBeTruthy();
  });

  it("clears the error state and shows loading while retrying a failed lazy panel on re-expand", async () => {
    let resolveRetry!: (c: ComponentType<PoolPanelProps>) => void;
    let attempt = 0;
    const loadPanel = vi.fn(() => {
      attempt += 1;
      if (attempt === 1) return Promise.reject(new Error("offline"));
      return new Promise<ComponentType<PoolPanelProps>>((resolve) => {
        resolveRetry = resolve;
      });
    });
    registerPoolSlotGroup({ id: "core", labelKey: "Core", order: 10, defaultOpen: true });
    registerPoolPanel({
      id: "projects",
      group: "core",
      titleKey: "Projects",
      hintKey: "Per-project pool",
      load: loadPanel,
    });

    await act(async () => {
      root.render(<Harness ctx={{ purposes: [] }} />);
    });
    await flush();

    const panelBtn = host.querySelector<HTMLButtonElement>('[data-testid="pool-panel-toggle-projects"]')!;
    // First expand fails and shows error.
    await act(async () => panelBtn.click());
    await flush();
    expect(host.querySelector('[data-pool-panel="projects"] .text-red')).toBeTruthy();

    // Collapse and re-expand: must clear the error and show loading while retry is pending.
    await act(async () => panelBtn.click());
    await flush();
    await act(async () => panelBtn.click());
    await flush();
    expect(loadPanel).toHaveBeenCalledTimes(2);
    expect(host.querySelector('[data-pool-panel="projects"] .text-red')).toBeNull();

    // Retry resolves and renders the panel.
    await act(async () => {
      resolveRetry(() => <div data-testid="retried-panel">Recovered</div>);
    });
    await flush();
    expect(host.querySelector('[data-testid="retried-panel"]')?.textContent).toBe("Recovered");
  });
});
