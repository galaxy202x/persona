/**
 * Pure TypeScript Health route resolution for extension-home takeover, legacy Manager fallback,
 * and disabled/uninstalled-retained read-only history mode (#41710, #38391).
 *
 * Zero `@kit.*` / ArkUI imports so Node host unit tests import and exercise it directly.
 */

import { HEALTH_MODULE_FEATURE, HUB_MODULES_MARKER } from './HubModules.ts';

export const HEALTH_EXTENSION_ID: string = 'health';
export const HEALTH_EXTENSION_HOME_UI_ID: string = 'home';

export type HealthRouteMode = 'extension_home' | 'legacy' | 'readonly_history';
export type HealthRouteTab = 'extension_home' | 'workspace' | 'history';

export interface HealthExtensionSlotLike {
  readonly extensionId: string;
  readonly uiId: string;
  readonly placement?: string;
}

export interface HealthRouteResolutionInput {
  readonly demo: boolean;
  readonly connected: boolean;
  readonly features: readonly string[];
  readonly hasExtensionHome: boolean;
  readonly extensionSlotsReady: boolean;
}

export function supportsExtensionUISlots(features: readonly string[]): boolean {
  if (!features || features.length === 0) return false;
  return features.includes('extension_ui_slots');
}

export function hasHealthExtensionHomeSlot(entries: readonly HealthExtensionSlotLike[]): boolean {
  if (!entries || entries.length === 0) return false;
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i];
    if (!entry) continue;
    if (entry.extensionId === HEALTH_EXTENSION_ID &&
      entry.uiId === HEALTH_EXTENSION_HOME_UI_ID &&
      (!entry.placement || entry.placement === 'nav_page')) {
      return true;
    }
  }
  return false;
}

/**
 * Inspects a raw `/api/v1/extensions/-/ui?placement=nav_page` payload
 * for the official Health extension's `home` `nav_page` contribution.
 */
export function parseHealthExtensionHomeFromSlotsPayload(payload: Record<string, Object> | null | undefined): boolean {
  if (!payload || !Array.isArray(payload['ui'])) return false;
  const rows = payload['ui'] as Object[];
  for (let i = 0; i < rows.length; i++) {
    const item = rows[i];
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const rec = item as Record<string, Object>;
    const extId = typeof rec['extension'] === 'string' ? rec['extension'] as string : '';
    const uiId = typeof rec['id'] === 'string' ? rec['id'] as string : '';
    const placement = typeof rec['placement'] === 'string' ? rec['placement'] as string : '';
    if (extId === HEALTH_EXTENSION_ID && uiId === HEALTH_EXTENSION_HOME_UI_ID && placement === 'nav_page') {
      return true;
    }
  }
  return false;
}

/**
 * Whether the active profile's manager already matches the Health space's default manager,
 * allowing reuse of `ShellRoutes.applications` without an extra default-manager slot lookup.
 */
export function healthExtensionScopeMatchesDefault(activeManager: string, defaultManager: string): boolean {
  const active = (activeManager || '').trim();
  const def = (defaultManager || '').trim();
  return !active || !def || active === def;
}

/**
 * Resolves which surface the Health route should present:
 * - `'extension_home'`: official `health`/`home` `nav_page` extension slot is active on the default Manager
 *   (companion switcher still exposes legacy workspace tools & permanent read-only history).
 * - `'readonly_history'`: modular Hub/Manager with both `module.health` and the `health`/`home` extension
 *   disabled or uninstalled (data retained) — opens the permanent host-owned read-only history & export view.
 * - `'legacy'`: Demo mode, offline, older/unmigrated Hub or Manager without `health`/`home` extension slot
 *   — automatically falls back to `HealthWorkspacePage`.
 */
export function resolveHealthRouteMode(input: HealthRouteResolutionInput): HealthRouteMode {
  if (input.demo || !input.connected) return 'legacy';
  const features = input.features || [];
  const slotsSupported = supportsExtensionUISlots(features);
  if (slotsSupported && input.extensionSlotsReady && input.hasExtensionHome) {
    return 'extension_home';
  }
  const modularHub = features.includes(HUB_MODULES_MARKER);
  const builtinHealthOn = features.includes(HEALTH_MODULE_FEATURE);
  if (modularHub && !builtinHealthOn) {
    return 'readonly_history';
  }
  return 'legacy';
}

export function shouldFallbackHealthRouteToLegacy(input: HealthRouteResolutionInput): boolean {
  return resolveHealthRouteMode(input) === 'legacy';
}

export function resolveHealthRouteDefaultTab(mode: HealthRouteMode): HealthRouteTab {
  if (mode === 'extension_home') return 'extension_home';
  if (mode === 'readonly_history') return 'history';
  return 'workspace';
}

export function isHealthRouteTabAvailable(mode: HealthRouteMode, tab: HealthRouteTab): boolean {
  if (mode === 'extension_home') return true;
  if (mode === 'readonly_history') return tab === 'history';
  return tab === 'workspace';
}

/** Resolves which Settings page Health's native sync entry should open. */
export function resolveHealthSyncSettingsPage(healthModuleAllowed: boolean): string {
  return healthModuleAllowed ? 'phone_health_reports' : 'phone';
}
