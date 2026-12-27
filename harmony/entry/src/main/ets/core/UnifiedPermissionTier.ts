/**
 * Pure TypeScript logic for Persona's single authoritative four-tier global permission configuration
 * (`permission_tier`, `permission_tier_explicit`, `permission_tiers`, `confirm_autonomous`).
 * Aligned 1:1 with `server/internal/assistant/dispatchcap/tier_policy.go`,
 * `web/src/views/settings/UnifiedPermissionTierControl.tsx`,
 * `web/src/views/settings/SafetyApprovalsSettings.tsx`, and
 * `web/src/views/settings/ModelProviders.tsx`.
 * Zero ArkUI dependencies and ArkTS-strict compliant.
 */

export type UnifiedPermissionTier = 'default' | 'acceptEdits' | 'auto' | 'bypassPermissions';

export const UNIFIED_PERMISSION_TIERS: readonly UnifiedPermissionTier[] = [
  'default',
  'acceptEdits',
  'auto',
  'bypassPermissions'
];

export const LEGACY_THREE_PERMISSION_TIERS: readonly UnifiedPermissionTier[] = [
  'default',
  'auto',
  'bypassPermissions'
];

export const FULL_ACCESS_CONFIRMATION_REQUIRED_CODE = 'full_access_confirmation_required';

export interface SelectablePermissionTiersOptions {
  readonly currentTier?: UnifiedPermissionTier;
  readonly hasExplicitField?: boolean;
}

export interface UnifiedPermissionTierState {
  readonly supported: boolean;
  readonly rawTier: string;
  readonly tier: UnifiedPermissionTier;
  readonly explicit: boolean;
  readonly hasExplicitField: boolean;
  readonly tiers: UnifiedPermissionTier[];
}

function readString(raw: Record<string, Object> | undefined | null, key: string): string {
  if (!raw) return '';
  const value = raw[key];
  return typeof value === 'string' ? value.trim() : '';
}

function readStringArray(raw: Record<string, Object> | undefined | null, key: string): string[] | undefined {
  if (!raw) return undefined;
  const value = raw[key];
  if (!Array.isArray(value)) return undefined;
  const out: string[] = [];
  for (let i = 0; i < (value as Object[]).length; i += 1) {
    const item = (value as Object[])[i];
    if (typeof item === 'string' && item.trim() !== '') {
      out.push(item.trim());
    }
  }
  return out.length > 0 ? out : undefined;
}

/**
 * Normalizes any current or legacy permission mode / orchestration policy string into one of the
 * four canonical global tiers, failing closed to `default` on empty or unknown input.
 */
export function normalizePermissionTier(raw?: string | null): UnifiedPermissionTier {
  switch ((raw || '').trim().toLowerCase()) {
    case 'acceptedits':
      return 'acceptEdits';
    case 'auto':
      return 'auto';
    case 'bypasspermissions':
    case 'bypass':
    case 'danger':
    case 'full':
    case 'autonomous':
      return 'bypassPermissions';
    default:
      return 'default';
  }
}

export function isCanonicalPermissionTier(raw?: string | null): boolean {
  const clean = (raw || '').trim();
  for (let i = 0; i < UNIFIED_PERMISSION_TIERS.length; i += 1) {
    if (UNIFIED_PERMISSION_TIERS[i] === clean) return true;
  }
  return false;
}

/**
 * Filters selectable tiers to those the answering manager supports:
 * - Current managers advertise `permission_tiers` explicitly.
 * - Intermediate 4-tier managers emit `permission_tier_explicit` without `permission_tiers`.
 * - Older 3-tier managers emit neither, so they show the 3 tiers they accept unless the current tier is already `acceptEdits`.
 */
export function selectablePermissionTiers(
  advertised?: readonly string[] | null,
  opts?: SelectablePermissionTiersOptions
): UnifiedPermissionTier[] {
  if (advertised && advertised.length > 0) {
    const filtered: UnifiedPermissionTier[] = [];
    for (let i = 0; i < UNIFIED_PERMISSION_TIERS.length; i += 1) {
      const tier = UNIFIED_PERMISSION_TIERS[i];
      if (advertised.includes(tier)) filtered.push(tier);
    }
    if (filtered.length > 0) return filtered;
  }
  if (opts?.hasExplicitField === true || opts?.currentTier === 'acceptEdits') {
    return UNIFIED_PERMISSION_TIERS.slice();
  }
  return LEGACY_THREE_PERMISSION_TIERS.slice();
}

export function hasUnifiedPermissionTier(
  assistantData?: Record<string, Object> | null,
  modelConfigTier?: string | null
): boolean {
  if (typeof modelConfigTier === 'string' && modelConfigTier.trim() !== '') return true;
  return readString(assistantData, 'permission_tier') !== '';
}

export function resolveUnifiedPermissionTierState(
  assistantData?: Record<string, Object> | null,
  modelConfigTier?: string | null
): UnifiedPermissionTierState {
  const cleanModelTier = typeof modelConfigTier === 'string' ? modelConfigTier.trim() : '';
  const modelConfigHasTier = cleanModelTier !== '';
  const assistantTier = readString(assistantData, 'permission_tier');
  const rawTier = modelConfigHasTier ? cleanModelTier : assistantTier;
  const supported = rawTier !== '';
  const tier = normalizePermissionTier(rawTier);
  const hasExplicitField = !!assistantData && typeof assistantData['permission_tier_explicit'] === 'boolean';
  const explicit = modelConfigHasTier || (!!assistantData && assistantData['permission_tier_explicit'] === true);
  const advertised = readStringArray(assistantData, 'permission_tiers');
  const tiers = selectablePermissionTiers(advertised, {
    currentTier: tier,
    hasExplicitField: hasExplicitField
  });
  return {
    supported: supported,
    rawTier: rawTier,
    tier: tier,
    explicit: explicit,
    hasExplicitField: hasExplicitField,
    tiers: tiers
  };
}

export function requiresFullAccessConfirmation(target: UnifiedPermissionTier): boolean {
  return target === 'bypassPermissions';
}

export function isFullAccessConfirmationRequiredError(status: number, code: string = ''): boolean {
  return status === 400 && (code || '').trim() === FULL_ACCESS_CONFIRMATION_REQUIRED_CODE;
}

export function shouldWritePermissionTier(
  currentTier: UnifiedPermissionTier,
  explicit: boolean,
  nextTier: UnifiedPermissionTier
): boolean {
  return !explicit || nextTier !== currentTier;
}

export function buildUnifiedPermissionTierPayload(
  nextTier: UnifiedPermissionTier,
  confirmFullAccess: boolean = false
): Record<string, Object> {
  const payload: Record<string, Object> = {};
  payload['permission_tier'] = nextTier;
  if (confirmFullAccess) {
    payload['confirm_autonomous'] = true;
  }
  return payload;
}

export function verifyUnifiedPermissionTierEcho(
  reply: Record<string, Object> | undefined | null,
  expectedManager: string,
  expectedTier: UnifiedPermissionTier
): boolean {
  if (!reply) return false;
  if (readString(reply, 'permission_tier') !== expectedTier) return false;
  const expected = (expectedManager || '').trim();
  const actualManager = readString(reply, 'manager');
  if (expected && actualManager !== expected) return false;
  return true;
}

/**
 * Matches Web `ModelProviders.tsx`:
 * - When `permission_tier_explicit === true`, `assistantTier` is authoritative immediately.
 * - On older 3-tier managers that omit `permission_tier_explicit` on `/assistant`, `/model-config`
 *   only projects `permission_tier` once explicitly persisted, distinguishing configured vs fresh installs.
 */
export function resolveAuthoritativeCursorPermissionTier(
  assistantTier?: string | null,
  assistantTierExplicit?: boolean | null,
  persistedModelConfigTier?: string | null
): string {
  const cleanAssistant = typeof assistantTier === 'string' ? assistantTier.trim() : '';
  if (assistantTierExplicit === true && cleanAssistant) {
    return cleanAssistant;
  }
  const cleanModel = typeof persistedModelConfigTier === 'string' ? persistedModelConfigTier.trim() : '';
  return cleanModel;
}

export function needsCursorModelConfigTierProbe(
  assistantTier?: string | null,
  assistantTierExplicit?: boolean | null
): boolean {
  const cleanAssistant = typeof assistantTier === 'string' ? assistantTier.trim() : '';
  return assistantTierExplicit !== true && cleanAssistant !== '';
}

export function unifiedPermissionTierTitleKey(tier: string): string {
  return 'assistant_feed_permission_' + normalizePermissionTier(tier);
}

export function unifiedPermissionTierDetailKey(tier: UnifiedPermissionTier): string {
  switch (tier) {
    case 'acceptEdits':
      return 'unified_permission_accept_edits_detail';
    case 'auto':
      return 'unified_permission_auto_detail';
    case 'bypassPermissions':
      return 'unified_permission_full_detail';
    default:
      return 'unified_permission_ask_detail';
  }
}
