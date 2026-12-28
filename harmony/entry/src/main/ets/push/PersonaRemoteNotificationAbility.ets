import type { common } from '@kit.AbilityKit';
import { RemoteNotificationExtensionAbility } from '@kit.PushKit';
import type { pushCommon } from '@kit.PushKit';
import { parsePushPayload } from '../platform/NativePushKit';
import type { ParsedPushMessage } from '../platform/NativePushKit';
import { MEETING_GUARD_CATEGORY } from '../core/MeetingGuard';
import {
  PushDedupeCache,
  sanitizePushDisplayText,
  sanitizePushLink,
  sanitizePushRouteField
} from '../core/PushNotificationPolicy';

function decodePushQueryToken(raw: string): string {
  try {
    return decodeURIComponent(raw);
  } catch (_) {
    return '';
  }
}

function mapPushRouteDest(raw: string, hasSession: boolean): string {
  const token = raw.trim().toLowerCase();
  if (token === 'inbox') return 'inbox';
  if (token === 'todos') return 'todos';
  if (token === 'agents' || token === 'swarms') return 'agents';
  if (token === 'health') return 'health';
  if (token === 'meetings') return 'recording';
  if (token === 'overview') return 'assistant';
  if (token === 'sessions' || token === 'session') return hasSession ? 'session' : 'agents';
  return '';
}

function buildPushOpenRouteUri(parsed: ParsedPushMessage, safeLink: string): string {
  if (parsed.category === MEETING_GUARD_CATEGORY) return '';
  let profile = parsed.profile;
  let manager = parsed.manager;
  let machine = parsed.machine;
  let session = parsed.session;
  let linkDestToken = '';

  if (safeLink) {
    const qIdx = safeLink.indexOf('?');
    const basePart = qIdx >= 0 ? safeLink.slice(0, qIdx) : safeLink;
    const queryPart = qIdx >= 0 ? safeLink.slice(qIdx + 1) : '';
    let pathToken = '';
    if (basePart.startsWith('/')) {
      pathToken = basePart.slice(1).toLowerCase();
    } else if (/^persona:\/\/open\//i.test(basePart)) {
      pathToken = basePart.slice('persona://open/'.length).replace(/^\/+|\/+$/g, '').toLowerCase();
    }
    let queryDest = '';
    let queryTab = '';
    if (queryPart) {
      const pairs = queryPart.split('&');
      for (let i = 0; i < pairs.length; i++) {
        const pair = pairs[i];
        if (!pair) continue;
        const eq = pair.indexOf('=');
        if (eq < 0) continue;
        const k = decodePushQueryToken(pair.slice(0, eq)).toLowerCase();
        const v = decodePushQueryToken(pair.slice(eq + 1));
        if (k === 'dest') queryDest = v;
        else if (k === 'tab') queryTab = v;
        else if (k === 'profile' && !profile) profile = sanitizePushRouteField(v, 128);
        else if (k === 'manager' && !manager) manager = sanitizePushRouteField(v, 128);
        else if (k === 'machine' && !machine) machine = sanitizePushRouteField(v, 128);
        else if (k === 'session' && !session) session = sanitizePushRouteField(v, 128);
      }
    }
    linkDestToken = queryDest || queryTab || pathToken;
  }

  const hasSession = Boolean(machine && session);
  const dest = mapPushRouteDest(linkDestToken, hasSession) || (hasSession ? 'session' : '');
  if (!dest) return '';

  const parts: string[] = ['dest=' + encodeURIComponent(dest)];
  if (profile) parts.push('profile=' + encodeURIComponent(profile));
  if (manager) parts.push('manager=' + encodeURIComponent(manager));
  if (dest === 'session' && machine && session) {
    parts.push('machine=' + encodeURIComponent(machine));
    parts.push('session=' + encodeURIComponent(session));
  }
  return 'persona://open?' + parts.join('&');
}

/**
 * Lightweight child-process extension for Push Kit remote notifications.
 * Strictly obeys Push Kit RemoteNotificationExtensionAbility constraints:
 * finishes well within 10s and never calls notification, widget, window, or live-view APIs.
 */
export default class PersonaRemoteNotificationAbility extends RemoteNotificationExtensionAbility {
  private readonly delivered: PushDedupeCache = new PushDedupeCache();

  private readLocalizedString(name: string, fallback: string): string {
    try {
      const ctx = this.context as Object as common.Context | undefined;
      const value: string = ctx?.resourceManager ? ctx.resourceManager.getStringByNameSync(name) : '';
      if (value.trim().length > 0) return value;
    } catch (_) {}
    return fallback;
  }

  async onReceiveMessage(
    remoteNotificationInfo: pushCommon.RemoteNotificationInfo
  ): Promise<pushCommon.RemoteNotificationContent> {
    const parsed = parsePushPayload('DEFAULT', remoteNotificationInfo);
    // Oversized payloads and silent invalidations must never render a visible lock-screen notification.
    // PushKit delivers true background syncs through the BACKGROUND channel lifecycle.
    if (parsed.oversized === true || parsed.actionKind === 'silent_invalidate' || parsed.silent === true ||
      (parsed.dedupeKey && this.delivered.isDuplicateAndRecord(parsed.dedupeKey))) {
      return {} as pushCommon.RemoteNotificationContent;
    }
    const fallbackTitle = this.readLocalizedString('push_remote_notification_title', 'Persona');
    const fallbackBody = this.readLocalizedString('push_remote_notification_body', 'Open Persona for the latest update.');
    const title = sanitizePushDisplayText(parsed.title, fallbackTitle, 120);
    const text = sanitizePushDisplayText(parsed.body, fallbackBody, 256);
    const params: Record<string, Object> = {};
    if (parsed.profile) params['profile'] = parsed.profile;
    if (parsed.manager) params['manager'] = parsed.manager;
    if (parsed.machine) params['machine'] = parsed.machine;
    if (parsed.session) params['session'] = parsed.session;
    if (parsed.category) params['notificationCategory'] = parsed.category;
    if (parsed.recordingId) params['recording_id'] = parsed.recordingId;
    if (parsed.relatedKey) params['related_key'] = parsed.relatedKey;
    const safeLink = sanitizePushLink(parsed.link);
    if (safeLink) params['link'] = safeLink;
    if (parsed.category === MEETING_GUARD_CATEGORY) {
      if (!params['link']) params['link'] = '/meetings';
      if (parsed.recordingId) params['meeting_guard_recording_id'] = parsed.recordingId;
    }
    const routeUri = buildPushOpenRouteUri(parsed, safeLink);
    if (routeUri) {
      params['personaXiaoYiUri'] = routeUri;
    }
    const content: pushCommon.RemoteNotificationContent = {
      title: title,
      text: text,
      wantAgent: routeUri
        ? {
            abilityName: 'EntryAbility',
            uri: routeUri,
            parameters: params
          }
        : {
            abilityName: 'EntryAbility',
            parameters: params
          }
    };
    if (typeof parsed.badgeNumber === 'number') {
      if (parsed.badgeNumber === 0) {
        content.setBadgeNumber = 0;
      } else if (parsed.badgeNumber > 0) {
        content.badgeNumber = parsed.badgeNumber;
      }
    }
    return content;
  }

  onDestroy(): void {
    this.delivered.clear();
  }
}
