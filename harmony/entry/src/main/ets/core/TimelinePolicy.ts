// Read-only unified timeline policy and query gating for HarmonyOS (#37328).
//
// Activation follows parallel contract 2.3 and convergence design 8.4:
//   - public placements must advertise `ui_placements_timeline_v2`;
//   - `layout.timeline.adopted` must be true;
//   - the target session's history Manager must support `fold_classes` (`assistant_timeline_v1`);
//   - the surface must be a main conversation or direction session (never full log, notification drawer,
//     detached-to-notifications main chat, or ordinary agent session).
// When any condition is absent, callers stay on the legacy `fold_background` path unchanged.
// Actual grouping and fail-visible protection (failed, pending, unconfirmed, running, protected, unknown)
// are enforced by the server history fold path (`FoldBackgroundSelected` + `timelinewire.Decide`).

import { parseUIPlacementTimelineClassID } from '../models/UIPlacementsWire';
import type {
  UIPlacementOwnerRef,
  UIPlacementTimelineBucket,
  UIPlacementTimelineDisclosure,
  UIPlacementTimelineGrouping,
  UIPlacementTimelineStyle,
} from '../models/UIPlacementsWire';
import type { UIPlacementFormFactor } from './UIPlacementProjection';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';
import { ASSISTANT_TIMELINE_V1_FEATURE } from './UIPlacementsLegacyCompat';

export interface ResolvedTimelinePolicy {
  readonly scope: string;
  readonly positions: ReadonlyMap<string, 'inside' | 'outside' | 'invalid'>;
  readonly disclosure: UIPlacementTimelineDisclosure;
  readonly grouping: UIPlacementTimelineGrouping;
  readonly style: UIPlacementTimelineStyle;
  readonly valid: boolean;
}

export interface HarmonyTimelineReadPolicy {
  readonly bucket: UIPlacementTimelineBucket;
  readonly policy: ResolvedTimelinePolicy;
  /** Sorted CSV of known movable classes with position='inside'; '' when every class is outside. */
  readonly foldClasses: string;
  /** Stable fingerprint covering owner, scope, scene leaves and class positions. */
  readonly key: string;
}

export interface TranscriptTimelineQuery {
  /**
   * When defined (including ''), adopted timeline folding is active and `fold_background=1` is never sent.
   * When undefined, the legacy `fold_background` path stays unchanged.
   */
  readonly foldClasses?: string;
  readonly timelineMeta?: boolean;
  readonly policyKey?: string;
}

export interface ManagerTimelineCapability {
  readonly id: string;
  readonly online?: boolean;
  readonly assistantTimelineV1?: boolean;
  readonly foldClasses?: boolean;
  readonly features?: readonly string[];
}

export interface TimelineScopeContext {
  readonly rowKind: string;
  readonly isMain: boolean;
  readonly isDirection: boolean;
  readonly fullLog?: boolean;
  readonly notificationDrawer?: boolean;
  readonly detachMainBackground?: boolean;
}

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  return value !== null && value !== undefined && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, Object> : undefined;
}

function nonEmptyString(value: Object | undefined | null): value is string {
  return typeof value === 'string' && value.length > 0;
}

/** Exact scope lookup on already-resolved server buckets: harmony:<formFactor> -> <formFactor> -> global. */
export function effectiveTimelineForFormFactor(
  effective: readonly UIPlacementTimelineBucket[] | undefined,
  formFactor: UIPlacementFormFactor,
): UIPlacementTimelineBucket | undefined {
  if (!Array.isArray(effective)) return undefined;
  for (const scope of ['harmony:' + formFactor, formFactor, 'global']) {
    const bucket = effective.find((candidate: UIPlacementTimelineBucket) => candidate?.scope === scope);
    if (bucket) return bucket;
  }
  return undefined;
}

/** Resolve one already-effective timeline bucket. Any unknown scene value fails closed (`valid: false`). */
export function resolveTimelinePolicy(bucket: UIPlacementTimelineBucket | undefined): ResolvedTimelinePolicy | undefined {
  if (!bucket || typeof bucket.scope !== 'string' || bucket.scope.length === 0) return undefined;
  let valid = true;
  let disclosure: UIPlacementTimelineDisclosure = 'collapsed';
  let grouping: UIPlacementTimelineGrouping = 'single';
  let style: UIPlacementTimelineStyle = 'card';
  if (bucket.initial_disclosure !== undefined) {
    if (bucket.initial_disclosure === 'collapsed' || bucket.initial_disclosure === 'expanded') {
      disclosure = bucket.initial_disclosure;
    } else {
      valid = false;
    }
  }
  if (bucket.grouping !== undefined) {
    if (bucket.grouping === 'adjacent' || bucket.grouping === 'same_class' || bucket.grouping === 'single') {
      grouping = bucket.grouping;
    } else {
      valid = false;
    }
  }
  if (bucket.style !== undefined) {
    if (bucket.style === 'compact' || bucket.style === 'card') {
      style = bucket.style;
    } else {
      valid = false;
    }
  }
  const positions = new Map<string, 'inside' | 'outside' | 'invalid'>();
  if (Array.isArray(bucket.entries)) {
    for (const entry of bucket.entries) {
      const value = asRecord(entry as Object);
      if (!value || !nonEmptyString(value['class_id'])) continue;
      const classId = value['class_id'];
      const position = value['position'];
      if (position === 'inside') positions.set(classId, 'inside');
      else if (position === 'outside') positions.set(classId, 'outside');
      else positions.set(classId, 'invalid');
    }
  }
  return { scope: bucket.scope, positions, disclosure, grouping, style, valid };
}

/** Stable sorted CSV of known configurable classes with `position === 'inside'`. Protected/unknown never enter. */
export function timelineFoldClasses(bucket: UIPlacementTimelineBucket | undefined): string {
  const policy = resolveTimelinePolicy(bucket);
  if (!policy || !policy.valid || !bucket || !Array.isArray(bucket.entries)) return '';
  const classes = new Set<string>();
  for (const entry of bucket.entries) {
    if (entry?.position !== 'inside') continue;
    const parsed = parseUIPlacementTimelineClassID(entry.class_id);
    if (typeof parsed === 'string') classes.add(parsed);
  }
  return Array.from(classes).sort().join(',');
}

/** Stable identity fingerprint used to detect real timeline policy changes without redundant reloads. */
export function timelinePolicyFingerprint(
  bucket: UIPlacementTimelineBucket,
  owner?: Pick<UIPlacementOwnerRef, 'hub_scope' | 'manager_id'>,
  entryView: boolean = false,
): string {
  const positions: string[][] = (Array.isArray(bucket.entries) ? bucket.entries : [])
    .map((entry) => [entry.class_id, entry.position ?? ''])
    .sort((left: string[], right: string[]) => left[0].localeCompare(right[0]));
  return JSON.stringify([
    owner?.hub_scope ?? '',
    owner?.manager_id ?? '',
    entryView ? 'entry' : 'layout',
    bucket.scope,
    bucket.initial_disclosure ?? '',
    bucket.grouping ?? '',
    bucket.style ?? '',
    positions,
  ]);
}

/**
 * Determine whether the target session's history Manager supports `fold_classes` (`assistant_timeline_v1`).
 *
 * The Hub advertises public UI placement capabilities from `uiPlacementsOwner()` and `assistant_timeline_v1`
 * from the default Manager in `hello.features` (`server/internal/hub/extensions_link.go:270-287`). When the
 * target session belongs to a different Manager, never inherit the default Manager's history capability:
 * require an explicit capability signal on that Manager's roster entry.
 */
export function sessionHistorySupportsFoldClasses(
  sessionManager: string | undefined,
  profileManager: string | undefined,
  rosterDefaultId: string | undefined,
  managers: readonly ManagerTimelineCapability[],
  hubFeatures: readonly string[],
): boolean {
  const target = (sessionManager || profileManager || rosterDefaultId || '').trim();
  const rosterDefault = (rosterDefaultId || '').trim();
  if (target && managers.length > 0) {
    const entry = managers.find((candidate: ManagerTimelineCapability) => candidate.id.trim() === target);
    if (entry) {
      if (entry.online === false) return false;
      if (typeof entry.foldClasses === 'boolean') return entry.foldClasses;
      if (typeof entry.assistantTimelineV1 === 'boolean') return entry.assistantTimelineV1;
      if (Array.isArray(entry.features)) return entry.features.includes(ASSISTANT_TIMELINE_V1_FEATURE);
    }
  }
  const isDefault = !target || (rosterDefault !== '' && target === rosterDefault) ||
    (managers.length === 0 && rosterDefault === '');
  return isDefault && hubFeatures.includes(ASSISTANT_TIMELINE_V1_FEATURE);
}

/** Timeline folding applies only to main conversations and direction sessions, excluding full log and drawer views. */
export function isTimelineEligibleConversation(context: TimelineScopeContext): boolean {
  if (context.rowKind !== 'conversation') return false;
  if (!context.isMain && !context.isDirection) return false;
  if (context.fullLog === true || context.notificationDrawer === true) return false;
  if (context.isMain && context.detachMainBackground === true) return false;
  return true;
}

/**
 * Evaluate the full v2 activation gate (parallel contract 2.3 / convergence design 8.4):
 *   1. Public placements negotiated `ui_placements_timeline_v2`
 *   2. `layout.timeline.adopted === true`
 *   3. Target session's history Manager supports `fold_classes`
 *   4. Surface is within main conversation or direction session scope (not full log or drawer)
 *   5. A resolved bucket exists in `effective_timeline` for this form factor
 *
 * Returns `undefined` when any prerequisite is unmet so callers stay on the legacy `fold_background` path.
 * When a bucket exists but contains an unknown future scene leaf (`policy.valid === false`), keeps the
 * adopted timeline query active with empty `foldClasses` (fail-visible, never reverting to `fold_background=1`).
 */
export function resolveHarmonyTimelineReadPolicy(
  read: UIPlacementRead | undefined,
  formFactor: UIPlacementFormFactor,
  historySupportsFoldClasses: boolean,
  scope: TimelineScopeContext,
): HarmonyTimelineReadPolicy | undefined {
  if (!read || read.timelineV2 !== true || read.layout.timeline?.adopted !== true) return undefined;
  if (!historySupportsFoldClasses) return undefined;
  if (!isTimelineEligibleConversation(scope)) return undefined;
  const bucket = effectiveTimelineForFormFactor(read.effectiveTimeline, formFactor);
  if (!bucket) return undefined;
  const policy = resolveTimelinePolicy(bucket);
  if (!policy) return undefined;
  return {
    bucket,
    policy,
    foldClasses: policy.valid ? timelineFoldClasses(bucket) : '',
    key: timelinePolicyFingerprint(bucket, read.layout.owner, read.entryPresentation === true),
  };
}

/**
 * Build the fold query fragment for list reads (`latest` and `before_seq` older pages).
 * Incremental `after_seq` reads and `from_seq..through_seq` range expansions must never call this.
 */
export function transcriptFoldQueryParams(
  backgroundFoldEnabled: boolean,
  timeline?: TranscriptTimelineQuery,
): string {
  const meta = timeline?.timelineMeta === true ? '&timeline_meta=1' : '';
  if (timeline && timeline.foldClasses !== undefined) {
    return meta + (timeline.foldClasses.length > 0 ? '&fold_classes=' + timeline.foldClasses : '');
  }
  return meta + (backgroundFoldEnabled ? '&fold_background=1' : '');
}

/** Stable equality key for detecting when a transcript's fold/timeline query changed. */
export function transcriptFoldModeKey(
  backgroundFoldEnabled: boolean,
  timeline?: TranscriptTimelineQuery,
): string {
  if (timeline && timeline.foldClasses !== undefined) {
    return 'timeline:' + (timeline.policyKey ?? timeline.foldClasses) + ':' + (timeline.timelineMeta === true ? '1' : '0');
  }
  return 'legacy:' + (backgroundFoldEnabled ? '1' : '0') + ':' + (timeline?.timelineMeta === true ? '1' : '0');
}
