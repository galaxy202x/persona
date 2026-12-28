/**
 * Pure TypeScript unified conversation pin parsing, local sidebarConfig
 * reconciliation, and endpoint path/error helpers aligned with
 * `server/internal/assistantwire/conversation_pins.go`.
 * Zero ArkUI dependencies so host `node --test` suites can import directly.
 */

export const CONVERSATION_PINS_MAX: number = 50;

export interface ConversationPin {
  readonly conversation_id: string;
  readonly machine_id: string;
}

export interface ConversationPinsSnapshot {
  readonly supported: boolean;
  readonly orthogonal: boolean;
  readonly pins: ConversationPin[];
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function textField(record: Record<string, Object>, key: string): string {
  const value = record[key];
  return typeof value === 'string' ? value.trim() : '';
}

function stringList(record: Record<string, Object>, key: string): string[] {
  const raw = record[key];
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  for (const item of raw as Object[]) {
    if (typeof item === 'string') {
      const clean = item.trim();
      if (clean && !out.includes(clean)) out.push(clean);
    }
  }
  return out;
}

export function conversationPinPath(conversationId: string): string {
  return '/api/v1/assistant/conversations/' + encodeURIComponent(conversationId.trim()) + '/pin';
}

/**
 * Decodes `conversation_pins_supported` and ordered `pinned_conversations` from
 * an Assistant profile or `sidebarConfig` record. Deduplicates by `conversation_id`
 * preserving first appearance and caps at `CONVERSATION_PINS_MAX`.
 */
export function readConversationPins(record: Record<string, Object>): ConversationPinsSnapshot {
  const supported = record['conversation_pins_supported'] === true;
  const orthogonal = record['conversation_pins_orthogonal'] === true;
  const raw = record['pinned_conversations'];
  const pins: ConversationPin[] = [];
  const seen = new Set<string>();
  if (Array.isArray(raw)) {
    for (const item of raw as Object[]) {
      if (pins.length >= CONVERSATION_PINS_MAX) break;
      let conversationId = '';
      let machineId = '';
      if (typeof item === 'string') {
        conversationId = item.trim();
      } else if (item && typeof item === 'object' && !Array.isArray(item)) {
        const entry = asRecord(item);
        conversationId = textField(entry, 'conversation_id');
        machineId = textField(entry, 'machine_id');
      }
      if (!conversationId || seen.has(conversationId)) continue;
      seen.add(conversationId);
      pins.push({ conversation_id: conversationId, machine_id: machineId });
    }
  }
  return { supported, orthogonal, pins };
}

export function serializeConversationPins(pins: readonly ConversationPin[]): Record<string, Object>[] {
  const out: Record<string, Object>[] = [];
  const seen = new Set<string>();
  for (const pin of pins) {
    if (out.length >= CONVERSATION_PINS_MAX) break;
    const conversationId = (pin.conversation_id || '').trim();
    if (!conversationId || seen.has(conversationId)) continue;
    seen.add(conversationId);
    const entry: Record<string, Object> = {};
    entry['conversation_id'] = conversationId;
    entry['machine_id'] = (pin.machine_id || '').trim();
    out.push(entry);
  }
  return out;
}

export function conversationPinsSupported(config: Record<string, Object>): boolean {
  return config['conversation_pins_supported'] === true;
}

export function conversationPinsOrthogonal(config: Record<string, Object>): boolean {
  return config['conversation_pins_orthogonal'] === true;
}

export function isDirectionLeader(config: Record<string, Object>, conversationId: string): boolean {
  const clean = (conversationId || '').trim();
  if (!clean) return false;
  return stringList(config, 'leaders').includes(clean);
}

function conversationGroupTags(config: Record<string, Object>): string[] {
  const raw = config['conversation_groups'];
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  for (const item of raw as Object[]) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const tag = textField(asRecord(item), 'tag');
    if (tag && !out.includes(tag)) out.push(tag);
  }
  return out;
}

export function isConversationGrouped(
  config: Record<string, Object>,
  tags: readonly string[],
  extraGroupTags?: readonly string[]
): boolean {
  if (!tags.length) return false;
  const groupTags = extraGroupTags && extraGroupTags.length ? extraGroupTags : conversationGroupTags(config);
  if (!groupTags.length) return false;
  return groupTags.some((tag: string): boolean => tags.includes(tag));
}

export function stripConversationGroupTags(
  config: Record<string, Object>,
  tags: readonly string[],
  extraGroupTags?: readonly string[]
): string[] {
  if (!tags.length) return [];
  const groupTags = new Set<string>(conversationGroupTags(config));
  if (extraGroupTags) {
    for (const tag of extraGroupTags) {
      const clean = (tag || '').trim();
      if (clean) groupTags.add(clean);
    }
  }
  if (!groupTags.size) return tags.slice();
  return tags.filter((tag: string): boolean => !groupTags.has(tag));
}

/**
 * Returns unified pinned entries after excluding `main` and `background_supervisor`.
 * Explicit `pinned_conversations` keep their order first; legacy `leaders` not yet
 * listed in `pinned_conversations` are merged in so older hubs stay unified under Pin.
 * When `pinned_conversations` is explicitly present, resident leaders belonging to a
 * custom sidebar group (`groupedIds`) stay in their custom group rather than Pinned.
 */
export function effectiveConversationPins(
  config: Record<string, Object>,
  groupedIds?: ReadonlySet<string>
): ConversationPin[] {
  const mainId = textField(config, 'main');
  const background = textField(config, 'background_supervisor');
  const hasExplicitPins = Array.isArray(config['pinned_conversations']);
  const out: ConversationPin[] = [];
  const seen = new Set<string>();
  for (const pin of readConversationPins(config).pins) {
    if (pin.conversation_id === mainId || pin.conversation_id === background || seen.has(pin.conversation_id)) continue;
    seen.add(pin.conversation_id);
    out.push(pin);
  }
  for (const leaderId of stringList(config, 'leaders')) {
    if (out.length >= CONVERSATION_PINS_MAX) break;
    if (leaderId === mainId || leaderId === background || seen.has(leaderId)) continue;
    if (hasExplicitPins && groupedIds?.has(leaderId)) continue;
    seen.add(leaderId);
    out.push({ conversation_id: leaderId, machine_id: '' });
  }
  return out;
}

export function pinnedConversationIds(
  config: Record<string, Object>,
  groupedIds?: ReadonlySet<string>
): string[] {
  return effectiveConversationPins(config, groupedIds).map((pin: ConversationPin): string => pin.conversation_id);
}

export function isConversationPinned(
  config: Record<string, Object>,
  conversationId: string,
  rowTags?: readonly string[],
  extraGroupTags?: readonly string[]
): boolean {
  const clean = (conversationId || '').trim();
  if (!clean) return false;
  let groupedIds: ReadonlySet<string> | undefined;
  if (rowTags && rowTags.length && isConversationGrouped(config, rowTags, extraGroupTags)) {
    groupedIds = new Set<string>([clean]);
  }
  return effectiveConversationPins(config, groupedIds).some((pin: ConversationPin): boolean => pin.conversation_id === clean);
}

/**
 * Matches a logical conversation row against the effective pins.
 * When both sides carry a machine ID, require them to agree so same-ID sessions on
 * another computer are never hidden or misattributed.
 */
export function matchesConversationPin(
  pins: readonly ConversationPin[],
  sessionId: string,
  machineId: string = ''
): boolean {
  const cleanSession = (sessionId || '').trim();
  if (!cleanSession) return false;
  const cleanMachine = (machineId || '').trim();
  return pins.some((pin: ConversationPin): boolean =>
    pin.conversation_id === cleanSession &&
    (!pin.machine_id || !cleanMachine || pin.machine_id === cleanMachine)
  );
}

export function applyPinChangeToSidebarConfig(
  config: Record<string, Object>,
  conversationId: string,
  machineId: string,
  pinned: boolean
): Record<string, Object> {
  const cleanId = (conversationId || '').trim();
  const cleanMachine = (machineId || '').trim();
  const next: Record<string, Object> = { ...config };
  const existing = readConversationPins(config).pins;
  const leaders = stringList(config, 'leaders');
  let updated: ConversationPin[];
  if (pinned) {
    if (existing.some((entry: ConversationPin): boolean => entry.conversation_id === cleanId)) {
      updated = existing.map((entry: ConversationPin): ConversationPin =>
        entry.conversation_id === cleanId && !entry.machine_id && cleanMachine
          ? { conversation_id: cleanId, machine_id: cleanMachine }
          : entry
      );
    } else {
      updated = [{ conversation_id: cleanId, machine_id: cleanMachine }].concat(existing).slice(0, CONVERSATION_PINS_MAX);
    }
    if (cleanId && !leaders.includes(cleanId)) {
      next['leaders'] = leaders.concat([cleanId]);
    }
  } else {
    updated = existing.filter((entry: ConversationPin): boolean => entry.conversation_id !== cleanId);
    next['leaders'] = leaders.filter((id: string): boolean => id !== cleanId);
  }
  next['pinned_conversations'] = serializeConversationPins(updated);
  return next;
}

export function removeConversationFromSidebarConfig(
  config: Record<string, Object>,
  conversationId: string
): Record<string, Object> {
  const cleanId = (conversationId || '').trim();
  const next: Record<string, Object> = { ...config };
  next['leaders'] = stringList(config, 'leaders').filter((id: string): boolean => id !== cleanId);
  const remaining = readConversationPins(config).pins.filter((entry: ConversationPin): boolean => entry.conversation_id !== cleanId);
  next['pinned_conversations'] = serializeConversationPins(remaining);
  return next;
}

/**
 * Reconciles `sidebarConfig` for a single-slot conversation group transition:
 * - Moving into a custom group (`grouped === true`): removes `conversationId` from
 *   `pinned_conversations` (preserving all other pins) and keeps/promotes it in `leaders`.
 * - Leaving all custom groups (`grouped === false`): if not explicitly pinned, removes
 *   `conversationId` from `leaders` so it returns cleanly to Recent.
 */
export function applyGroupMoveToSidebarConfig(
  config: Record<string, Object>,
  conversationId: string,
  grouped: boolean,
  groupedIds?: ReadonlySet<string>
): Record<string, Object> {
  const cleanId = (conversationId || '').trim();
  const next: Record<string, Object> = { ...config };
  if (!cleanId) return next;
  const leaders = stringList(config, 'leaders');
  if (grouped) {
    const existingPins = Array.isArray(config['pinned_conversations'])
      ? readConversationPins(config).pins
      : effectiveConversationPins(config, groupedIds);
    const remaining = existingPins.filter((entry: ConversationPin): boolean => entry.conversation_id !== cleanId);
    next['pinned_conversations'] = serializeConversationPins(remaining);
    if (!leaders.includes(cleanId)) {
      next['leaders'] = leaders.concat([cleanId]);
    }
  } else {
    const explicitPins = readConversationPins(config).pins;
    const stillPinned = explicitPins.some((entry: ConversationPin): boolean => entry.conversation_id === cleanId);
    if (!stillPinned && leaders.includes(cleanId)) {
      next['leaders'] = leaders.filter((id: string): boolean => id !== cleanId);
    }
  }
  return next;
}

/**
 * Reverts only `conversationId`'s `leaders` and `pinned_conversations` membership in `current`
 * back to its state in `previous`, preserving concurrent changes to other conversations.
 */
export function rollbackConversationInSidebarConfig(
  current: Record<string, Object>,
  previous: Record<string, Object>,
  conversationId: string
): Record<string, Object> {
  const cleanId = (conversationId || '').trim();
  if (!cleanId) return { ...current };
  const cleared = removeConversationFromSidebarConfig(current, cleanId);
  return restoreConversationToSidebarConfig(cleared, previous, cleanId);
}

/**
 * Copies `current` without object spread in ArkTS callers, optionally merging fresh pin/leader
 * fields from `result` and replacing or clearing `conversation_groups`.
 */
export function syncSidebarConfigGroups(
  current: Record<string, Object>,
  groups: readonly Record<string, Object>[] | undefined,
  result?: Record<string, Object>
): Record<string, Object> {
  const next: Record<string, Object> = { ...current };
  if (result) {
    if (Object.prototype.hasOwnProperty.call(result, 'leaders')) {
      next['leaders'] = stringList(result, 'leaders');
    }
    if (Object.prototype.hasOwnProperty.call(result, 'pinned_conversations')) {
      next['pinned_conversations'] = serializeConversationPins(readConversationPins(result).pins);
    }
    if (Object.prototype.hasOwnProperty.call(result, 'conversation_pins_supported')) {
      next['conversation_pins_supported'] = result['conversation_pins_supported'] === true;
    }
    if (Object.prototype.hasOwnProperty.call(result, 'conversation_pins_orthogonal')) {
      next['conversation_pins_orthogonal'] = result['conversation_pins_orthogonal'] === true;
    }
  }
  if (groups !== undefined) {
    next['conversation_groups'] = groups.slice();
  } else if (result && Object.prototype.hasOwnProperty.call(result, 'conversation_groups')) {
    delete next['conversation_groups'];
  }
  return next;
}

export function restoreSidebarConfigGroups(
  current: Record<string, Object>,
  previous: Record<string, Object>
): Record<string, Object> {
  const next: Record<string, Object> = { ...current };
  if (Object.prototype.hasOwnProperty.call(previous, 'conversation_groups')) {
    next['conversation_groups'] = previous['conversation_groups'];
  } else {
    delete next['conversation_groups'];
  }
  return next;
}

function relativeInsertionIndex(previousOrder: readonly string[], currentOrder: readonly string[], id: string): number {
  const index = previousOrder.indexOf(id);
  for (let i = index - 1; i >= 0; i--) {
    const anchor = currentOrder.indexOf(previousOrder[i]);
    if (anchor >= 0) return anchor + 1;
  }
  for (let i = index + 1; i < previousOrder.length; i++) {
    const anchor = currentOrder.indexOf(previousOrder[i]);
    if (anchor >= 0) return anchor;
  }
  return currentOrder.length;
}

/**
 * Restores only `conversationId`'s sidebar membership (pin and resident status) from a previous
 * snapshot into the current config, preserving its relative order. Other conversations' later changes,
 * such as a concurrent archive removing another pin, stay intact.
 */
export function restoreConversationToSidebarConfig(
  current: Record<string, Object>,
  previous: Record<string, Object>,
  conversationId: string
): Record<string, Object> {
  const cleanId = (conversationId || '').trim();
  const next: Record<string, Object> = { ...current };
  if (!cleanId) return next;
  const previousLeaders = stringList(previous, 'leaders');
  const currentLeaders = stringList(current, 'leaders');
  if (previousLeaders.includes(cleanId) && !currentLeaders.includes(cleanId)) {
    const at = relativeInsertionIndex(previousLeaders, currentLeaders, cleanId);
    next['leaders'] = currentLeaders.slice(0, at).concat([cleanId], currentLeaders.slice(at));
  }
  const previousPins = readConversationPins(previous).pins;
  const previousPin = previousPins.find((entry: ConversationPin): boolean => entry.conversation_id === cleanId);
  if (previousPin) {
    const currentPins = readConversationPins(current).pins;
    if (!currentPins.some((entry: ConversationPin): boolean => entry.conversation_id === cleanId)) {
      const at = relativeInsertionIndex(
        previousPins.map((entry: ConversationPin): string => entry.conversation_id),
        currentPins.map((entry: ConversationPin): string => entry.conversation_id),
        cleanId
      );
      next['pinned_conversations'] = serializeConversationPins(currentPins.slice(0, at).concat([previousPin], currentPins.slice(at)));
    }
  }
  return next;
}

export function mapConversationPinErrorCode(code: string, status: number, pinRoute: boolean = false): string {
  const clean = (code || '').trim();
  if (['full_access_required', 'forbidden'].includes(clean) || status === 403) return 'permission_denied';
  if (clean === 'conversation_pin_limit') return 'phone_chat_pin_limit';
  if (clean === 'conversation_role_conflict') return 'phone_chat_pin_role_conflict';
  if (clean === 'conversation_archived') return 'phone_chat_pin_archived';
  if (clean === 'conversation_deleted' || status === 410) return 'conversation_deleted_notice';
  if (clean === 'configuration_conflict') return 'request_updated';
  if (pinRoute && (status === 404 || status === 405) &&
    !['session_not_found', 'machine_not_found', 'direction_not_found', 'conversation_not_found'].includes(clean)) {
    return 'phone_chat_pins_unavailable';
  }
  if (['offline', 'pending_action', 'request_updated'].includes(clean)) return clean;
  return 'failed';
}
