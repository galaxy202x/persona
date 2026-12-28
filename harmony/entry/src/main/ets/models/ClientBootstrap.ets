/**
 * Staged parallel cold-start bootstrap coordinator and timing telemetry (#23046).
 *
 * Phase 1 opens the RDB store once sequentially; Phase 2 fans out all independent
 * local reads and native plugin initialization in a single `Promise.allSettled` batch
 * with exact fallback defaults if any individual task rejects.
 */

/** Callbacks are the identity of subscriptions. The existing void registration API stays stable. */
const clientHookReleases: WeakMap<Object, () => void> = new WeakMap();

export function bindClientHook(hook: Object, release: () => void): void {
  clientHookReleases.set(hook, release);
}

export function subscribeClientHook<T extends Object>(listeners: Set<T>, hook: T): void {
  listeners.add(hook);
  bindClientHook(hook, (): void => { listeners.delete(hook); });
}

export function releaseClientHook(hook: Object): void {
  const release = clientHookReleases.get(hook);
  if (!release) return;
  clientHookReleases.delete(hook);
  release();
}

export interface ColdStartMetrics {
  readonly openMs: number;
  readonly parallelStageMs: number;
  readonly profileSelectMs: number;
  readonly totalMs: number;
  readonly failedTasks: string[];
}

export const DEFERRED_NOTIFICATIONS_DELAY_MS: number = 0;
export const DEFERRED_BACKGROUND_CACHE_DELAY_MS: number = 150;
export const DEFERRED_ARCHIVE_OPEN_DELAY_MS: number = 1500;

export interface ColdStartDependencies {
  openStore: () => Promise<void>;
  readQuestionCardHeight: () => Promise<string>;
  readPreferences: () => Promise<string>;
  initializeNotifications: () => Promise<void>;
  readProfiles: () => Promise<string>;
  restoreCleanup: () => Promise<void>;
  openArchiveStore?: () => Promise<void>;
  warmBackgroundCaches?: () => void;
  nowMs?: () => number;
  scheduleDeferred?: (task: () => void, delayMs: number, taskName: string) => (() => void) | void;
}

export interface ColdStartPhaseResult {
  readonly questionCardHeight: string;
  readonly preferencesRaw: string;
  readonly profilesRaw: string;
  readonly openMs: number;
  readonly parallelStageMs: number;
  readonly failedTasks: string[];
  readonly cancelDeferred: () => void;
}

export function emptyColdStartMetrics(): ColdStartMetrics {
  return {
    openMs: 0,
    parallelStageMs: 0,
    profileSelectMs: 0,
    totalMs: 0,
    failedTasks: []
  };
}

export function finalizeColdStartMetrics(
  openMs: number,
  parallelStageMs: number,
  profileSelectMs: number,
  totalMs: number,
  failedTasks: string[]
): ColdStartMetrics {
  return {
    openMs: Math.max(0, Math.round(openMs)),
    parallelStageMs: Math.max(0, Math.round(parallelStageMs)),
    profileSelectMs: Math.max(0, Math.round(profileSelectMs)),
    totalMs: Math.max(0, Math.round(totalMs)),
    failedTasks: failedTasks.slice()
  };
}

export function formatColdStartMetricsSummary(metrics: ColdStartMetrics): string {
  const base = `${metrics.openMs}ms + ${metrics.parallelStageMs}ms + ${metrics.profileSelectMs}ms = ${metrics.totalMs}ms`;
  return metrics.failedTasks.length > 0 ? `${base} (${metrics.failedTasks.join(',')})` : base;
}

function settledString(result: PromiseSettledResult<string>, taskName: string, failedTasks: string[]): string {
  if (result.status === 'fulfilled') {
    return typeof result.value === 'string' ? result.value : '';
  }
  failedTasks.push(taskName);
  return '';
}

function recordVoidOutcome(result: PromiseSettledResult<void>, taskName: string, failedTasks: string[]): void {
  if (result.status === 'rejected') {
    failedTasks.push(taskName);
  }
}

function scheduleDeferredTask(
  scheduler: ((task: () => void, delayMs: number, taskName: string) => (() => void) | void) | undefined,
  delayMs: number,
  taskName: string,
  action: () => Promise<void> | void
): () => void {
  let cancelled = false;
  let timerId: number = -1;
  const runner = (): void => {
    timerId = -1;
    if (cancelled) return;
    try {
      const result = action();
      if (result && typeof (result as Promise<void>).catch === 'function') {
        (result as Promise<void>).catch((): void => {});
      }
    } catch (err) {
      console.warn('bootstrap:deferred_failed', taskName, err instanceof Error ? err.name : 'error');
    }
  };
  if (scheduler) {
    const customCancel = scheduler(runner, delayMs, taskName);
    return (): void => {
      if (cancelled) return;
      cancelled = true;
      if (typeof customCancel === 'function') {
        try { customCancel(); } catch (err) {
          console.warn('bootstrap:deferred_cancel_failed', taskName, err instanceof Error ? err.name : 'error');
        }
      }
    };
  }
  timerId = setTimeout(runner, delayMs) as number;
  return (): void => {
    if (cancelled) return;
    cancelled = true;
    if (timerId !== -1) {
      clearTimeout(timerId);
      timerId = -1;
    }
  };
}

export async function executeColdStartStages(deps: ColdStartDependencies): Promise<ColdStartPhaseResult> {
  const now = deps.nowMs || ((): number => Date.now());
  const openStart = now();
  await deps.openStore();
  const openMs = Math.max(0, Math.round(now() - openStart));

  const parallelStart = now();
  const settled = await Promise.allSettled([
    deps.readQuestionCardHeight(),
    deps.readPreferences(),
    deps.readProfiles(),
    deps.restoreCleanup()
  ]);
  const parallelStageMs = Math.max(0, Math.round(now() - parallelStart));

  const failedTasks: string[] = [];
  const questionCardHeight = settledString(settled[0] as PromiseSettledResult<string>, 'questionCardHeight', failedTasks);
  const preferencesRaw = settledString(settled[1] as PromiseSettledResult<string>, 'preferences', failedTasks);
  const profilesRaw = settledString(settled[2] as PromiseSettledResult<string>, 'profiles', failedTasks);
  recordVoidOutcome(settled[3] as PromiseSettledResult<void>, 'restoreCleanup', failedTasks);

  // Defer non-critical notification init, background cache warmers, and the
  // secondary S3 SQLite archive DB (persona_archive.db) past the critical
  // cold-start path so model.ready = true and first paint are never blocked.
  const cancels: (() => void)[] = [];
  cancels.push(scheduleDeferredTask(
    deps.scheduleDeferred,
    DEFERRED_NOTIFICATIONS_DELAY_MS,
    'notifications',
    (): Promise<void> => deps.initializeNotifications()
  ));
  if (deps.warmBackgroundCaches) {
    const warm = deps.warmBackgroundCaches;
    cancels.push(scheduleDeferredTask(
      deps.scheduleDeferred,
      DEFERRED_BACKGROUND_CACHE_DELAY_MS,
      'warmBackgroundCaches',
      (): void => { warm(); }
    ));
  }
  if (deps.openArchiveStore) {
    const openArchive = deps.openArchiveStore;
    cancels.push(scheduleDeferredTask(
      deps.scheduleDeferred,
      DEFERRED_ARCHIVE_OPEN_DELAY_MS,
      'archiveStore',
      (): Promise<void> => openArchive()
    ));
  }
  const cancelDeferred = (): void => {
    for (let i = 0; i < cancels.length; i++) {
      cancels[i]();
    }
    cancels.length = 0;
  };

  return {
    questionCardHeight,
    preferencesRaw,
    profilesRaw,
    openMs,
    parallelStageMs,
    failedTasks,
    cancelDeferred
  };
}

export interface OptimisticArchiveState {
  readonly archived: boolean;
  readonly epoch: number;
}

export const TODOS_V2_AUTO_SEEN_CHOICES: string[] = ['off', 'subtasks', 'all_autonomous'];
export const TODOS_V2_REVIEW_SLA_CHOICES: number[] = [0, 12, 24, 48];
export const TODOS_V2_CAN_WAIT_SLA_CHOICES: number[] = [0, 24, 48, 72];
export const TODOS_V2_DIGEST_CHOICES: number[] = [0, 30, 60, 120];
export const TODOS_V2_QUIET_RE: RegExp = /^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$/;

export interface ClientTodosV2AttentionPrefs {
  readonly todos_v2_auto_seen: string;
  readonly todos_v2_pending_review_sla_hours: number;
  readonly todos_v2_can_wait_sla_hours: number;
  readonly todos_v2_fold_children: boolean;
  readonly todos_v2_quiet_hours: string;
  readonly todos_v2_digest_window_minutes: number;
}

export function validTodosV2QuietHours(raw: string): boolean {
  if (raw === '') return true;
  const m = TODOS_V2_QUIET_RE.exec(raw);
  return !!m && `${m[1]}:${m[2]}` !== `${m[3]}:${m[4]}`;
}

export function defaultClientTodosV2Prefs(): ClientTodosV2AttentionPrefs {
  return {
    todos_v2_auto_seen: 'all_autonomous',
    todos_v2_pending_review_sla_hours: 24,
    todos_v2_can_wait_sla_hours: 48,
    todos_v2_fold_children: true,
    todos_v2_quiet_hours: '',
    todos_v2_digest_window_minutes: 0
  };
}

export function resolveClientTodosV2Prefs(
  raw: Record<string, Object> | undefined,
  prev?: ClientTodosV2AttentionPrefs
): ClientTodosV2AttentionPrefs {
  const base = prev || defaultClientTodosV2Prefs();
  if (!raw) return base;
  const autoRaw = raw['todos_v2_auto_seen'];
  const autoSeen = typeof autoRaw === 'string' && TODOS_V2_AUTO_SEEN_CHOICES.includes(autoRaw) ? autoRaw : base.todos_v2_auto_seen;
  const pendingRaw = raw['todos_v2_pending_review_sla_hours'];
  const pending = typeof pendingRaw === 'number' && TODOS_V2_REVIEW_SLA_CHOICES.includes(pendingRaw) ? pendingRaw : base.todos_v2_pending_review_sla_hours;
  const waitRaw = raw['todos_v2_can_wait_sla_hours'];
  const wait = typeof waitRaw === 'number' && TODOS_V2_CAN_WAIT_SLA_CHOICES.includes(waitRaw) ? waitRaw : base.todos_v2_can_wait_sla_hours;
  const foldRaw = raw['todos_v2_fold_children'];
  const fold = typeof foldRaw === 'boolean' ? foldRaw : base.todos_v2_fold_children;
  const quietRaw = raw['todos_v2_quiet_hours'];
  const quiet = typeof quietRaw === 'string' && validTodosV2QuietHours(quietRaw.trim()) ? quietRaw.trim() : base.todos_v2_quiet_hours;
  const digestRaw = raw['todos_v2_digest_window_minutes'];
  const digest = typeof digestRaw === 'number' && TODOS_V2_DIGEST_CHOICES.includes(digestRaw) ? digestRaw : base.todos_v2_digest_window_minutes;
  return {
    todos_v2_auto_seen: autoSeen,
    todos_v2_pending_review_sla_hours: pending,
    todos_v2_can_wait_sla_hours: wait,
    todos_v2_fold_children: fold,
    todos_v2_quiet_hours: quiet,
    todos_v2_digest_window_minutes: digest
  };
}

export function machineSessionCacheKey(machine: string, id: string): string {
  return JSON.stringify([machine, id]);
}

export function managerHeaderMap(managerId: string): Record<string, string> {
  const clean = (managerId || '').trim();
  const headers: Record<string, string> = {};
  if (clean) headers['X-Persona-Manager'] = clean;
  return headers;
}

export function parseAssistantLabsSeen(raw: Record<string, Object> | undefined): string[] | null {
  if (!raw || !Array.isArray(raw['labs_seen'])) return null;
  const out: string[] = [];
  for (const item of raw['labs_seen'] as Object[]) {
    if (typeof item === 'string' && item.trim() && !out.includes(item.trim())) out.push(item.trim());
  }
  return out;
}

export interface ExpandedAttachmentList {
  attachmentOnly: boolean;
  history: string;
  seq: number;
  at: number;
  preview: string;
  images: string[];
  files: string[];
}

export interface SidebarChatTotal { owner: string; value: number; }
export interface DevicePreferenceChange { appearance?: number; style?: string; alerts?: boolean; }

export interface ClientViewLease {
  readonly storageOwner?: Object;
  readonly storageKey?: string;
  readonly epoch: number;
  valid: () => boolean;
  read: () => Promise<string>;
  write: (value: string) => Promise<void>;
  compareAndWrite?: (expected: string, value: string, guard?: () => boolean) => Promise<void>;
  clearIfUnchanged: (expected: string, guard?: () => boolean) => Promise<void>;
}

export class PhoneListRead {
  change: number = 0;
  snapshot: string = '';
  pendingKey: string = '';
  pending: Promise<void> | undefined;
}

export class PendingContinuationDraft {
  readonly profileScope: string;
  readonly managerId: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly draft: string;
  constructor(profileScope: string, machineId: string, sessionId: string, draft: string, managerId: string = '') {
    this.profileScope = profileScope;
    this.managerId = managerId;
    this.machineId = machineId;
    this.sessionId = sessionId;
    this.draft = draft;
  }
}

export function matchesPendingContinuationDraft(
  pending: PendingContinuationDraft,
  currentScope: string,
  currentManager: string,
  rowMachine: string,
  rowSessionId: string
): boolean {
  if (pending.profileScope !== currentScope) return false;
  if (pending.managerId !== currentManager) return false;
  if (pending.machineId && pending.machineId !== rowMachine) return false;
  if (pending.sessionId && pending.sessionId !== rowSessionId) return false;
  return true;
}

export function matchesPendingShareDraft(
  pending: PendingContinuationDraft,
  currentScope: string,
  currentManager: string,
  rowKind: string,
  rowMachine: string,
  rowId: string,
  rowSessionId: string,
  mainId: string
): boolean {
  if (pending.profileScope !== currentScope) return false;
  if (pending.managerId !== currentManager) return false;
  const matchesMain = !pending.machineId && !pending.sessionId &&
    !!mainId && rowKind === 'conversation' && rowId === mainId;
  const matchesSession = !!pending.machineId && !!pending.sessionId &&
    pending.machineId === rowMachine && rowSessionId === pending.sessionId;
  return matchesMain || matchesSession;
}

export type WidgetTodoToggleResult = 'applied' | 'drop' | 'retry';

export interface CachedComputerStatus {
  data: Record<string, Object>;
  fetchedAt: number;
  generation: number;
  scope: string;
}
