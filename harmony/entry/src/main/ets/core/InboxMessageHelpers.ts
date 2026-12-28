/**
 * Pure domain helpers extracted from `models/InboxWorkspace.ets`:
 * - HTML-to-text stripping and email address formatting/parsing/validation
 * - Inbox message, mail message, and question-preview decoding
 * - Media/URL/query/position sanitization and message-page path building
 * - Source label, meaningful timestamp, noise review window, tier, grouping, and filtering
 * - Reply target revisioning, draft key/payload formatting, and recipient resolution
 * - Inbox/task-link HTTP error code mapping, handoff/roster input mapping, and read-flush planning
 *
 * Zero ArkUI or `@kit.*` imports so Node host tests can import this module directly.
 */

import type { InboxHandoffMachineInput, InboxHandoffSessionInput } from './InboxActions.ts';
import type { OutboundMention } from './OutboundSenders.ts';
import { isDeliveredUnknown, outboundSenderErrorKey } from './OutboundSenders.ts';
import type { TasksKernelManagerEntry } from './TasksKernel.ts';

export const INBOX_MAX_MESSAGE_PAGE: number = 50;
export const INBOX_MAX_UPLOAD_BYTES: number = 32 * 1024 * 1024;
export const INBOX_MAX_MAIL_ATTACHMENT_BYTES: number = 25 * 1024 * 1024;
export const INBOX_MAX_IMAGE_UPLOAD_BYTES: number = 7.5 * 1024 * 1024;
const INBOX_WIRE_MAX_BYTES: number = 4 * 1024 * 1024;

/** Account and source folder as shown on both the inbox row and its detail header. */
export const INBOX_SOURCE_LABEL_PREFIX: string = 'label:';
export const INBOX_SOURCE_LABELS_FEATURE: string = 'inbox_source_labels';
export const INBOX_NOISE_REVIEW_WINDOW_MS: number = 24 * 60 * 60 * 1000;
export const INBOX_MEANINGFUL_SINCE_MS: number = Date.UTC(2020, 0, 1);

export const INBOX_OPEN_TIERS: string[] = ['action', 'working', 'fyi', 'noise'];
export const INBOX_TIERS: string[] = ['action', 'working', 'fyi', 'noise', 'done'];

export interface InboxSourceOption {
  readonly source: string;
  readonly source_label: string;
  readonly name: string;
}

export interface DecodedInboxMessageFields {
  readonly id: string;
  readonly position: string;
  readonly sender: string;
  readonly mine: boolean;
  readonly text: string;
  readonly state: string;
  readonly privateMessage: boolean;
}

export interface DecodedInboxMailFields {
  readonly accountId: string;
  readonly mailbox: string;
  readonly uid: number;
  readonly messageId: string;
  readonly subject: string;
  readonly from: string;
  readonly to: string;
  readonly date: string;
  readonly text: string;
  readonly html: string;
  readonly attachments: Record<string, Object>[];
}

export interface InboxRowRevisionInput {
  readonly manager: string;
  readonly kind: string;
  readonly session: string;
  readonly data: Record<string, Object>;
}

export interface InboxDraftStorageKeyInput {
  readonly groupId: string;
  readonly manager: string;
  readonly kind: string;
  readonly id: string;
  readonly session: string;
  readonly data: Record<string, Object>;
  readonly currentAccount: string;
}

export interface InboxReferenceDetailInput {
  readonly id: string;
  readonly title: string;
  readonly manager: string;
  readonly kind: string;
  readonly session: string;
  readonly data: Record<string, Object>;
}

export interface InboxReplyRecipientInput {
  readonly isThreadReference: boolean;
  readonly referenceThreadTitle: string;
  readonly referenceThreadId: string;
  readonly rowTitle: string;
  readonly rowData: Record<string, Object>;
  readonly detail: Record<string, Object>;
  readonly mailRecipient: string;
}

export interface InboxReplyDraftPayloadInput {
  readonly text: string;
  readonly targetRevision: string;
  readonly replyTo: string;
  readonly thread: boolean;
  readonly threadRoot: string;
  readonly mentions: readonly OutboundMention[];
}

export interface InboxMessagePagePathInput {
  readonly isGeneric: boolean;
  readonly source: string;
  readonly conversation: string;
  readonly account: string;
  readonly managerId: string;
  readonly root: string;
  readonly before: string;
  readonly start: string;
  readonly topic: boolean;
}

export interface InboxReadFlushPlan {
  readonly ids: string[];
  readonly sentPositions: Record<string, string>;
  readonly position: string;
  readonly positionId: string;
}

export interface InboxRowFilterInput {
  readonly rowTitle: string;
  readonly rowDetail: string;
  readonly rowData: Record<string, Object>;
  readonly kindFilter: string;
  readonly folderFilter: string;
  readonly matchesFolder: boolean;
  readonly sourceFilter: string;
  readonly accountFilter: string;
  readonly query: string;
  readonly mentionLabel: string;
  readonly nowMs: number;
}

export interface InboxHttpErrorInput {
  readonly isHttpFailure: boolean;
  readonly status: number;
  readonly code: string;
  readonly rawBody: string;
  readonly message: string;
  readonly userMessage: string;
  readonly resultPending: boolean;
  readonly resultUnknown: boolean;
}

// ── Private wire helpers matching `models/Wire.ets` semantics ──

function wirePayload(keys: string[], values: Object[]): Record<string, Object> {
  const result: Record<string, Object> = {};
  keys.forEach((key: string, index: number) => { result[key] = values[index]; });
  return result;
}

function wireRecord(value: Object | undefined | null): Record<string, Object> {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function wireParse(raw: string): Record<string, Object> {
  if (raw.length > INBOX_WIRE_MAX_BYTES) throw new Error('response_too_large');
  if (!raw.trim()) return {};
  return wireRecord(JSON.parse(raw) as Object);
}

function wireObject(value: Record<string, Object>, key: string): Record<string, Object> {
  return wireRecord(value[key]);
}

function wireHas(value: Record<string, Object>, key: string): boolean {
  return Object.keys(value).includes(key);
}

function wireText(value: Record<string, Object>, key: string, fallback: string = ''): string {
  const result = value[key];
  return typeof result === 'string' ? result as string : fallback;
}

function wireNumber(value: Record<string, Object>, key: string, fallback: number = 0): number {
  const result = value[key];
  return typeof result === 'number' && Number.isFinite(result as number) ? result as number : fallback;
}

function wireIdentifier(value: Record<string, Object>, key: string): string {
  const result = value[key];
  if (typeof result === 'string') return result as string;
  return typeof result === 'number' && Number.isSafeInteger(result as number) && (result as number) > 0 ? String(result) : '';
}

function wireBool(value: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const result = value[key];
  return typeof result === 'boolean' ? result as boolean : fallback;
}

function wireRows(value: Record<string, Object>, key: string): Record<string, Object>[] {
  const result = value[key];
  if (!Array.isArray(result)) return [];
  return (result as Object[]).map((item: Object) => wireRecord(item));
}

function pathSegment(value: string): string {
  return encodeURIComponent(value);
}

// ── HTML, text, address, email, and mention formatting ──

export function wireMentionsPayload(mentions: readonly OutboundMention[]): Record<string, Object>[] {
  const out: Record<string, Object>[] = [];
  for (let i = 0; i < mentions.length; i++) {
    const entry: Record<string, Object> = {};
    entry['ref'] = mentions[i].ref;
    entry['name'] = mentions[i].name;
    out.push(entry);
  }
  return out;
}

export function inboxJsonNull(): Object {
  return wireParse('{"value":null}')['value'];
}

export function addressLabel(address: Record<string, Object>): string {
  const name = wireText(address, 'name'), email = wireText(address, 'email');
  return name && name !== email ? name + ' <' + email + '>' : email || name;
}

export function htmlToText(html: string): string {
  if (!html) return '';
  return html.replace(/<\s*br\s*\/?\s*>/gi, '\n').replace(/<\s*\/p\s*>/gi, '\n\n')
    .replace(/<\s*\/div\s*>/gi, '\n').replace(/<[^>]*>/g, ' ')
    .replace(/&nbsp;/gi, ' ').replace(/&amp;/gi, '&').replace(/&lt;/gi, '<').replace(/&gt;/gi, '>')
    .replace(/&quot;/gi, '"').replace(/&#39;/gi, "'").replace(/[ \t]+\n/g, '\n').replace(/\n{3,}/g, '\n\n').trim();
}

export function parseAddressField(value: string): Record<string, Object>[] {
  const parts: string[] = []; let start = 0, quoted = false, angle = false;
  for (let index = 0; index < value.length; index++) {
    const char = value[index];
    if (quoted && char === '\\') { index++; continue; }
    if (char === '"' && !angle) { quoted = !quoted; continue; }
    if (quoted) continue;
    if (char === '<') angle = true; else if (char === '>') angle = false;
    else if (!angle && (char === ',' || char === ';' || char === '，' || char === '；')) {
      parts.push(value.slice(start, index));
      start = index + 1;
    }
  }
  parts.push(value.slice(start));
  return parts.map((part: string) => part.trim()).filter((part: string) => !!part).map((part: string) => {
    const left = part.lastIndexOf('<'), right = part.lastIndexOf('>');
    if (left >= 0 && right > left) {
      return wirePayload(['name', 'email'], [part.slice(0, left).trim().replace(/^"|"$/g, ''), part.slice(left + 1, right).trim()]);
    }
    return wirePayload(['name', 'email'], ['', part.trim()]);
  });
}

export function validEmail(value: string): boolean {
  const email = value.trim(), at = email.indexOf('@');
  if (at <= 0 || at !== email.lastIndexOf('@') || /\s/.test(email)) return false;
  const domain = email.slice(at + 1);
  return domain.includes('.') && !domain.startsWith('.') && !domain.endsWith('.');
}

// ── Message, mail, and question decoding ──

export function decodeInboxMessageFields(data: Record<string, Object>): DecodedInboxMessageFields {
  const position = data['position'];
  const sender = wireObject(data, 'sender');
  const privateMessage = wireBool(data, 'private');
  let messageText = wireText(data, 'text');
  if (privateMessage && wireText(data, 'private_text')) messageText = wireText(data, 'private_text');
  if (!messageText) {
    messageText = wireRows(data, 'parts').map((part: Record<string, Object>) => {
      const kind = wireText(part, 'kind');
      return wireText(part, 'text', kind === 'emoji' ? wireText(part, 'key') : '');
    }).join('');
  }
  return {
    id: wireText(data, 'id'),
    position: typeof position === 'string' ? position as string : typeof position === 'number' ? String(position) : '',
    sender: wireText(sender, 'name', wireText(data, 'sender_name')),
    mine: wireBool(data, 'mine', wireBool(data, 'is_mine')),
    text: messageText,
    state: wireText(data, 'state'),
    privateMessage
  };
}

export function decodeInboxMailFields(data: Record<string, Object>): DecodedInboxMailFields {
  return {
    accountId: wireText(data, 'account_id'),
    mailbox: wireText(data, 'mailbox', 'INBOX'),
    uid: wireNumber(data, 'uid'),
    messageId: wireText(data, 'message_id'),
    subject: wireText(data, 'subject'),
    from: addressLabel(wireObject(data, 'from')),
    to: wireRows(data, 'to').map((item: Record<string, Object>) => addressLabel(item)).join(', '),
    date: wireText(data, 'date'),
    text: wireText(data, 'text'),
    html: wireText(data, 'html'),
    attachments: wireRows(data, 'attachments')
  };
}

export function inboxQuestionPreview(request: Record<string, Object>): string {
  const summary = wireText(request, 'summary').trim(), tool = wireText(request, 'tool_name');
  switch (wireText(request, 'kind')) {
    case 'question': return wireText(wireRows(request, 'questions')[0] || {}, 'question') || summary;
    case 'plan': return wireText(request, 'plan').split('\n').map((line: string) => line.trim().replace(/^[#* ]+|[#* ]+$/g, ''))
      .find((line: string) => !!line) || summary;
    case 'permission': {
      if (summary || tool === 'secret_run' || tool === 'secret_handoff') return summary;
      const input = wireObject(request, 'tool_input');
      for (const key of ['command', 'file_path', 'notebook_path', 'description', 'path', 'url', 'query', 'prompt']) {
        const target = wireText(input, key).trim();
        if (target) return target;
      }
      return tool;
    }
    case 'screen': return wireText(wireObject(request, 'dialog'), 'question') || summary;
    case 'elicitation': return wireText(wireObject(request, 'elicitation'), 'message') || summary;
    default: return summary;
  }
}

// ── Query, media, URL, MIME, and position helpers ──

export function numberArray(record: Record<string, Object>, key: string): number[] {
  const value = record[key];
  if (!Array.isArray(value)) return [];
  return (value as Object[]).map((item: Object) => typeof item === 'number' ? item as number : typeof item === 'string' && /^\d+$/.test(item as string) ? Number(item as string) : 0)
    .filter((item: number) => Number.isSafeInteger(item) && item > 0);
}

export function inboxQuery(values: Record<string, string>): string {
  const out: string[] = [];
  Object.keys(values).forEach((key: string) => {
    if (values[key] !== '') out.push(encodeURIComponent(key) + '=' + encodeURIComponent(values[key]));
  });
  return out.length ? '?' + out.join('&') : '';
}

export function managerQuery(managerId: string, values: Record<string, Object> = wirePayload([], [])): string {
  const all: Record<string, string> = {};
  if (managerId) all['manager'] = managerId;
  Object.keys(values).forEach((key: string) => {
    const value = wireText(values, key);
    if (value) all[key] = value;
  });
  return inboxQuery(all);
}

export function safeMessagingMedia(value: string): string {
  if (!value || value.length > 2000 || /[\\\r\n#\u0000-\u001f]/.test(value) || value.startsWith('/') || /^https?:/i.test(value)) return '';
  const queryAt = value.indexOf('?'), pathname = queryAt >= 0 ? value.slice(0, queryAt) : value;
  const tail = queryAt >= 0 ? value.slice(queryAt) : '';
  if (tail.length > 1000 || tail.includes('#') || /[\r\n\u0000-\u001f]/.test(tail)) return '';
  if (/(?:^|[?&])(account|manager)=/i.test(tail)) return '';
  const parts = pathname.split('/');
  if (parts[0] === 'media' && parts.length >= 2) { /* a source media resource */ }
  else if (parts[0] === 'messages' && parts.length >= 4 && parts[2] === 'media') { /* a message media resource */ }
  else return '';
  for (const part of parts) {
    if (!part) return '';
    let decoded = '';
    try { decoded = decodeURIComponent(part); } catch (_) { return ''; }
    if (!decoded || decoded === '.' || decoded === '..' || decoded.includes('/') || decoded.includes('\\')) return '';
  }
  return parts.map((part: string) => encodeURIComponent(decodeURIComponent(part))).join('/') + tail;
}

export function validateLarkMediaKey(media: string): string {
  const key = media.replace(/^media\//, '');
  if (!key || key.length > 2000 || /[\/\\\r\n#\u0000-\u001f]/.test(key) || key.split('/').some((part: string) => part === '.' || part === '..')) {
    return '';
  }
  return key;
}

export function buildMessageMediaPath(
  isGeneric: boolean,
  source: string,
  account: string,
  managerId: string,
  media: string
): string {
  if (isGeneric) {
    const relative = safeMessagingMedia(media);
    if (!relative || /(?:^|[?&])account=/i.test(relative)) return '';
    const queryAt = relative.indexOf('?'), pathname = queryAt >= 0 ? relative.slice(0, queryAt) : relative;
    const tail = queryAt >= 0 ? relative.slice(queryAt) : '';
    const accountQuery = managerQuery(managerId, wirePayload(['account'], [account]));
    const combined = tail ? tail + (accountQuery ? '&' + accountQuery.slice(1) : '') : accountQuery;
    return '/api/v1/messaging/' + pathSegment(source) + '/' + pathname + combined;
  }
  const key = validateLarkMediaKey(media);
  if (!key) return '';
  return '/api/v1/lark/media/' + pathSegment(key) + managerQuery(managerId, wirePayload(['ol_account'], [account]));
}

export function buildInboxMessagePagePath(input: InboxMessagePagePathInput): string {
  const base = input.isGeneric ? '/api/v1/messaging/' + pathSegment(input.source) : '/api/v1/lark';
  const route = input.root ? '/messages/' + pathSegment(input.root) + '/thread' :
    '/conversations/' + pathSegment(input.conversation) + '/messages';
  const query = wirePayload(['limit'], [String(INBOX_MAX_MESSAGE_PAGE)]);
  if (input.before) query['before'] = input.before;
  else if (!input.root && input.start) query['around'] = input.start;
  if (!input.root && input.topic) query['topic'] = '1';
  if (input.account) query[input.isGeneric ? 'account' : 'ol_account'] = input.account;
  return base + route + managerQuery(input.managerId, query);
}

export function extractAttachmentMime(contentType: string): string {
  return contentType.split(';')[0].trim().toLowerCase();
}

export function isValidAttachmentDraft(byteLength: number, name: string, mime: string, kind: string): boolean {
  if (!byteLength || byteLength > INBOX_MAX_UPLOAD_BYTES || !name || !mime) return false;
  if (kind === 'image' && (byteLength > INBOX_MAX_IMAGE_UPLOAD_BYTES || !/^image\/(jpeg|png|webp|gif)$/.test(mime))) return false;
  return true;
}

export function comparePosition(left: string, right: string): number {
  const a = left.replace(/^0+(?=\d)/, ''), b = right.replace(/^0+(?=\d)/, '');
  if (a.length !== b.length) return a.length > b.length ? 1 : -1;
  return a === b ? 0 : a > b ? 1 : -1;
}

// ── Row, source, channel, target revision, and draft helpers ──

export function isDataDone(data: Record<string, Object>): boolean {
  if (wireText(data, 'done_at')) return true;
  return wireText(data, 'now').trim().startsWith('done_');
}

export function isDataWaiting(data: Record<string, Object>): boolean {
  if (isDataDone(data)) return false;
  const rawNow = wireText(data, 'now').trim();
  if (rawNow) return rawNow === 'waiting';
  const suggestion = wireObject(data, 'suggestion');
  if (Object.keys(suggestion).length > 0) return false;
  const handling = wireObject(data, 'handling');
  return wireText(handling, 'state').trim() === 'waiting';
}

export function messagingSource(channel: string): string {
  const value = channel.trim().toLowerCase();
  return value === 'feishu' ? 'lark' : value;
}

export function isTodoReferenceKind(kind: string): boolean {
  return kind === 'todo_source' || kind === 'todo_thread';
}

export function genericConversationFromData(detail: Record<string, Object>, rowData: Record<string, Object>): Record<string, Object> {
  const conversation = wireObject(detail, 'conversation');
  return Object.keys(conversation).length ? conversation : wireObject(rowData, 'conversation');
}

export function itemSourceFromData(rowData: Record<string, Object>, detail: Record<string, Object> = rowData): string {
  const source = wireText(detail, 'source', wireText(rowData, 'source'));
  if (source) return source === 'feishu' ? 'lark' : source;
  if (Object.keys(wireObject(detail, 'mail')).length) return 'mail';
  if (Object.keys(wireObject(detail, 'lark')).length) return 'lark';
  return Object.keys(wireObject(detail, 'connector')).length ? 'connector' : '';
}

export function targetRevisionFromData(row: InboxRowRevisionInput, detail: Record<string, Object>): string {
  const mail = wireObject(detail, 'mail'), target = wireObject(detail, 'reply_target');
  const conversation = wireObject(detail, 'conversation'), lark = wireObject(detail, 'lark');
  const connector = wireObject(detail, 'connector');
  return JSON.stringify([row.manager, wireText(detail, 'source', wireText(row.data, 'source')), wireText(detail, 'account', wireText(row.data, 'account')),
    wireText(mail, 'account_id'), wireText(mail, 'mailbox'), wireIdentifier(target, 'uid'), wireText(target, 'version'),
    wireText(conversation, 'source'), wireText(conversation, 'id'), wireIdentifier(lark, 'feed_id'), wireText(lark, 'thread_kind'),
    wireIdentifier(lark, 'reply_to'), wireText(connector, 'reply_to'), wireBool(connector, 'can_reply'), wireText(row.data, 'version'),
    row.kind, row.session, wireText(row.data, 'channel'), wireText(row.data, 'chat_id'), wireText(row.data, 'message_id'),
    wireText(row.data, 'anchor'), wireText(row.data, 'thread_id'), wireText(row.data, 'root_message_id')]);
}

export function buildInboxDraftStorageKey(input: InboxDraftStorageKeyInput): string {
  const data = input.data, source = itemSourceFromData(data);
  const account = wireText(data, 'account') || input.currentAccount;
  if (isTodoReferenceKind(input.kind)) {
    return 'inbox:reply:todo-reference:' + JSON.stringify([input.groupId, input.manager, input.kind,
      messagingSource(wireText(data, 'channel')), account, wireText(data, 'chat_id', input.id),
      wireText(data, 'message_id', input.kind === 'todo_source' ? input.session : ''),
      wireText(data, 'anchor'), wireText(data, 'thread_id', input.kind === 'todo_thread' ? input.session : '')]);
  }
  return 'inbox:reply:' + JSON.stringify([input.groupId, input.manager, source, account, input.id]);
}

export function buildReferenceDetailPayload(input: InboxReferenceDetailInput): Record<string, Object> {
  const data = input.data, source = messagingSource(wireText(data, 'channel'));
  const conversationId = wireText(data, 'chat_id', input.id), account = wireText(data, 'account');
  const conversation = wirePayload(['source', 'id', 'account', 'name', 'start_position'],
    [source, conversationId, account, conversationId, '']);
  return wirePayload(['id', 'kind', 'source', 'account', 'account_name', 'title', 'manager', 'conversation', 'channel',
    'chat_id', 'message_id', 'anchor', 'thread_id', 'root_message_id'],
  [conversationId, 'message', source, account, wireText(data, 'account_name'), input.title, input.manager, conversation,
    wireText(data, 'channel'), conversationId, wireText(data, 'message_id', input.kind === 'todo_source' ? input.session : ''),
    wireText(data, 'anchor'), wireText(data, 'thread_id', input.kind === 'todo_thread' ? input.session : ''), wireText(data, 'root_message_id')]);
}

export function resolveInboxMailRecipient(
  detail: Record<string, Object>,
  messageFromData: Record<string, Object> | undefined,
  fallbackTitle: string
): string {
  const mail = wireObject(detail, 'mail');
  const from = messageFromData ? messageFromData : wireObject(mail, 'from');
  const value = addressLabel(from);
  return value || wireText(detail, 'sender', fallbackTitle);
}

export function resolveInboxReplyAccountLabel(
  currentIsGeneric: boolean,
  currentAccountName: string,
  detail: Record<string, Object>,
  rowData: Record<string, Object>
): string {
  const mail = wireObject(detail, 'mail'), conversation = genericConversationFromData(detail, rowData);
  if (currentIsGeneric && currentAccountName) return currentAccountName;
  return wireText(detail, 'account_name', wireText(rowData, 'account_name', wireText(mail, 'account_id', wireText(conversation, 'account', wireText(rowData, 'account')))));
}

export function resolveInboxReplyRecipient(input: InboxReplyRecipientInput): string {
  if (input.isThreadReference) return input.referenceThreadTitle || input.referenceThreadId;
  const source = itemSourceFromData(input.rowData, input.detail);
  const lark = wireObject(input.detail, 'lark'), connector = wireObject(input.detail, 'connector');
  if (source === 'mail') return input.mailRecipient;
  if (Object.keys(connector).length) return wireText(connector, 'reply_to', wireText(connector, 'label', input.rowTitle));
  const conversation = genericConversationFromData(input.detail, input.rowData);
  const destination = wireText(conversation, 'name', input.rowTitle);
  const replyTo = wireIdentifier(lark, 'reply_to');
  return replyTo ? destination + ' · ' + replyTo : destination;
}

export function buildInboxReplyDraftPayload(input: InboxReplyDraftPayloadInput): Record<string, Object> {
  const payload = wirePayload(['text', 'target_revision', 'reply_to', 'thread', 'thread_root'],
    [input.text, input.targetRevision, input.replyTo, input.thread, input.threadRoot]);
  if (input.mentions.length > 0) payload['mentions'] = wireMentionsPayload(input.mentions);
  return payload;
}

// ── Source labels, timestamps, tiers, grouping, and filtering ──

export function isMeaningfulInboxTimestamp(value: string | number | undefined | null, nowMs: number = Date.now()): boolean {
  const ms = typeof value === 'number' ? value : typeof value === 'string' ? Date.parse(value.trim()) : Number.NaN;
  return Number.isFinite(ms) && ms >= INBOX_MEANINGFUL_SINCE_MS && ms <= nowMs + 86_400_000;
}

/** #25965 / #26002: Folded noise keeps a 24-hour owner review window before auto-filing. */
export function isFoldedNoiseInReviewWindow(updatedAt: string | number | undefined | null, nowMs: number = Date.now()): boolean {
  const ms = typeof updatedAt === 'number' ? updatedAt : typeof updatedAt === 'string' ? Date.parse(updatedAt.trim()) : Number.NaN;
  if (!isMeaningfulInboxTimestamp(ms, nowMs)) return false;
  return nowMs - ms <= INBOX_NOISE_REVIEW_WINDOW_MS;
}

export function inboxSourceLabelFilter(source: string): string {
  return source.startsWith(INBOX_SOURCE_LABEL_PREFIX) ? source.slice(INBOX_SOURCE_LABEL_PREFIX.length) : '';
}

export function inboxDisplaySourceLabel(data: Record<string, Object>): string {
  const label = wireText(data, 'source_label');
  if (!label) return '';
  return wireText(data, 'source_label_name') || label;
}

export function parseInboxSourceOptions(raw: Object | undefined | null): InboxSourceOption[] {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return [];
  const rec = raw as Record<string, Object>;
  const list = wireRows(rec, 'source_options');
  const out: InboxSourceOption[] = [];
  for (const item of list) {
    const slug = wireText(item, 'source_label');
    if (!slug) continue;
    out.push({
      source: wireText(item, 'source'),
      source_label: slug,
      name: wireText(item, 'name') || slug
    });
  }
  return out;
}

export function collectInboxLabelChoicesFromData(
  rowRecords: readonly Record<string, Object>[],
  options: readonly InboxSourceOption[]
): Map<string, string> {
  const labels = new Map<string, string>();
  for (const data of rowRecords) {
    const slug = wireText(data, 'source_label');
    if (slug) labels.set(slug, wireText(data, 'source_label_name') || slug);
  }
  for (const option of options) {
    if (option.source_label) {
      labels.set(option.source_label, option.name || option.source_label);
    }
  }
  return labels;
}

export function inboxRowSourceLabel(data: Record<string, Object>, source: string): string {
  const account = wireText(data, 'account_name', wireText(data, 'account'));
  const mailbox = wireText(wireObject(data, 'mail'), 'mailbox');
  const label = source + ' · ' + account;
  return mailbox && mailbox.toLowerCase() !== 'inbox' ? label + ' · ' + mailbox : label;
}

export function parseFilterAccountAddresses(result: Record<string, Object>): Record<string, string> {
  const names: Record<string, string> = {};
  for (const value of wireRows(result, 'accounts')) {
    const key = wireText(value, 'id'), address = wireText(value, 'email');
    if (key) names[key] = address || wireText(value, 'name') || key;
  }
  return names;
}

export function resolveInboxSourceName(
  value: string,
  sourceDefinitions: readonly Record<string, Object>[],
  labelDisplayName: string
): string {
  if (labelDisplayName) return labelDisplayName;
  if (value === 'all') return 'all';
  if (value === 'mail') return 'mail';
  if (value === 'lark') return 'inbox_source_lark';
  if (value === 'connector') return 'inbox_source_generic';
  const source = sourceDefinitions.find((item: Record<string, Object>) => wireText(item, 'id') === value);
  return wireText(source || {}, 'name', value);
}

export function resolveInboxAccountName(value: string, rowDataList: readonly Record<string, Object>[]): string {
  if (value === 'all') return 'all';
  const match = rowDataList.find((data: Record<string, Object>) => wireText(data, 'account') === value);
  return match ? wireText(match, 'account_name', value) : value;
}

export function inboxTier(data: Record<string, Object>): string {
  if (wireText(data, 'done_at')) return 'done';
  const status = wireText(data, 'status'), tier = wireText(data, 'tier');
  if (INBOX_OPEN_TIERS.includes(status)) return status;
  return ['action', 'fyi', 'noise'].includes(tier) ? tier : 'action';
}

export function inboxTierLabel(key: string): string {
  if (key === 'action') return 'needs_you';
  if (key === 'working') return 'flow_inbox_progress';
  if (key === 'fyi') return 'flow_inbox_fyi';
  if (key === 'done') return 'phone_inbox_done';
  return key === 'noise' ? 'flow_inbox_collapsed' : key;
}

export function inboxLineKeyFromData(rowKind: string, rowKey: string, rowData: Record<string, Object>): string {
  return rowKind === 'session' ? JSON.stringify([rowKey, wireText(rowData, 'inbox_interaction')]) : rowKey;
}

export function inboxKindMatches(data: Record<string, Object>, kindFilter: string, mentionLabel: string): boolean {
  if (!kindFilter) return true;
  const kind = wireText(data, 'kind');
  if (kindFilter === 'agent') return false;
  if (kind === kindFilter) return true;
  if (kindFilter === 'group') return kind === 'bot';
  return kindFilter === 'mention' && (kind === 'doc' || kind === 'moment' &&
    (wireBool(data, 'mentioned') || !!mentionLabel && wireText(data, 'kind_label') === mentionLabel));
}

export function inboxRowMatchesFilters(input: InboxRowFilterInput): boolean {
  const data = input.rowData;
  const source = itemSourceFromData(data, data);
  const account = wireText(data, 'account');
  if (!inboxKindMatches(data, input.kindFilter, input.mentionLabel)) return false;
  if (input.folderFilter && !input.matchesFolder) return false;
  const selectedLabel = inboxSourceLabelFilter(input.sourceFilter);
  if (selectedLabel) {
    if (wireText(data, 'source_label') !== selectedLabel) return false;
  } else if (input.sourceFilter !== 'all' && source !== input.sourceFilter &&
    !(input.sourceFilter === 'connector' && Object.keys(wireObject(data, 'connector')).length > 0)) {
    return false;
  }
  if (input.accountFilter !== 'all' && account !== input.accountFilter) return false;
  if (input.query && ![
    input.rowTitle,
    input.rowDetail,
    wireText(data, 'sender'),
    wireText(data, 'where'),
    wireText(data, 'preview'),
    wireText(data, 'account_name')
  ].join(' ').toLocaleLowerCase().includes(input.query)) {
    return false;
  }
  const tier = inboxTier(data);
  const rawNoiseAt = wireText(data, 'updated_at') || wireText(data, 'at') || wireText(data, 'created_at');
  if (
    tier === 'noise' &&
    !input.query &&
    Object.keys(wireObject(data, 'suggestion')).length === 0 &&
    isMeaningfulInboxTimestamp(rawNoiseAt, input.nowMs) &&
    !isFoldedNoiseInReviewWindow(rawNoiseAt, input.nowMs)
  ) {
    return false;
  }
  return true;
}

export function inboxSourceGroupFromData(rowKind: string, data: Record<string, Object>): string {
  if (rowKind === 'session') return 'agents';
  const source = itemSourceFromData(data, data), account = wireText(data, 'account');
  if (Object.keys(wireObject(data, 'connector')).length) return 'c:' + account;
  return source === 'mail' ? 'mail:' + account : source || 'inbox';
}

export function inboxSourceGroupOrder(key: string): number {
  if (key === 'agents') return 0;
  if (key === 'lark' || key === 'feishu') return 1;
  if (key.startsWith('mail:')) return 2;
  return 3;
}

// Calendar days keep local midnight boundaries across daylight-saving changes.
export function inboxTimeGroupFromData(rowKind: string, data: Record<string, Object>, now: Date): string {
  if (rowKind === 'session') return 'agents';
  const date = new Date(wireText(data, 'updated_at') || wireText(data, 'at') || wireText(data, 'created_at'));
  const ms = date.getTime();
  if (!Number.isFinite(ms) || ms < INBOX_MEANINGFUL_SINCE_MS) return 'time:month';
  const localDay = (value: Date): number => Date.UTC(value.getFullYear(), value.getMonth(), value.getDate()) / 86400000;
  const days = localDay(now) - localDay(date);
  if (days <= 0) return 'time:today';
  if (days === 1) return 'time:yesterday';
  if (days < 7) return 'time:d:' + date.getFullYear() + '-' + String(date.getMonth() + 1).padStart(2, '0') + '-' + String(date.getDate()).padStart(2, '0');
  return days < 30 ? 'time:week' : 'time:month';
}

export function inboxTimeOrder(key: string): number {
  if (key === 'agents') return 0;
  if (key === 'time:today') return 1;
  if (key === 'time:yesterday') return 2;
  if (key.startsWith('time:d:')) return 3;
  return key === 'time:week' ? 4 : 5;
}

// ── Read flush calculations ──

export function computeInboxReadFlushPlan(
  visibleIds: readonly string[],
  positionsById: Record<string, string>,
  maxBatch: number = 100
): InboxReadFlushPlan {
  const ids = visibleIds.slice(0, maxBatch);
  const sentPositions: Record<string, string> = {};
  let position = '';
  let positionId = '';
  for (const id of ids) {
    const value = positionsById[id] || '';
    sentPositions[id] = value;
    if (value && (!position || comparePosition(value, position) > 0)) {
      position = value;
      positionId = id;
    }
  }
  return { ids, sentPositions, position, positionId };
}

// ── Error mapping helpers ──

export function resolveInboxErrorCode(input: InboxHttpErrorInput): string {
  if (input.isHttpFailure) {
    if (input.resultPending) return 'pending';
    if (input.resultUnknown || isDeliveredUnknown(input.rawBody, false)) return 'result_unknown';
    const senderKey = outboundSenderErrorKey(input.status, input.code, input.rawBody, input.message);
    if (senderKey) return senderKey;
    if (input.code === 'mail_reply_target_changed') return 'mail_reply_target_changed';
    if (input.code === 'account_changed') return 'account_changed';
    if (input.status === 404 || input.status === 405) return 'unsupported';
    if (input.status === 401 || input.status === 403) return 'permission_denied';
  }
  return input.message || 'failed';
}

export function resolveInboxTaskLinkErrorMessage(input: InboxHttpErrorInput): string {
  if (input.isHttpFailure) {
    if (input.resultPending) return 'pending';
    if (input.resultUnknown || isDeliveredUnknown(input.rawBody, false)) return 'result_unknown';

    const isMachineCode = (value: string): boolean => /^[a-z][a-z0-9]*([_-][a-z0-9]+)*$/.test(value);
    let bodyCode = '';
    const raw = (input.rawBody || '').trim();
    if (raw) {
      let parsed: Record<string, Object> = {};
      if (raw.startsWith('{')) {
        try { parsed = wireParse(raw); } catch (_) { parsed = {}; }
      }
      const parsedKeys = Object.keys(parsed);
      if (parsedKeys.length > 0) {
        const bodyUserMsg = wireText(parsed, 'user_message').trim();
        if (bodyUserMsg) return bodyUserMsg;
        const bodyMsg = wireText(parsed, 'message').trim();
        if (bodyMsg) return bodyMsg;
        const bodyErr = wireText(parsed, 'error').trim();
        if (bodyErr) {
          if (!isMachineCode(bodyErr)) return bodyErr;
          bodyCode = bodyErr;
        }
      } else if (!raw.startsWith('<') && !raw.startsWith('{') && raw.length <= 240) {
        return raw;
      }
    }

    const userMsg = (input.userMessage || '').trim();
    if (userMsg && !isMachineCode(userMsg)) return userMsg;

    const code = (bodyCode || input.code || userMsg).trim().toLowerCase();
    if (code === 'task_not_found' || code === 'inbox_item_not_found' || code === 'link_not_found' || code === 'not_found') {
      return 'inbox_linked_task_error_not_found';
    }
    if (code === 'tasks_inbox_unavailable' || code === 'tasks_contracts_unavailable' || code === 'assistant_offline') {
      return 'inbox_linked_task_error_unavailable';
    }
    if (code === 'permission_denied' || code === 'forbidden' || code === 'read_only' || code === 'unauthorized') {
      return 'permission_denied';
    }
    if (code === 'conflict' || code === 'stale' || code === 'already_confirmed' || code === 'already_linked') {
      return 'inbox_linked_task_error_conflict';
    }
    if (code === 'invalid_argument' || code === 'invalid_request' || code === 'bad_request' || code === 'invalid_path') {
      return 'inbox_linked_task_error_invalid';
    }

    if (input.status === 401 || input.status === 403) return 'permission_denied';
    if (input.status === 404) return 'inbox_linked_task_error_not_found';
    if (input.status === 405 || input.status === 501) return 'unsupported';
    if (input.status === 409) return 'inbox_linked_task_error_conflict';
    if (input.status === 400 || input.status === 422) return 'inbox_linked_task_error_invalid';
    if (input.status === 503) return 'inbox_linked_task_error_unavailable';
    return 'failed';
  }
  const msg = (input.message || '').trim();
  return msg || 'failed';
}

// ── Handoff input and roster mapping helpers ──

export function buildHandoffMachineInput(
  id: string,
  title: string,
  manager: string,
  state: string,
  data: Record<string, Object>
): InboxHandoffMachineInput | null {
  const mid = (id || wireText(data, 'id')).trim();
  if (!mid) return null;
  return {
    id: mid,
    title: (title || wireText(data, 'title') || mid).trim(),
    manager: manager || wireText(data, 'manager'),
    online: wireBool(data, 'online', state !== 'offline'),
    pending: wireBool(data, 'pending', false)
  };
}

export function buildHandoffSessionInput(
  machine: string,
  session: string,
  id: string,
  manager: string,
  title: string,
  state: string,
  data: Record<string, Object>
): InboxHandoffSessionInput {
  const caps = wireObject(data, 'capabilities');
  return {
    machine_id: (machine || wireText(data, 'machine_id')).trim(),
    session_id: (session || id || wireText(data, 'session_id')).trim(),
    manager: manager || wireText(data, 'manager'),
    title: (title || wireText(data, 'title')).trim(),
    cwd: wireText(data, 'cwd'),
    updated_at: wireText(data, 'updated_at'),
    activity_at: wireText(data, 'activity_at'),
    assistant: wireBool(data, 'assistant', false),
    is_agent_introduced: wireBool(data, 'is_agent_introduced', false),
    origin: wireText(data, 'origin'),
    deleted: wireBool(data, 'deleted', false),
    archived: wireBool(data, 'archived', false),
    hidden_by_directory: wireBool(data, 'hidden_by_directory', false),
    folded_under: wireText(data, 'folded_under'),
    status: state || wireText(data, 'status'),
    state: state || wireText(data, 'state'),
    stopped: state === 'stopped' || wireText(data, 'status') === 'stopped',
    turn_error_kind: wireText(data, 'turn_error_kind'),
    read_only_reason: wireText(data, 'read_only_reason'),
    capabilities_read: wireHas(caps, 'read') ? wireBool(caps, 'read', true) : undefined,
    capabilities_send: wireHas(caps, 'send') ? wireBool(caps, 'send', true) : undefined,
    capabilities_terminal: wireHas(caps, 'terminal') ? wireBool(caps, 'terminal', false) : undefined,
    capabilities_stop_cause: wireText(caps, 'stop_cause')
  };
}

export function buildTasksKernelRosterEntry(
  id: string,
  state: string,
  data: Record<string, Object>
): TasksKernelManagerEntry {
  return {
    id,
    online: wireHas(data, 'online') ? wireBool(data, 'online', false) : state === 'online',
    tasks_contracts_v1: wireHas(data, 'tasks_contracts_v1') ? wireBool(data, 'tasks_contracts_v1') : undefined,
    tasks_write_routes_v1: wireHas(data, 'tasks_write_routes_v1') ? wireBool(data, 'tasks_write_routes_v1') : undefined,
    tasks_inbox_v1: wireHas(data, 'tasks_inbox_v1') ? wireBool(data, 'tasks_inbox_v1') : undefined
  };
}
