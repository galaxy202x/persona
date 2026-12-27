import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ts') ? specifier : specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const {
  buildChatExportCard,
  CHAT_EXPORT_CARD_MAX_MESSAGES
} = await import('../entry/src/main/ets/core/ChatExportCard.ts');

test('buildChatExportCard scopes truncatedCount and subtitle date span to kept messages', () => {
  const card = buildChatExportCard(
    [
      { id: 'old-1', role: 'user', text: 'A'.repeat(40), at: Date.UTC(2026, 0, 1, 9, 0) },
      { id: 'old-2', role: 'assistant', text: 'Old reply', at: Date.UTC(2026, 0, 2, 9, 0) },
      { id: 'keep-1', role: 'user', text: 'Short kept', at: Date.UTC(2026, 11, 27, 8, 0) },
      { id: 'keep-2', role: 'assistant', text: 'Still short', at: Date.UTC(2026, 11, 27, 8, 5) }
    ],
    { title: 'Weekly Sync', assistantSpeaker: 'Persona', maxMessages: 2, limit: 20 }
  );

  assert.equal(card.messages.length, 2);
  assert.equal(card.omittedMessagesCount, 2);
  assert.equal(card.truncatedCount, 0);
  assert.equal(card.subtitle, '2026-12-27 · Persona');
});

test('buildChatExportCard falls back to CHAT_EXPORT_CARD_MAX_MESSAGES for sub-1 or non-finite maxMessages', () => {
  const many = Array.from({ length: CHAT_EXPORT_CARD_MAX_MESSAGES + 4 }, (_, idx) => ({
    id: `m-${idx}`,
    role: idx % 2 === 0 ? 'user' : 'assistant',
    text: `Message ${idx}`
  }));

  for (const invalidMax of [0.5, 0.99, Number.POSITIVE_INFINITY, Number.NaN, 0, -3]) {
    const card = buildChatExportCard(many, { title: 'Long thread', maxMessages: invalidMax });
    assert.equal(card.messages.length, CHAT_EXPORT_CARD_MAX_MESSAGES, `maxMessages=${String(invalidMax)}`);
    assert.equal(card.omittedMessagesCount, 4, `maxMessages=${String(invalidMax)}`);
  }
});

test('buildChatExportCard ignores out-of-range finite timestamps when formatting subtitle', () => {
  const card = buildChatExportCard(
    [{ id: '1', role: 'assistant', text: 'Hello', at: 1e20 }],
    { title: 'Card Title', assistantSpeaker: 'Persona' }
  );

  assert.equal(card.messages[0].timeLabel, '');
  assert.equal(card.subtitle, 'Persona');
});
