/**
 * Pure TypeScript Markdown conversation exporter aligned with `apple/Persona/Views/Chat/ChatExport.swift`.
 * Zero ArkUI dependencies so host Node test suites can test formatting and truncation directly.
 */

export const CHAT_EXPORT_DEFAULT_LIMIT = 20000;

export interface ChatExportMessageInput {
  readonly id: string;
  readonly role: string;
  readonly text: string;
  readonly work?: string;
  readonly toolCount?: number;
  readonly thoughtCount?: number;
  readonly at?: number;
  readonly speaker?: string;
}

export interface ChatExportOptions {
  readonly title?: string;
  readonly machineName?: string;
  readonly modelName?: string;
  readonly userSpeaker?: string;
  readonly assistantSpeaker?: string;
  readonly workLabel?: string;
  readonly includeTimestamps?: boolean;
  readonly includeWorkSteps?: boolean;
  readonly limit?: number;
  readonly truncatedNotice?: string;
}

export interface ChatExportResult {
  readonly markdown: string;
  readonly messageCount: number;
  readonly workStepCount: number;
  readonly truncatedCount: number;
}

function pad2(value: number): string {
  return value < 10 ? '0' + String(value) : String(value);
}

/**
 * Formats an epoch timestamp (ms) into a deterministic `YYYY-MM-DD HH:MM` UTC string.
 */
export function formatExportTimestamp(ms: number | undefined): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '';
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) return '';
  const yyyy = date.getUTCFullYear();
  const mm = pad2(date.getUTCMonth() + 1);
  const dd = pad2(date.getUTCDate());
  const hh = pad2(date.getUTCHours());
  const min = pad2(date.getUTCMinutes());
  return `${yyyy}-${mm}-${dd} ${hh}:${min} UTC`;
}

interface OpenFence {
  readonly ch: '`' | '~';
  readonly len: number;
}

function unclosedFenceCloser(text: string): string {
  let open: OpenFence | undefined;
  const lines = text.split('\n');
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    // CommonMark fenced code blocks allow at most 3 leading spaces (4+ is an indented code block).
    let spaces = 0;
    while (spaces < line.length && line.charCodeAt(spaces) === 0x20) spaces++;
    if (spaces > 3) continue;
    const rest = line.slice(spaces);
    if (!open) {
      const ch = rest[0];
      if (ch !== '`' && ch !== '~') continue;
      let len = 0;
      while (len < rest.length && rest[len] === ch) len++;
      if (len < 3) continue;
      const info = rest.slice(len);
      // CommonMark: backtick fence info strings cannot contain backticks.
      if (ch === '`' && info.includes('`')) continue;
      open = { ch, len };
    } else {
      if (rest[0] !== open.ch) continue;
      let len = 0;
      while (len < rest.length && rest[len] === open.ch) len++;
      if (len < open.len) continue;
      let validClose = true;
      for (let j = len; j < rest.length; j++) {
        const c = rest.charCodeAt(j);
        if (c !== 0x20 && c !== 0x09) {
          validClose = false;
          break;
        }
      }
      if (validClose) open = undefined;
    }
  }
  return open ? open.ch.repeat(open.len) : '';
}

function closeUnclosedFence(text: string): string {
  const closer = unclosedFenceCloser(text);
  return closer ? text + '\n' + closer : text;
}

function singleLineLabel(raw: string | undefined, fallback: string = ''): string {
  return (raw || '').replace(/\s*[\r\n]+\s*/g, ' ').trim() || fallback;
}

export function truncateExportText(
  rawText: string,
  limit: number = CHAT_EXPORT_DEFAULT_LIMIT,
  noticeTemplate?: string
): { text: string; truncated: boolean } {
  const normalized = (rawText || '').replace(/\r\n?/g, '\n').trim();
  if (!normalized) return { text: '', truncated: false };
  const effectiveLimit = typeof limit === 'number' && Number.isFinite(limit) && limit > 0
    ? Math.floor(limit)
    : CHAT_EXPORT_DEFAULT_LIMIT;
  const scalars = Array.from(normalized);
  if (scalars.length <= effectiveLimit) {
    return { text: normalized, truncated: false };
  }
  const omitted = scalars.length - effectiveLimit;
  const clipped = closeUnclosedFence(scalars.slice(0, effectiveLimit).join('').trimEnd());
  const notice = (noticeTemplate || '… ({omitted} characters truncated)')
    .replace('{omitted}', String(omitted))
    .replace('{limit}', String(effectiveLimit));
  return {
    text: clipped + '\n\n_' + notice + '_',
    truncated: true
  };
}

/**
 * Formats conversation messages into a clean Markdown document.
 */
export function exportChatToMarkdown(
  messages: readonly ChatExportMessageInput[],
  options: ChatExportOptions = {}
): ChatExportResult {
  const title = singleLineLabel(options.title, 'Conversation');
  const machine = singleLineLabel(options.machineName);
  const model = singleLineLabel(options.modelName);
  const userSpeaker = singleLineLabel(options.userSpeaker, 'Me');
  const assistantSpeaker = singleLineLabel(options.assistantSpeaker, 'Assistant');
  const workLabel = singleLineLabel(options.workLabel, 'Work steps');
  const includeTimestamps = options.includeTimestamps !== false;
  const includeWorkSteps = options.includeWorkSteps === true;
  const limit = options.limit ?? CHAT_EXPORT_DEFAULT_LIMIT;

  const sections: string[] = [];
  const headerLines: string[] = [`# ${title}`];
  const metaParts: string[] = [];
  if (machine) metaParts.push(machine);
  if (model) metaParts.push(model);
  if (metaParts.length > 0) {
    headerLines.push(`> ${metaParts.join(' · ')}`);
  }
  sections.push(headerLines.join('\n\n'));

  let messageCount = 0;
  let workStepCount = 0;
  let truncatedCount = 0;

  for (const msg of messages) {
    if (msg.role === 'work') {
      if (!includeWorkSteps) continue;
      const bodyRaw = (msg.work || msg.text || '').trim();
      const summaryCounts: string[] = [];
      if (msg.toolCount && msg.toolCount > 0) summaryCounts.push(`${msg.toolCount} tools`);
      if (msg.thoughtCount && msg.thoughtCount > 0) summaryCounts.push(`${msg.thoughtCount} thoughts`);
      const content = bodyRaw || summaryCounts.join(' · ');
      if (!content) continue;
      workStepCount++;
      const clipped = truncateExportText(content, limit, options.truncatedNotice);
      if (clipped.truncated) truncatedCount++;
      const body = clipped.truncated ? clipped.text : closeUnclosedFence(clipped.text);
      const stamp = includeTimestamps ? formatExportTimestamp(msg.at) : '';
      const heading = stamp ? `### ${workLabel} · ${stamp}` : `### ${workLabel}`;
      sections.push(`${heading}\n\n${body}`);
      continue;
    }

    const clipped = truncateExportText(msg.text, limit, options.truncatedNotice);
    if (!clipped.text) continue;
    if (clipped.truncated) truncatedCount++;
    messageCount++;
    const body = clipped.truncated ? clipped.text : closeUnclosedFence(clipped.text);

    const speaker = singleLineLabel(msg.speaker, msg.role === 'user' ? userSpeaker : assistantSpeaker);
    const stamp = includeTimestamps ? formatExportTimestamp(msg.at) : '';
    const heading = stamp ? `## ${speaker} · ${stamp}` : `## ${speaker}`;
    sections.push(`${heading}\n\n${body}`);
  }

  return {
    markdown: sections.join('\n\n---\n\n'),
    messageCount: messageCount,
    workStepCount: workStepCount,
    truncatedCount: truncatedCount
  };
}
