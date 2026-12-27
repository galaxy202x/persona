/**
 * Pure TypeScript Share Card builder for Chat Export PNG Image Export (`#9468`)
 * aligned with `apple/Persona/Views/Chat/ChatExport.swift` & `ChatExportRenderer.swift`.
 * Zero ArkUI dependencies so host Node test suites can import directly.
 */

import type { ChatExportMessageInput, ChatExportOptions } from './ChatExport';
import {
  CHAT_EXPORT_DEFAULT_LIMIT,
  formatExportTimestamp,
  truncateExportText
} from './ChatExport';

export type ChatExportMode = 'markdown' | 'card';
export type ChatExportCardTheme = 'light' | 'dark';

export interface ChatExportCardMessage {
  readonly id: string;
  readonly role: 'user' | 'assistant';
  readonly speaker: string;
  readonly text: string;
  readonly timeLabel: string;
  readonly truncated: boolean;
}

export interface ChatExportCardModel {
  readonly title: string;
  readonly subtitle: string;
  readonly machineName: string;
  readonly modelName: string;
  readonly badgeText: string;
  readonly messages: ChatExportCardMessage[];
  readonly truncatedCount: number;
  readonly omittedMessagesCount: number;
  readonly footerText: string;
}

export interface ChatExportCardOptions extends ChatExportOptions {
  readonly maxMessages?: number;
  readonly footerText?: string;
}

export const CHAT_EXPORT_CARD_MAX_MESSAGES = 24;

export function buildChatExportCard(
  messages: readonly ChatExportMessageInput[],
  options: ChatExportCardOptions = {}
): ChatExportCardModel {
  const title = (options.title || '').trim() || 'Conversation';
  const machineName = (options.machineName || '').trim();
  const modelName = (options.modelName || '').trim();
  const userSpeaker = (options.userSpeaker || '').trim() || 'Me';
  const assistantSpeaker = (options.assistantSpeaker || '').trim() || 'Assistant';
  const includeTimestamps = options.includeTimestamps !== false;
  const limit = options.limit ?? CHAT_EXPORT_DEFAULT_LIMIT;
  const maxMessages = typeof options.maxMessages === 'number' && Number.isFinite(options.maxMessages) && options.maxMessages >= 1
    ? Math.floor(options.maxMessages)
    : CHAT_EXPORT_CARD_MAX_MESSAGES;
  const footerText = (options.footerText || '').trim() || 'Persona';

  const cardMessages: ChatExportCardMessage[] = [];
  const cardTimestamps: number[] = [];

  for (const msg of messages) {
    if (msg.role === 'work') continue;
    const clipped = truncateExportText(msg.text, limit, options.truncatedNotice);
    if (!clipped.text) continue;
    const role: 'user' | 'assistant' = msg.role === 'user' ? 'user' : 'assistant';
    const speaker = (msg.speaker || '').trim() || (role === 'user' ? userSpeaker : assistantSpeaker);
    const formattedAt = formatExportTimestamp(msg.at);
    cardTimestamps.push(formattedAt && typeof msg.at === 'number' ? msg.at : 0);
    cardMessages.push({
      id: msg.id || `msg-${cardMessages.length + 1}`,
      role: role,
      speaker: speaker,
      text: clipped.text,
      timeLabel: includeTimestamps ? formattedAt : '',
      truncated: clipped.truncated
    });
  }

  const startIndex = Math.max(0, cardMessages.length - maxMessages);
  const keptMessages = cardMessages.slice(startIndex);
  const omittedMessagesCount = startIndex;
  let truncatedCount = 0;
  let firstAt = 0;
  let lastAt = 0;
  for (let i = 0; i < keptMessages.length; i++) {
    if (keptMessages[i].truncated) truncatedCount++;
    const at = cardTimestamps[startIndex + i];
    if (at > 0) {
      if (firstAt === 0 || at < firstAt) firstAt = at;
      if (at > lastAt) lastAt = at;
    }
  }
  const badgeParts: string[] = [];
  if (machineName) badgeParts.push(machineName);
  if (modelName) badgeParts.push(modelName);
  const badgeText = badgeParts.join(' · ');

  const subtitleParts: string[] = [];
  if (firstAt > 0) {
    const firstDay = formatExportTimestamp(firstAt).slice(0, 10);
    const lastDay = formatExportTimestamp(lastAt).slice(0, 10);
    if (firstDay && lastDay) {
      subtitleParts.push(firstDay === lastDay ? firstDay : `${firstDay} – ${lastDay}`);
    }
  }
  if (assistantSpeaker && assistantSpeaker !== title) subtitleParts.push(assistantSpeaker);

  return {
    title: title,
    subtitle: subtitleParts.join(' · '),
    machineName: machineName,
    modelName: modelName,
    badgeText: badgeText,
    messages: keptMessages,
    truncatedCount: truncatedCount,
    omittedMessagesCount: omittedMessagesCount,
    footerText: footerText
  };
}
