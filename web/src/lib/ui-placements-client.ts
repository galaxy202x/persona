import { useSyncExternalStore } from "react";
import { ApiError, READ_TIMEOUT_MS, api, credentialOwner, subscribeCredentialOwner } from "./api";
import { whenFirstMessages } from "./first-screen-gate";
import { onDefaultManager, onManagerChoice, shownManager } from "./manager-choice";
import { currentRoster, managerOf, onRoster } from "./managers";
import { getState, onHubEvent, onUIPlacementMessage, subscribe } from "./store";
import type { UIPlacementEdit } from "./ui-placements-edits";
import { privatePlacementOwner, publicPlacementOwner, publicPlacementSource } from "./ui-placements-legacy-compat";
import { webUIPlacementScope, type UIPlacementFormFactor } from "./ui-placements-projection";
import {
  uIPlacementManagerID, uIPlacementScope, type UIPlacementBucket, type UIPlacementLayout, type UIPlacementOp, type UIPlacementOwnerRef,
  type UIPlacementPatch, type UIPlacementPresetID, type UIPlacementProtectedUndo,
  type UIPlacementReceipt, type UIPlacementRecommendation, type UIPlacementResolvedBucket, type UIPlacementRevision, type UIPlacementScope,
  type UIPlacementTimelineBucket,
} from "./ui-placements-wire";

export type PublicPlacements = {
  layout: UIPlacementLayout;
  recommendation: UIPlacementRecommendation;
  effective?: UIPlacementBucket[];
  /** Server-resolved host regions, present only after ?view=ui_placements_entry_presentation_v1&resolved=web. */
  resolved?: UIPlacementResolvedBucket[];
  /** Already-resolved timeline scopes, present only after ?timeline=1 and a supporting owner. */
  effective_timeline?: UIPlacementTimelineBucket[];
  protected_undo?: UIPlacementProtectedUndo;
};
export type PrivatePlacements = PublicPlacements;

export type PublicPlacementCapabilities = {
  readonly planV1: boolean;
  readonly timelineV2: boolean;
};

export type PublicPlacementReadOnlyReason = "not_ready" | "unsupported" | "owner_unavailable" | "owner_changed";
export type PrivatePlacementReadOnlyReason = PublicPlacementReadOnlyReason;
type ReadOnly = PublicPlacementReadOnlyReason;
type Conflict =
  | "conflict"
  | "revision_conflict"
  | "recommendation_conflict"
  | "plan_conflict"
  | "anchor_unavailable"
  | "payload_too_large"
  | "outcome_unknown";

export type PublicPlacementPatchResult =
  | { status: "saved"; revision: UIPlacementRevision }
  | { status: "read_only"; reason: ReadOnly }
  | { status: "conflict"; reason: Conflict; latest?: PublicPlacements; refreshError?: unknown };
export type PrivatePlacementPatchResult = PublicPlacementPatchResult;

type Connection = {
  owner: UIPlacementOwnerRef;
  view: string;
  readView: string;
  credential: string;
  generation: number;
  lifetime: AbortController;
  observation: number;
};

export const PUBLIC_PATH = "/navigation/placements";
const RESOLVED_V1_FEATURE = "ui_placements_resolved_v1";
const ENTRY_PRESENTATION_VIEW_PREFIX = "?view=ui_placements_entry_presentation_v1";
const loadEdits = () => import("./ui-placements-edits");

export function ownerKey(owner: UIPlacementOwnerRef): string {
  return JSON.stringify([owner.kind, owner.hub_scope, owner.manager_id]);
}

function readOnlyFromError(error: unknown): ReadOnly | undefined {
  if (!(error instanceof ApiError)) return undefined;
  if (error.status === 503) return "owner_unavailable";
  if (error.status === 404) return error.code === "no_manager" ? "owner_unavailable" : "unsupported";
  return undefined;
}

function blocked(reason: ReadOnly): PublicPlacementPatchResult {
  return { status: "read_only", reason };
}

function conflict(reason: Conflict): PublicPlacementPatchResult {
  return { status: "conflict", reason };
}

function previewConflict(
  base: PublicPlacements, current: PublicPlacements, operations: readonly UIPlacementOp[], presetId?: UIPlacementPresetID,
): PublicPlacementPatchResult | undefined {
  const revMismatch = base.layout.revision !== current.layout.revision;
  const digMismatch = base.recommendation.digest !== current.recommendation.digest;
  if (presetId && (revMismatch || digMismatch)) return conflict(revMismatch ? "revision_conflict" : "recommendation_conflict");
  for (const op of operations) {
    if (!("revision" in op)) continue;
    if (op.op === "apply_plan") {
      if (op.revision !== base.layout.revision || revMismatch) return conflict("plan_conflict");
      continue;
    }
    if (op.revision !== base.layout.revision || revMismatch) return conflict("revision_conflict");
    if ("recommendation_digest" in op && (op.recommendation_digest !== base.recommendation.digest || digMismatch)) {
      return conflict("recommendation_conflict");
    }
  }
}

interface PlacementStoreConfig {
  label: string;
  parseOwner: (value: unknown) => UIPlacementOwnerRef | undefined;
  pathFor: (owner: UIPlacementOwnerRef) => string;
  isContextCurrent?: (connection: Connection) => boolean;
}

function createPlacementStore(config: PlacementStoreConfig) {
  const cache = new Map<string, PublicPlacements>();
  const listeners = new Set<() => void>();
  let snapshot: PublicPlacements | undefined;
  let live: Connection | undefined;
  let pending: AbortController | undefined;
  let readOnly: ReadOnly | undefined = "not_ready";
  let observation = 0;

  const notify = () => { listeners.forEach((listener) => listener()); };

  function setReadOnly(reason: ReadOnly | undefined, silent = false) {
    if (readOnly === reason) return false;
    readOnly = reason;
    if (!silent) notify();
    return true;
  }

  function publish(next: PublicPlacements | undefined, forceNotify = false) {
    if (snapshot === next) {
      if (forceNotify) notify();
      return;
    }
    snapshot = next;
    notify();
  }

  function retire(reason: ReadOnly = "not_ready", silent = false) {
    pending?.abort();
    pending = undefined;
    live?.lifetime.abort();
    live = undefined;
    return setReadOnly(reason, silent);
  }

  function isCurrent(connection: Connection) {
    return connection.credential === credentialOwner()
      && live === connection
      && (config.isContextCurrent?.(connection) ?? true);
  }

  function boundLayout(layout: UIPlacementLayout | undefined, key: string) {
    const source = config.parseOwner(layout?.owner);
    return layout && source && ownerKey(source) === key && typeof layout.revision === "string" && layout.revision !== ""
      && Array.isArray(layout.baseline) && Array.isArray(layout.overrides);
  }

  async function read(connection: Connection, signal = connection.lifetime.signal) {
    const key = ownerKey(connection.owner);
    const current = () => !signal.aborted && isCurrent(connection);
    const started = ++observation;
    try {
      const answer = await api<PublicPlacements>(config.pathFor(connection.owner) + connection.readView, {
        signal, priority: "low", skipManagerSelection: true, isAuthContextCurrent: current,
      });
      if (!current()) return;
      const entryView = connection.view.startsWith("?view=");
      const resolvedView = connection.readView !== connection.view;
      if (!boundLayout(answer.layout, key) || !Array.isArray(answer.recommendation?.baseline)
        || (entryView && !Array.isArray(answer.effective))
        || (resolvedView && answer.resolved !== undefined && !Array.isArray(answer.resolved))
        || typeof answer.recommendation.digest !== "string" || answer.recommendation.digest === "") {
        throw new Error(`Invalid ${config.label} UI placements response`);
      }
      if (started < connection.observation) return snapshot;
      const undo = answer.protected_undo;
      const next: PublicPlacements = {
        layout: answer.layout,
        recommendation: answer.recommendation,
        effective: entryView ? answer.effective : undefined,
        ...(resolvedView && Array.isArray(answer.resolved) ? { resolved: answer.resolved } : {}),
        effective_timeline: answer.effective_timeline,
        ...(undo?.revision === answer.layout.revision
          ? {
              protected_undo: {
                revision: undo.revision,
                ...(Array.isArray(undo.scopes) ? { scopes: undo.scopes } : {}),
                ...(typeof undo.preset_id === "string" && undo.preset_id !== "" ? { preset_id: undo.preset_id } : {}),
              },
            }
          : {}),
      };
      connection.observation = started;
      const statusChanged = setReadOnly(undefined, true);
      cache.set(key + connection.readView, next);
      publish(next, statusChanged);
      return next;
    } catch (error) {
      const reason = readOnlyFromError(error);
      if (current() && started >= connection.observation && reason) {
        connection.observation = started;
        setReadOnly(reason);
      }
      throw error;
    }
  }

  function refresh(connection: Connection) {
    pending?.abort();
    const controller = new AbortController();
    pending = controller;
    whenFirstMessages(() => {
      // The published same-owner cache or bundled layout remains usable on a failed background read.
      if (!controller.signal.aborted) void read(connection, controller.signal).catch(() => {});
    });
  }

  async function sendPatch(connection: Connection, patch: UIPlacementPatch): Promise<PublicPlacementPatchResult> {
    if (!isCurrent(connection)) return blocked("owner_changed");
    if (readOnly) return blocked(readOnly);
    try {
      const receipt = await api<UIPlacementReceipt>(config.pathFor(connection.owner) + connection.view, {
        method: "PATCH", json: patch, skipManagerSelection: true, signal: connection.lifetime.signal, timeout: READ_TIMEOUT_MS,
        isAuthContextCurrent: () => isCurrent(connection),
      });
      if (!isCurrent(connection)) return blocked("owner_changed");
      const isSingletonApplyPlan =
        patch.operations.length === 1 && patch.operations[0]?.op === "apply_plan";
      if (
        !boundLayout(receipt.layout, ownerKey(connection.owner)) ||
        (!isSingletonApplyPlan && receipt.layout.revision === patch.revision)
      ) {
        return conflict("outcome_unknown");
      }
      // Acknowledgements can arrive out of order. Only GET publishes the canonical state used by the editor.
      refresh(connection);
      return { status: "saved", revision: receipt.layout.revision };
    } catch (error) {
      if (!isCurrent(connection)) return blocked("owner_changed");
      if (error instanceof ApiError && (error.status === 403 || error.code === "owner_mismatch")) {
        return blocked("owner_changed");
      }
      const ro = readOnlyFromError(error);
      if (ro) {
        connection.observation = ++observation;
        setReadOnly(ro);
        return blocked(ro);
      }
      const { patchConflict } = await loadEdits();
      const reason = patchConflict(error);
      if (reason) return conflict(reason);
      throw error;
    }
  }

  async function patch({ base, formFactor, operations, scope, presetId }: {
    base: PublicPlacements | undefined;
    formFactor: UIPlacementFormFactor;
    operations: readonly UIPlacementEdit[];
    scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
    presetId?: UIPlacementPresetID;
  }): Promise<PublicPlacementPatchResult> {
    if (presetId && operations.some((op) => op.op === "undo_grouped_adoption")) {
      throw new Error("preset_id must not be set on undo_grouped_adoption");
    }
    const connection = live;
    if (readOnly || !connection || !base || !snapshot) return blocked(readOnly ?? "not_ready");
    const baseOwner = config.parseOwner(base.layout.owner);
    if (!isCurrent(connection) || !baseOwner || ownerKey(baseOwner) !== ownerKey(connection.owner)) return blocked("owner_changed");
    if (Boolean(base.effective) !== connection.view.startsWith("?view=")) return blocked("owner_changed");

    const target = scope === undefined ? webUIPlacementScope(formFactor) : uIPlacementScope(scope);
    const scoped: UIPlacementOp[] = operations.map((edit) =>
      "confirmed" in edit
        ? { ...edit, confirmed: edit.confirmed.map((row) => ({ ...row, target: { ...row.target, scope: row.target.scope ?? target } })) }
        : "target" in edit
          ? { ...edit, target: { ...edit.target, scope: edit.target.scope ?? target } }
          : "revision" in edit
            ? edit
            : { ...edit, scope: edit.scope ?? target },
    );
    const req: UIPlacementPatch = {
      owner: connection.owner,
      revision: base.layout.revision,
      operations: scoped,
      ...(presetId ? { preset_id: presetId } : {}),
    };
    const result = previewConflict(base, snapshot, scoped, presetId) ?? await sendPatch(connection, req);
    if (result.status !== "conflict") return result;
    const { resolveConflict } = await loadEdits();
    return resolveConflict(
      result, base, scoped, presetId,
      () => isCurrent(connection), () => readOnly, () => read(connection), readOnlyFromError,
      (revision) => sendPatch(connection, { ...req, revision }),
    );
  }

  function activate(owner: UIPlacementOwnerRef | undefined, readable: boolean, reason: ReadOnly, generation: number, view = "", readView = view) {
    const statusChanged = retire(reason, true);
    if (owner && readable) {
      live = { owner, view, readView, credential: credentialOwner(), generation, lifetime: new AbortController(), observation: 0 };
      refresh(live);
    }
    // An owner that left names no view: keep showing what it last said, read-only.
    const shown = config.parseOwner(snapshot?.layout.owner);
    const kept = owner && !readable && shown && ownerKey(shown) === ownerKey(owner) ? snapshot : undefined;
    publish(owner && (cache.get(ownerKey(owner) + readView) ?? kept), statusChanged);
  }

  function invalidate(rawOwner: unknown) {
    const owner = config.parseOwner(rawOwner);
    if (live && owner && ownerKey(live.owner) === ownerKey(owner)) refresh(live);
  }

  function clearForCredential() {
    const statusChanged = retire("not_ready", true);
    cache.clear();
    publish(undefined, statusChanged);
  }

  return {
    get snapshot() { return snapshot; },
    get readOnly() { return readOnly; },
    get live() { return live; },
    listeners,
    cached: (owner: UIPlacementOwnerRef) => cache.get(ownerKey(owner)),
    activate,
    invalidate,
    refresh,
    retire,
    publish,
    clearForCredential,
    patch,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}

export const publicStore = createPlacementStore({
  label: "public",
  parseOwner: publicPlacementOwner,
  pathFor: () => PUBLIC_PATH,
});

const PLAN_V1_FEATURE = "ui_placements_plan_v1";
const TIMELINE_V2_FEATURE = "ui_placements_timeline_v2";

let hubConnected = false;
let hubScope: string | undefined;
let hubReadable = false;
let usageOwner: UIPlacementOwnerRef | undefined;
let usageSync: (() => void) | undefined;
let assistantGeneration = 0;
let lastManager = shownManager();
export let capabilities: PublicPlacementCapabilities = Object.freeze({ planV1: false, timelineV2: false });
export const capabilityListeners = new Set<() => void>();

function setCapabilities(planV1: boolean, timelineV2: boolean) {
  if (capabilities.planV1 === planV1 && capabilities.timelineV2 === timelineV2) return;
  capabilities = Object.freeze({ planV1, timelineV2 });
  capabilityListeners.forEach((listener) => listener());
}

export function publicPlacementsCapabilities(): PublicPlacementCapabilities {
  return capabilities;
}

export function publicUsageOwner() { return usageOwner; }
export function onUsageOwnerChange(fn: (() => void) | undefined) { usageSync = fn; }

const privateStore = createPlacementStore({
  label: "private",
  parseOwner: privatePlacementOwner,
  pathFor: (owner) => `/managers/${encodeURIComponent(owner.manager_id)}/navigation/placements`,
  isContextCurrent: (connection) =>
    connection.generation === assistantGeneration && connection.owner.manager_id === shownManager(),
});

function privateSourceFor(managerId: string): { owner?: UIPlacementOwnerRef; readable: boolean; reason: ReadOnly } {
  if (!hubConnected) return { readable: false, reason: "not_ready" };
  if (!hubScope) return { readable: false, reason: "unsupported" };
  const owner: UIPlacementOwnerRef = {
    kind: "assistant_private",
    hub_scope: hubScope,
    manager_id: uIPlacementManagerID(managerId),
  };
  const m = managerOf(currentRoster(), managerId);
  const readable = m ? (m.online && (typeof m.ui_placements_v1 === "boolean" ? m.ui_placements_v1 : hubReadable)) : hubReadable;
  return { owner, readable, reason: readable ? "not_ready" : "owner_unavailable" };
}

function syncPrivateConnection(forceRefresh = false) {
  const manager = shownManager();
  if (manager !== lastManager) {
    assistantGeneration++;
    lastManager = manager;
  }
  const { owner, readable, reason } = privateSourceFor(manager);
  if (privateStore.listeners.size === 0) {
    const statusChanged = privateStore.retire(reason, true);
    privateStore.publish(owner ? privateStore.cached(owner) : undefined, statusChanged);
    return;
  }
  const current = privateStore.live;
  if (
    owner && readable && current
    && ownerKey(current.owner) === ownerKey(owner)
    && current.credential === credentialOwner()
    && current.generation === assistantGeneration
  ) {
    if (forceRefresh) privateStore.refresh(current);
    return;
  }
  privateStore.activate(owner, readable, reason, assistantGeneration);
}

onUIPlacementMessage((message) => {
  if (message.type === "hello" || message.type === "features_changed") {
    const hello = message.type === "hello";
    const { owner, readable, view } = publicPlacementSource(message);
    const features = Array.isArray(message.features) ? message.features : [];
    const readView = readable && view.startsWith(ENTRY_PRESENTATION_VIEW_PREFIX) && features.includes(RESOLVED_V1_FEATURE)
      ? `${view}&resolved=web`
      : view;
    const live = publicStore.live;
    // The same placements again, from features_changed or after a short drop, must not end an edit. Only a hello reads
    // them once more, in the background: a change made during the drop was not announced to this page.
    const same = readable && owner && live && live.view === view && live.readView === readView
      && ownerKey(live.owner) === ownerKey(owner) && publicStore.readOnly !== "owner_unavailable";
    if (same) {
      if (hello) publicStore.refresh(live);
    } else publicStore.activate(owner, readable, readable ? "not_ready" : owner ? "owner_unavailable" : "unsupported", 0, view, readView);
    hubConnected = true;
    hubScope = owner?.hub_scope;
    hubReadable = readable;
    setCapabilities(readable && features.includes(PLAN_V1_FEATURE), readable && features.includes(TIMELINE_V2_FEATURE));
    usageOwner = readable && features.includes("ui_placements_usage_v1") ? owner : undefined;
    usageSync?.();
    syncPrivateConnection(hello);
    return;
  }
  publicStore.invalidate(message.owner);
  privateStore.invalidate(message.owner);
});

onHubEvent("assistant_saved_prompts", () => {
  if (privateStore.listeners.size === 0) return;
  const current = privateStore.live;
  if (current && current.owner.manager_id === shownManager()) {
    privateStore.refresh(current);
  }
});

onManagerChoice(() => syncPrivateConnection(false));
onDefaultManager(() => syncPrivateConnection(false));
onRoster(() => syncPrivateConnection(false));

const resetHub = () => {
  hubConnected = false;
  hubScope = undefined;
  hubReadable = false;
  setCapabilities(false, false);
  usageOwner = undefined;
  usageSync?.();
};

// A short drop leaves the page looking online (lib/reconnect.ts), the layout included. A write made meanwhile is still
// sent, and only the server's answer makes it saved. Once the page shows the drop, the layout is read-only.
subscribe(() => {
  if (!hubConnected || getState().conn === "online") return;
  resetHub();
  publicStore.retire();
  privateStore.retire();
});

if (typeof window !== "undefined") subscribeCredentialOwner(() => {
  assistantGeneration++;
  resetHub();
  publicStore.clearForCredential();
  privateStore.clearForCredential();
});

export function publicPlacementsSnapshot() {
  return publicStore.snapshot;
}

export function publicPlacementsReadOnly(): PublicPlacementReadOnlyReason | undefined {
  return publicStore.readOnly;
}

export function subscribePublicUIPlacements(listener: () => void): () => void {
  return publicStore.subscribe(listener);
}

/** Submit the batch against the snapshot the editor used. A write acknowledgement identifies its commit. The
 * shared snapshot follows a canonical GET, independently of when that acknowledgement arrived. */
export function patchPublicUIPlacements(options: {
  base: PublicPlacements | undefined;
  formFactor: UIPlacementFormFactor;
  operations: readonly UIPlacementEdit[];
  scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
  presetId?: UIPlacementPresetID;
}): Promise<PublicPlacementPatchResult> {
  return publicStore.patch(options);
}

export function usePublicUIPlacements() {
  return useSyncExternalStore(publicStore.subscribe, publicPlacementsSnapshot, publicPlacementsSnapshot);
}

export function usePublicUIPlacementsReadOnly() {
  return useSyncExternalStore(publicStore.subscribe, publicPlacementsReadOnly, publicPlacementsReadOnly);
}

export function privatePlacementsSnapshot() {
  return privateStore.snapshot;
}

export function privatePlacementsReadOnly(): PrivatePlacementReadOnlyReason | undefined {
  return privateStore.readOnly;
}

/** Monotonic generation of the active assistant selection / sign-in context for private placements. */
export function privatePlacementsGeneration(): number {
  return assistantGeneration;
}

/** Subscribe to the active assistant's private placements; activates background reads while subscribed. */
export function subscribePrivateUIPlacements(listener: () => void): () => void {
  const wasEmpty = privateStore.listeners.size === 0;
  const unsubscribe = privateStore.subscribe(listener);
  if (wasEmpty) syncPrivateConnection(false);
  return () => {
    unsubscribe();
    if (privateStore.listeners.size === 0) {
      privateStore.retire(privateStore.readOnly ?? "not_ready", true);
    }
  };
}

/** Atomically patch the currently active assistant's private placements without ever touching the public layout. */
export function patchPrivateUIPlacements(options: {
  base: PrivatePlacements | undefined;
  formFactor: UIPlacementFormFactor;
  operations: readonly UIPlacementEdit[];
  scope?: "global" | UIPlacementFormFactor | UIPlacementScope;
}): Promise<PrivatePlacementPatchResult> {
  return privateStore.patch(options);
}

export function usePrivateUIPlacements() {
  return useSyncExternalStore(subscribePrivateUIPlacements, privatePlacementsSnapshot, privatePlacementsSnapshot);
}

export function usePrivateUIPlacementsReadOnly() {
  return useSyncExternalStore(subscribePrivateUIPlacements, privatePlacementsReadOnly, privatePlacementsReadOnly);
}

export function usePrivateUIPlacementsGeneration() {
  return useSyncExternalStore(subscribePrivateUIPlacements, privatePlacementsGeneration, privatePlacementsGeneration);
}
