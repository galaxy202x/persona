// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { chooseManager, resetManagerChoice } from "../../../lib/manager-choice";
import type { PrivatePlacementPatchResult, PublicPlacementPatchResult, PublicPlacements } from "../../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementScope,
} from "../../../lib/ui-placements-wire";
import { COMPOSER_SAVED_PROMPTS_REGION, savedPromptPlacementID } from "../../chat/composer-saved-prompt-placements";
import {
  captureLayoutHistoryPayload,
  fingerprintLayoutPayload,
  layoutHistoryStore,
  type LayoutHistoryEntry,
} from "../interface-layout-history";
import type { WorkbenchLayout } from "./useWorkbenchLayout";
import type { WorkbenchPersistence } from "./useWorkbenchPersistence";
import { useWorkbenchRestore } from "./useWorkbenchRestore";

vi.mock("../interface-layout-history", async (importOriginal) => {
  const history = await importOriginal<typeof import("../interface-layout-history")>();
  return { ...history, layoutHistoryStore: history.createLayoutHistoryStore({ storage: null, managerId: () => "owner" }) };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const region = uIPlacementRegionID("core/conversation.header");
const tasks = uIPlacementID("core/conversation.tasks");
const promptA = savedPromptPlacementID("a");
const regular = uIPlacementScope("web:regular");
const compact = uIPlacementScope("web:compact");

function makePublicSnapshot(visibility: "pinned" | "hidden" = "hidden"): PublicPlacements {
  const baseline: UIPlacementBucket = {
    region_id: region,
    scope: uIPlacementScope("global"),
    entries: [{ id: tasks, binding: { hosts: ["web"] }, visibility: "pinned" }],
  };
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("pub-1"),
      baseline: [baseline],
      overrides: visibility === "hidden"
        ? [{ region_id: region, scope: regular, entries: [{ id: tasks, visibility: "hidden" }] }]
        : [],
    },
    recommendation: { digest: "catalog", baseline: [baseline] },
  };
}

function makePrivateSnapshot(visibility: "more" | "hidden" = "hidden"): PublicPlacements {
  const baseline: UIPlacementBucket = {
    region_id: COMPOSER_SAVED_PROMPTS_REGION,
    scope: uIPlacementScope("global"),
    entries: [{ id: promptA, binding: { hosts: ["web"] }, visibility: "more" }],
  };
  return {
    layout: {
      owner: { kind: "assistant_private", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("priv-1"),
      baseline: [baseline],
      overrides: visibility === "hidden"
        ? [{ region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: regular, entries: [{ id: promptA, visibility: "hidden" }] }]
        : [],
    },
    recommendation: { digest: "catalog", baseline: [baseline] },
  };
}

type RestoreHandle = ReturnType<typeof useWorkbenchRestore>;

interface HarnessProps {
  effectiveScope: UIPlacementScope;
  shownManagerId?: string;
  publicSnapshot: PublicPlacements;
  privateSnapshot: PublicPlacements;
  runPlacementPatch: WorkbenchPersistence["runPlacementPatch"];
  runPrivatePlacementPatch: WorkbenchPersistence["runPrivatePlacementPatch"];
  closeMenu: (menu: "locate" | "scope" | "tools" | "copy" | "history") => void;
}

let latest: RestoreHandle;
let host: HTMLDivElement;
let root: Root;

function Harness({
  effectiveScope,
  shownManagerId = "owner",
  publicSnapshot,
  privateSnapshot,
  runPlacementPatch,
  runPrivatePlacementPatch,
  closeMenu,
}: HarnessProps) {
  const currentPayload = captureLayoutHistoryPayload({
    publicSnapshot,
    privateSnapshot,
    scope: effectiveScope,
    managerId: shownManagerId,
    sidebarPrefs: { order: [], shown: [], hidden: [] },
    overviewPrefs: [],
  });
  const layout = {
    snapshot: publicSnapshot,
    privateSnapshot,
    shownManagerId,
    assistantName: "Owner",
    effectiveScope,
    publicWritable: true,
    privateWritable: true,
    readOnlyReason: undefined,
    privateReadOnlyReason: undefined,
  } as unknown as WorkbenchLayout;
  const persistence = {
    currentPayload,
    currentPayloadFingerprint: fingerprintLayoutPayload(currentPayload),
    runPlacementPatch,
    runPrivatePlacementPatch,
  } as unknown as WorkbenchPersistence;
  latest = useWorkbenchRestore(layout, persistence, { closeMenu } as Parameters<typeof useWorkbenchRestore>[2]);
  return null;
}

function makeTargetEntry(scope: UIPlacementScope): LayoutHistoryEntry {
  const targetPayload = captureLayoutHistoryPayload({
    publicSnapshot: makePublicSnapshot("pinned"),
    privateSnapshot: makePrivateSnapshot("more"),
    scope,
    managerId: "owner",
    sidebarPrefs: { order: [], shown: [], hidden: [] },
    overviewPrefs: [],
  });
  layoutHistoryStore.captureBeforeAction(scope, targetPayload, "before_restore");
  return layoutHistoryStore.getEntries(scope)[0]!;
}

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(async () => {
  await initI18n("en");
  chooseManager("owner");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  layoutHistoryStore.clearScope(regular);
  layoutHistoryStore.clearScope(compact);
  resetManagerChoice();
  vi.restoreAllMocks();
});

describe("useWorkbenchRestore", () => {
  it("ignores overlapping rollback triggers fired before React re-renders", async () => {
    let resolvePublic!: (result: PublicPlacementPatchResult) => void;
    const runPlacementPatch = vi.fn(
      () => new Promise<PublicPlacementPatchResult>((resolve) => { resolvePublic = resolve; }),
    );
    const runPrivatePlacementPatch = vi.fn(
      async (): Promise<PrivatePlacementPatchResult> => ({ status: "saved", revision: uIPlacementRevision("priv-2") }),
    );
    const closeMenu = vi.fn();

    await act(async () => {
      root.render(
        <Harness
          effectiveScope={regular}
          publicSnapshot={makePublicSnapshot("hidden")}
          privateSnapshot={makePrivateSnapshot("hidden")}
          runPlacementPatch={runPlacementPatch}
          runPrivatePlacementPatch={runPrivatePlacementPatch}
          closeMenu={closeMenu}
        />,
      );
    });

    const target = makeTargetEntry(regular);
    let firstRun!: Promise<void>;
    let secondRun!: Promise<void>;
    act(() => {
      // Simulate a rapid double-click before restoringHistoryId re-renders and disables buttons.
      firstRun = latest.handleRollbackSnapshot(target, ["public"]);
      secondRun = latest.handleRollbackSnapshot(target, ["public"]);
    });

    expect(runPlacementPatch).toHaveBeenCalledTimes(1);
    expect(layoutHistoryStore.getEntries(regular).filter((e) => e.reason === "before_rollback")).toHaveLength(1);

    await act(async () => {
      resolvePublic({ status: "saved", revision: uIPlacementRevision("pub-2") });
      await Promise.all([firstRun, secondRun]);
    });
    await flush();

    expect(runPlacementPatch).toHaveBeenCalledTimes(1);
    expect(latest.restoringHistoryId).toBeNull();
  });

  it("stops remaining rollback sources and drops stale reports after switching scope mid-flight", async () => {
    let resolvePublic!: (result: PublicPlacementPatchResult) => void;
    const runPlacementPatch = vi.fn(
      () => new Promise<PublicPlacementPatchResult>((resolve) => { resolvePublic = resolve; }),
    );
    const runPrivatePlacementPatch = vi.fn(
      async (): Promise<PrivatePlacementPatchResult> => ({ status: "saved", revision: uIPlacementRevision("priv-2") }),
    );
    const closeMenu = vi.fn();
    const publicSnap = makePublicSnapshot("hidden");
    const privateSnap = makePrivateSnapshot("hidden");

    await act(async () => {
      root.render(
        <Harness
          effectiveScope={regular}
          publicSnapshot={publicSnap}
          privateSnapshot={privateSnap}
          runPlacementPatch={runPlacementPatch}
          runPrivatePlacementPatch={runPrivatePlacementPatch}
          closeMenu={closeMenu}
        />,
      );
    });

    const target = makeTargetEntry(regular);
    let runPromise!: Promise<void>;
    act(() => {
      runPromise = latest.handleRollbackSnapshot(target, ["public", "private"]);
    });
    expect(runPlacementPatch).toHaveBeenCalledTimes(1);
    expect(runPrivatePlacementPatch).not.toHaveBeenCalled();

    // User switches editing scope while public rollback PATCH is still in flight.
    await act(async () => {
      root.render(
        <Harness
          effectiveScope={compact}
          publicSnapshot={publicSnap}
          privateSnapshot={privateSnap}
          runPlacementPatch={runPlacementPatch}
          runPrivatePlacementPatch={runPrivatePlacementPatch}
          closeMenu={closeMenu}
        />,
      );
    });
    await flush();

    // Even when the abandoned scope's public PATCH fails, private rollback must not start and no stale report may appear on compact.
    await act(async () => {
      resolvePublic({ status: "read_only", reason: "owner_unavailable" });
      await runPromise;
    });
    await flush();

    expect(runPrivatePlacementPatch).not.toHaveBeenCalled();
    expect(latest.rollbackReport).toBeNull();
    expect(closeMenu).not.toHaveBeenCalled();
    expect(latest.restoringHistoryId).toBeNull();
  });

  it("ignores stale single-source retry results after switching scope mid-flight", async () => {
    let resolveRetry!: (result: PublicPlacementPatchResult) => void;
    const runPlacementPatch = vi.fn<WorkbenchPersistence["runPlacementPatch"]>()
      .mockResolvedValueOnce({ status: "read_only", reason: "owner_unavailable" })
      .mockImplementationOnce(() => new Promise<PublicPlacementPatchResult>((resolve) => { resolveRetry = resolve; }));
    const runPrivatePlacementPatch = vi.fn(
      async (): Promise<PrivatePlacementPatchResult> => ({ status: "saved", revision: uIPlacementRevision("priv-2") }),
    );
    const closeMenu = vi.fn();
    const publicSnap = makePublicSnapshot("hidden");
    const privateSnap = makePrivateSnapshot("hidden");

    await act(async () => {
      root.render(
        <Harness
          effectiveScope={regular}
          publicSnapshot={publicSnap}
          privateSnapshot={privateSnap}
          runPlacementPatch={runPlacementPatch}
          runPrivatePlacementPatch={runPrivatePlacementPatch}
          closeMenu={closeMenu}
        />,
      );
    });

    const target = makeTargetEntry(regular);
    await act(async () => {
      await latest.handleRollbackSnapshot(target, ["public"]);
    });
    expect(latest.rollbackReport?.outcomes.public).toBe("failed");

    let retryPromise!: Promise<void>;
    act(() => {
      retryPromise = latest.handleRetryRollbackSource("public");
    });
    expect(runPlacementPatch).toHaveBeenCalledTimes(2);

    // Switch scope while retry is in flight; reset effect clears rollbackReport.
    await act(async () => {
      root.render(
        <Harness
          effectiveScope={compact}
          publicSnapshot={publicSnap}
          privateSnapshot={privateSnap}
          runPlacementPatch={runPlacementPatch}
          runPrivatePlacementPatch={runPrivatePlacementPatch}
          closeMenu={closeMenu}
        />,
      );
    });
    await flush();
    expect(latest.rollbackReport).toBeNull();

    // Abandoned retry fails later: must not resurrect the old scope's rollbackReport on compact.
    await act(async () => {
      resolveRetry({ status: "read_only", reason: "owner_unavailable" });
      await retryPromise;
    });
    await flush();

    expect(latest.rollbackReport).toBeNull();
    expect(latest.retryingSource).toBeNull();
  });
});
