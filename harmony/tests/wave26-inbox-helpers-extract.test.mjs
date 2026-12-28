import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  addressLabel,
  buildHandoffMachineInput,
  buildHandoffSessionInput,
  buildInboxDraftStorageKey,
  buildInboxMessagePagePath,
  buildInboxReplyDraftPayload,
  buildMessageMediaPath,
  buildReferenceDetailPayload,
  buildTasksKernelRosterEntry,
  collectInboxLabelChoicesFromData,
  comparePosition,
  computeInboxReadFlushPlan,
  decodeInboxMailFields,
  decodeInboxMessageFields,
  extractAttachmentMime,
  genericConversationFromData,
  htmlToText,
  INBOX_MAX_IMAGE_UPLOAD_BYTES,
  INBOX_MAX_MAIL_ATTACHMENT_BYTES,
  INBOX_MAX_MESSAGE_PAGE,
  INBOX_MAX_UPLOAD_BYTES,
  INBOX_MEANINGFUL_SINCE_MS,
  INBOX_NOISE_REVIEW_WINDOW_MS,
  INBOX_OPEN_TIERS,
  INBOX_SOURCE_LABEL_PREFIX,
  INBOX_SOURCE_LABELS_FEATURE,
  INBOX_TIERS,
  inboxDisplaySourceLabel,
  inboxJsonNull,
  inboxKindMatches,
  inboxLineKeyFromData,
  inboxQuery,
  inboxQuestionPreview,
  inboxRowMatchesFilters,
  inboxRowSourceLabel,
  inboxSourceGroupFromData,
  inboxSourceGroupOrder,
  inboxSourceLabelFilter,
  inboxTier,
  inboxTierLabel,
  inboxTimeGroupFromData,
  inboxTimeOrder,
  isDataDone,
  isDataWaiting,
  isFoldedNoiseInReviewWindow,
  isMeaningfulInboxTimestamp,
  isTodoReferenceKind,
  isValidAttachmentDraft,
  itemSourceFromData,
  managerQuery,
  messagingSource,
  numberArray,
  parseAddressField,
  parseFilterAccountAddresses,
  parseInboxSourceOptions,
  resolveInboxAccountName,
  resolveInboxErrorCode,
  resolveInboxMailRecipient,
  resolveInboxReplyAccountLabel,
  resolveInboxReplyRecipient,
  resolveInboxSourceName,
  resolveInboxTaskLinkErrorMessage,
  safeMessagingMedia,
  targetRevisionFromData,
  validEmail,
  validateLarkMediaKey,
  wireMentionsPayload
} from '../entry/src/main/ets/core/InboxMessageHelpers.ts';

test('htmlToText strips markup, decodes entities, preserves line breaks, CJK/emoji, CRLF, and malformed entities', () => {
  assert.equal(htmlToText(''), '');
  assert.equal(htmlToText('<p>Hello&nbsp;&amp;&lt;World&gt;&quot;ok&#39;</p><div>Line&nbsp;2<br />Line 3</div>'), 'Hello &<World>"ok\'\n\n Line 2\nLine 3');
  assert.equal(htmlToText('<p>你好 🌍</p>\r\n<br><br><br><br><p>结束</p>'), '你好 🌍\n\n\r\n\n 结束');
  assert.equal(htmlToText('<p>Bad &amp;amp; &unknown; &#999; &nbsp &lt</p>'), 'Bad &amp; &unknown; &#999; &nbsp &lt');
  assert.equal(htmlToText('<div class="a">A</div>   \n\n\n\n  <p>B</p>'), 'A\n\n   B');
  assert.equal(htmlToText('<span>unclosed'), 'unclosed');
  assert.equal(htmlToText('<span unclosed'), '<span unclosed');
  const longText = '长文本🚀'.repeat(2000);
  assert.equal(htmlToText(`<p>${longText}</p>`), longText);
});

test('addressLabel, parseAddressField, validEmail, wireMentionsPayload, and inboxJsonNull', () => {
  assert.equal(addressLabel({ name: 'Alice', email: 'a@example.com' }), 'Alice <a@example.com>');
  assert.equal(addressLabel({ name: 'a@example.com', email: 'a@example.com' }), 'a@example.com');
  assert.equal(addressLabel({ name: 'NoEmail' }), 'NoEmail <>');
  assert.equal(addressLabel({}), '');

  assert.deepEqual(
    parseAddressField('"Doe, \\"Alice\\"" <alice@example.com>, bob@example.org；"张, 三" <zhang@example.cn>， ; '),
    [
      { name: 'Doe, \\"Alice\\"', email: 'alice@example.com' },
      { name: '', email: 'bob@example.org' },
      { name: '张, 三', email: 'zhang@example.cn' }
    ]
  );
  assert.deepEqual(parseAddressField(''), []);
  assert.deepEqual(parseAddressField('  plain@example.com  '), [{ name: '', email: 'plain@example.com' }]);
  assert.deepEqual(parseAddressField('Name <a,b@example.com>'), [{ name: 'Name', email: 'a,b@example.com' }]);

  assert.equal(validEmail('alice@example.com'), true);
  assert.equal(validEmail('  a+b@sub.example.co  '), true);
  assert.equal(validEmail('missing-at.example.com'), false);
  assert.equal(validEmail('@example.com'), false);
  assert.equal(validEmail('a@b@example.com'), false);
  assert.equal(validEmail('a b@example.com'), false);
  assert.equal(validEmail('a@.example.com'), false);
  assert.equal(validEmail('a@example.com.'), false);
  assert.equal(validEmail('a@localhost'), false);

  assert.deepEqual(wireMentionsPayload([{ ref: 'u1', name: '张三' }]), [{ ref: 'u1', name: '张三' }]);
  assert.equal(inboxJsonNull(), null);
});

test('decodeInboxMessageFields, decodeInboxMailFields, and inboxQuestionPreview', () => {
  const priv = decodeInboxMessageFields({
    id: 'm1',
    position: 42,
    sender: { name: 'Bot' },
    sender_name: 'Fallback',
    is_mine: true,
    text: 'public',
    private: true,
    private_text: 'secret 你好',
    state: 'sent'
  });
  assert.deepEqual(priv, {
    id: 'm1',
    position: '42',
    sender: 'Bot',
    mine: true,
    text: 'secret 你好',
    state: 'sent',
    privateMessage: true
  });

  const partsMsg = decodeInboxMessageFields({
    id: 'm2',
    position: '999999999999999999999999',
    sender_name: 'Alice',
    mine: false,
    parts: [
      { kind: 'text', text: 'Hi ' },
      { kind: 'emoji', key: 'wave' },
      { kind: 'emoji', text: '👋' },
      { kind: 'other' }
    ]
  });
  assert.equal(partsMsg.position, '999999999999999999999999');
  assert.equal(partsMsg.sender, 'Alice');
  assert.equal(partsMsg.text, 'Hi wave👋');

  const mail = decodeInboxMailFields({
    account_id: 'acc-1',
    uid: 7,
    message_id: 'mid-7',
    subject: 'Re: 测试',
    from: { name: 'Alice', email: 'a@example.com' },
    to: [{ name: 'Bob', email: 'b@example.com' }, { email: 'c@example.com' }],
    date: '2026-12-28T00:00:00Z',
    html: '<p>Hello</p>',
    attachments: [{ id: 'att1' }]
  });
  assert.equal(mail.mailbox, 'INBOX');
  assert.equal(mail.from, 'Alice <a@example.com>');
  assert.equal(mail.to, 'Bob <b@example.com>, c@example.com');
  assert.deepEqual(mail.attachments, [{ id: 'att1' }]);

  assert.equal(inboxQuestionPreview({ kind: 'question', questions: [{ question: 'Pick one?' }], summary: 's' }), 'Pick one?');
  assert.equal(inboxQuestionPreview({ kind: 'plan', plan: '\n# **Step 1** #\nStep 2', summary: 's' }), 'Step 1');
  assert.equal(inboxQuestionPreview({ kind: 'permission', tool_name: 'secret_run', summary: '', tool_input: { command: 'rm' } }), '');
  assert.equal(inboxQuestionPreview({ kind: 'permission', tool_name: 'bash', tool_input: { path: '/tmp/a', url: 'https://x' } }), '/tmp/a');
  assert.equal(inboxQuestionPreview({ kind: 'permission', tool_name: 'custom_tool', tool_input: {} }), 'custom_tool');
  assert.equal(inboxQuestionPreview({ kind: 'screen', dialog: { question: 'Confirm?' }, summary: 's' }), 'Confirm?');
  assert.equal(inboxQuestionPreview({ kind: 'elicitation', elicitation: { message: 'Enter token' }, summary: 's' }), 'Enter token');
  assert.equal(inboxQuestionPreview({ kind: 'other', summary: '  Summary text  ' }), 'Summary text');
});

test('query, media sanitization, message-page path, MIME, attachment validation, and comparePosition', () => {
  assert.deepEqual(numberArray({ uids: [1, '2', 0, -5, 'abc', 1.5, Number.MAX_SAFE_INTEGER + 10] }, 'uids'), [1, 2]);
  assert.deepEqual(numberArray({}, 'uids'), []);

  assert.equal(inboxQuery({}), '');
  assert.equal(inboxQuery({ a: '1 2', b: '', c: '你好' }), '?a=1%202&c=%E4%BD%A0%E5%A5%BD');
  assert.equal(managerQuery('mgr/1', { source: 'mail', empty: '' }), '?manager=mgr%2F1&source=mail');
  assert.equal(managerQuery(''), '');

  assert.equal(safeMessagingMedia('media/file 1.png?size=thumb'), 'media/file%201.png?size=thumb');
  assert.equal(safeMessagingMedia('messages/m1/media/att%202.pdf'), 'messages/m1/media/att%202.pdf');
  assert.equal(safeMessagingMedia(''), '');
  assert.equal(safeMessagingMedia('/media/root.png'), '');
  assert.equal(safeMessagingMedia('https://evil.example/media/x.png'), '');
  assert.equal(safeMessagingMedia('media/%2e%2e/secret'), '');
  assert.equal(safeMessagingMedia('media/a\\b'), '');
  assert.equal(safeMessagingMedia('media/a\r\nb'), '');
  assert.equal(safeMessagingMedia('media/a#frag'), '');
  assert.equal(safeMessagingMedia('media/a?account=other'), '');
  assert.equal(safeMessagingMedia('media/a?manager=other'), '');
  assert.equal(safeMessagingMedia('other/a'), '');
  assert.equal(safeMessagingMedia('media/a?x=' + '1'.repeat(1001)), '');
  assert.equal(safeMessagingMedia('media/' + 'a'.repeat(2000)), '');

  assert.equal(validateLarkMediaKey('media/img_123'), 'img_123');
  assert.equal(validateLarkMediaKey('media/a/b'), '');
  assert.equal(validateLarkMediaKey('media/..'), '');
  assert.equal(validateLarkMediaKey('media/a\u0000b'), '');
  assert.equal(validateLarkMediaKey('media/'), '');

  assert.equal(
    buildMessageMediaPath(true, 'slack', 'acc 1', 'm1', 'media/pic.png?w=64'),
    '/api/v1/messaging/slack/media/pic.png?w=64&manager=m1&account=acc%201'
  );
  assert.equal(buildMessageMediaPath(true, 'slack', 'acc', 'm1', 'https://bad/media/pic.png'), '');
  assert.equal(
    buildMessageMediaPath(false, 'lark', 'ol1', 'm1', 'media/img_9'),
    '/api/v1/lark/media/img_9?manager=m1&ol_account=ol1'
  );
  assert.equal(buildMessageMediaPath(false, 'lark', 'ol1', 'm1', 'media/../bad'), '');

  assert.equal(
    buildInboxMessagePagePath({
      isGeneric: true, source: 'slack', conversation: 'c1', account: 'a1', managerId: 'm1',
      root: '', before: '', start: '100', topic: true
    }),
    `/api/v1/messaging/slack/conversations/c1/messages?manager=m1&limit=${INBOX_MAX_MESSAGE_PAGE}&around=100&topic=1&account=a1`
  );
  assert.equal(
    buildInboxMessagePagePath({
      isGeneric: false, source: 'lark', conversation: 'c1', account: 'ol1', managerId: 'm1',
      root: 'r1', before: 'cur', start: '100', topic: true
    }),
    `/api/v1/lark/messages/r1/thread?manager=m1&limit=${INBOX_MAX_MESSAGE_PAGE}&before=cur&ol_account=ol1`
  );

  assert.equal(extractAttachmentMime('Image/PNG; charset=utf-8'), 'image/png');
  assert.equal(isValidAttachmentDraft(1024, 'a.png', 'image/png', 'image'), true);
  assert.equal(isValidAttachmentDraft(0, 'a.png', 'image/png', 'image'), false);
  assert.equal(isValidAttachmentDraft(INBOX_MAX_IMAGE_UPLOAD_BYTES + 1, 'a.png', 'image/png', 'image'), false);
  assert.equal(isValidAttachmentDraft(100, 'a.svg', 'image/svg+xml', 'image'), false);
  assert.equal(isValidAttachmentDraft(INBOX_MAX_UPLOAD_BYTES, 'a.bin', 'application/octet-stream', 'file'), true);
  assert.equal(isValidAttachmentDraft(INBOX_MAX_UPLOAD_BYTES + 1, 'a.bin', 'application/octet-stream', 'file'), false);
  assert.equal(INBOX_MAX_MAIL_ATTACHMENT_BYTES, 25 * 1024 * 1024);

  assert.equal(comparePosition('0009', '9'), 0);
  assert.equal(comparePosition('9', '10'), -1);
  assert.equal(comparePosition('99999999999999999999999999', '99999999999999999999999998'), 1);
  assert.equal(comparePosition('00100', '20'), 1);
});

test('source/target normalization, draft keys, recipient labels, timestamps, tiers, grouping, and filters', () => {
  assert.equal(isDataDone({ done_at: '2026-12-28T00:00:00Z' }), true);
  assert.equal(isDataDone({ now: 'done_replied' }), true);
  assert.equal(isDataDone({ now: 'waiting' }), false);

  assert.equal(isDataWaiting({ now: 'waiting' }), true);
  assert.equal(isDataWaiting({ now: 'done_ok' }), false);
  assert.equal(isDataWaiting({ now: 'ready', handling: { state: 'waiting' } }), false);
  assert.equal(isDataWaiting({ suggestion: { text: 'hi' }, handling: { state: 'waiting' } }), false);
  assert.equal(isDataWaiting({ handling: { state: 'waiting' } }), true);

  assert.equal(messagingSource('  Feishu '), 'lark');
  assert.equal(messagingSource('Slack'), 'slack');
  assert.equal(isTodoReferenceKind('todo_source'), true);
  assert.equal(isTodoReferenceKind('todo_thread'), true);
  assert.equal(isTodoReferenceKind('inbox'), false);

  assert.deepEqual(genericConversationFromData({ conversation: { id: 'c1' } }, { conversation: { id: 'c0' } }), { id: 'c1' });
  assert.deepEqual(genericConversationFromData({}, { conversation: { id: 'c0' } }), { id: 'c0' });
  assert.equal(itemSourceFromData({ source: 'feishu' }), 'lark');
  assert.equal(itemSourceFromData({}, { mail: { uid: 1 } }), 'mail');
  assert.equal(itemSourceFromData({}, { lark: { feed_id: 'f' } }), 'lark');
  assert.equal(itemSourceFromData({}, { connector: { reply_to: 'r' } }), 'connector');
  assert.equal(itemSourceFromData({}, {}), '');

  const rev1 = targetRevisionFromData(
    { manager: 'm1', kind: 'inbox', session: '', data: { source: 'mail', account: 'a1', version: 'v1' } },
    { mail: { account_id: 'a1', mailbox: 'INBOX' }, reply_target: { uid: 5, version: 'tv1' } }
  );
  const rev2 = targetRevisionFromData(
    { manager: 'm1', kind: 'inbox', session: '', data: { source: 'mail', account: 'a1', version: 'v2' } },
    { mail: { account_id: 'a1', mailbox: 'INBOX' }, reply_target: { uid: 5, version: 'tv1' } }
  );
  assert.notEqual(rev1, rev2);

  assert.equal(
    buildInboxDraftStorageKey({ groupId: 'g1', manager: 'm1', kind: 'inbox', id: 'i1', session: '', data: { source: 'mail', account: 'a1' }, currentAccount: '' }),
    'inbox:reply:["g1","m1","mail","a1","i1"]'
  );
  assert.equal(
    buildInboxDraftStorageKey({ groupId: 'g1', manager: 'm1', kind: 'todo_thread', id: 'chat1', session: 'thr1', data: { channel: 'feishu' }, currentAccount: 'accX' }),
    'inbox:reply:todo-reference:["g1","m1","todo_thread","lark","accX","chat1","","","thr1"]'
  );

  const ref = buildReferenceDetailPayload({ id: 'c1', title: 'T', manager: 'm1', kind: 'todo_source', session: 'msg1', data: { channel: 'feishu', account_name: 'Work' } });
  assert.equal(ref.source, 'lark');
  assert.equal(ref.message_id, 'msg1');
  assert.equal(resolveInboxMailRecipient({ mail: { from: { name: 'A', email: 'a@b.co' } } }, undefined, 'F'), 'A <a@b.co>');
  assert.equal(resolveInboxMailRecipient({ sender: 'S' }, { email: '' }, 'F'), 'S');
  assert.equal(resolveInboxReplyAccountLabel(true, 'Slack Work', { account_name: 'Old' }, {}), 'Slack Work');
  assert.equal(resolveInboxReplyRecipient({
    isThreadReference: false, referenceThreadTitle: '', referenceThreadId: '',
    rowTitle: 'Chat', rowData: {}, detail: { lark: { reply_to: 123 }, conversation: { name: 'Group' } }, mailRecipient: ''
  }), 'Group · 123');
  assert.deepEqual(
    buildInboxReplyDraftPayload({
      text: 'hi', targetRevision: 'r1', replyTo: 'm1', thread: true, threadRoot: 'root',
      mentions: [{ ref: 'u1', name: 'A' }]
    }),
    { text: 'hi', target_revision: 'r1', reply_to: 'm1', thread: true, thread_root: 'root', mentions: [{ ref: 'u1', name: 'A' }] }
  );
  assert.deepEqual(
    buildInboxReplyDraftPayload({
      text: '', targetRevision: 'r1', replyTo: 'm1', thread: false, threadRoot: '',
      mentions: []
    }),
    { text: '', target_revision: 'r1', reply_to: 'm1', thread: false, thread_root: '' }
  );

  const nowMs = Date.UTC(2026, 11, 28, 12, 0, 0);
  assert.equal(INBOX_SOURCE_LABEL_PREFIX, 'label:');
  assert.equal(INBOX_SOURCE_LABELS_FEATURE, 'inbox_source_labels');
  assert.equal(INBOX_MEANINGFUL_SINCE_MS, Date.UTC(2020, 0, 1));
  assert.equal(isMeaningfulInboxTimestamp(nowMs, nowMs), true);
  assert.equal(isMeaningfulInboxTimestamp('2019-12-31T23:59:59Z', nowMs), false);
  assert.equal(isMeaningfulInboxTimestamp(nowMs + 86_400_001, nowMs), false);
  assert.equal(isFoldedNoiseInReviewWindow(nowMs - INBOX_NOISE_REVIEW_WINDOW_MS, nowMs), true);
  assert.equal(isFoldedNoiseInReviewWindow(nowMs - INBOX_NOISE_REVIEW_WINDOW_MS - 1, nowMs), false);
  assert.equal(isFoldedNoiseInReviewWindow('bad-date', nowMs), false);

  assert.equal(inboxSourceLabelFilter('label:vip'), 'vip');
  assert.equal(inboxSourceLabelFilter('mail'), '');
  assert.equal(inboxDisplaySourceLabel({ source_label: 'vip', source_label_name: 'VIP' }), 'VIP');
  assert.equal(inboxDisplaySourceLabel({ source_label: 'vip' }), 'vip');
  assert.deepEqual(
    parseInboxSourceOptions({ source_options: [{ source: 'mail', source_label: 'work', name: 'Work' }, { source: 'mail' }] }),
    [{ source: 'mail', source_label: 'work', name: 'Work' }]
  );
  const labels = collectInboxLabelChoicesFromData(
    [{ source_label: 'vip', source_label_name: 'Old' }],
    [{ source: 'mail', source_label: 'vip', name: 'VIP New' }]
  );
  assert.equal(labels.get('vip'), 'VIP New');
  assert.equal(inboxRowSourceLabel({ account_name: 'me@x.co', mail: { mailbox: 'INBOX' } }, 'mail'), 'mail · me@x.co');
  assert.equal(inboxRowSourceLabel({ account: 'a1', mail: { mailbox: 'Archive' } }, 'mail'), 'mail · a1 · Archive');

  assert.deepEqual(parseFilterAccountAddresses({ accounts: [{ id: 'a1', email: 'a@x.co' }, { id: 'a2', name: 'Two' }, { id: 'a3' }] }), {
    a1: 'a@x.co', a2: 'Two', a3: 'a3'
  });
  assert.equal(resolveInboxSourceName('label:vip', [], 'VIP'), 'VIP');
  assert.equal(resolveInboxSourceName('custom', [{ id: 'custom', name: 'Custom Src' }], ''), 'Custom Src');
  assert.equal(resolveInboxAccountName('a1', [{ account: 'a1', account_name: 'Work' }]), 'Work');

  assert.deepEqual(INBOX_OPEN_TIERS, ['action', 'working', 'fyi', 'noise']);
  assert.deepEqual(INBOX_TIERS, ['action', 'working', 'fyi', 'noise', 'done']);
  assert.equal(inboxTier({ done_at: '2026-12-28T00:00:00Z', status: 'working' }), 'done');
  assert.equal(inboxTier({ status: 'working', tier: 'noise' }), 'working');
  assert.equal(inboxTier({ tier: 'fyi' }), 'fyi');
  assert.equal(inboxTier({}), 'action');
  assert.equal(inboxTierLabel('noise'), 'flow_inbox_collapsed');
  assert.equal(inboxLineKeyFromData('session', 'rk', { inbox_interaction: 'int1' }), '["rk","int1"]');
  assert.equal(inboxLineKeyFromData('inbox', 'rk', {}), 'rk');

  assert.equal(inboxKindMatches({ kind: 'bot' }, 'group', ''), true);
  assert.equal(inboxKindMatches({ kind: 'moment', kind_label: 'Mentioned' }, 'mention', 'Mentioned'), true);
  assert.equal(inboxKindMatches({ kind: 'dm' }, 'agent', ''), false);

  assert.equal(inboxRowMatchesFilters({
    rowTitle: '你好', rowDetail: 'detail', rowData: { source: 'mail', account: 'a1', tier: 'noise', updated_at: new Date(nowMs - INBOX_NOISE_REVIEW_WINDOW_MS - 5000).toISOString() },
    kindFilter: '', folderFilter: '', matchesFolder: true,
    sourceFilter: 'all', accountFilter: 'all', query: '', mentionLabel: '', nowMs
  }), false);
  assert.equal(inboxRowMatchesFilters({
    rowTitle: '你好', rowDetail: 'detail', rowData: { source: 'mail', account: 'a1', tier: 'noise', updated_at: new Date(nowMs - INBOX_NOISE_REVIEW_WINDOW_MS - 5000).toISOString() },
    kindFilter: '', folderFilter: '', matchesFolder: true,
    sourceFilter: 'all', accountFilter: 'all', query: '你好', mentionLabel: '', nowMs
  }), true);

  assert.equal(inboxSourceGroupFromData('session', {}), 'agents');
  assert.equal(inboxSourceGroupFromData('inbox', { connector: { id: 'gh' }, account: 'a1' }), 'c:a1');
  assert.equal(inboxSourceGroupFromData('inbox', { source: 'mail', account: 'a1' }), 'mail:a1');
  assert.equal(inboxSourceGroupOrder('agents'), 0);
  assert.equal(inboxSourceGroupOrder('feishu'), 1);
  assert.equal(inboxSourceGroupOrder('mail:a1'), 2);
  assert.equal(inboxSourceGroupOrder('c:a1'), 3);

  const now = new Date(2026, 11, 28, 12, 0, 0);
  assert.equal(inboxTimeGroupFromData('session', {}, now), 'agents');
  assert.equal(inboxTimeGroupFromData('inbox', { updated_at: new Date(2026, 11, 28, 0, 5, 0).toISOString() }, now), 'time:today');
  assert.equal(inboxTimeGroupFromData('inbox', { updated_at: new Date(2026, 11, 27, 23, 55, 0).toISOString() }, now), 'time:yesterday');
  assert.equal(inboxTimeGroupFromData('inbox', { updated_at: new Date(2026, 11, 25, 10, 0, 0).toISOString() }, now), 'time:d:2026-12-25');
  assert.equal(inboxTimeGroupFromData('inbox', { updated_at: new Date(2026, 11, 10, 10, 0, 0).toISOString() }, now), 'time:week');
  assert.equal(inboxTimeGroupFromData('inbox', { updated_at: '2019-01-01T00:00:00Z' }, now), 'time:month');
  assert.equal(inboxTimeOrder('time:d:2026-12-25'), 3);
});

test('read flush plan, error mappers, handoff inputs, and roster entry', () => {
  const plan = computeInboxReadFlushPlan(['a', 'b', 'c', 'd'], { a: '9', b: '', c: '100000000000000000001', d: '999' }, 3);
  assert.deepEqual(plan.ids, ['a', 'b', 'c']);
  assert.equal(plan.position, '100000000000000000001');
  assert.equal(plan.positionId, 'c');

  const baseErr = {
    isHttpFailure: true, status: 500, code: '', rawBody: '', message: '', userMessage: '', resultPending: false, resultUnknown: false
  };
  assert.equal(resolveInboxErrorCode({ ...baseErr, resultPending: true }), 'pending');
  assert.equal(resolveInboxErrorCode({ ...baseErr, rawBody: '{"delivered":"unknown"}' }), 'result_unknown');
  assert.equal(resolveInboxErrorCode({ ...baseErr, status: 409, code: 'mail_reply_target_changed' }), 'mail_reply_target_changed');
  assert.equal(resolveInboxErrorCode({ ...baseErr, status: 404 }), 'unsupported');
  assert.equal(resolveInboxErrorCode({ ...baseErr, status: 403 }), 'permission_denied');
  assert.equal(resolveInboxErrorCode({ ...baseErr, isHttpFailure: false, message: 'scope_changed' }), 'scope_changed');
  assert.equal(resolveInboxErrorCode({ ...baseErr, isHttpFailure: false, message: '' }), 'failed');

  assert.equal(resolveInboxTaskLinkErrorMessage({ ...baseErr, rawBody: '{"user_message":"Readable error"}' }), 'Readable error');
  assert.equal(resolveInboxTaskLinkErrorMessage({ ...baseErr, rawBody: '{"error":"task_not_found"}' }), 'inbox_linked_task_error_not_found');
  assert.equal(resolveInboxTaskLinkErrorMessage({ ...baseErr, rawBody: '<html>502</html>', status: 503 }), 'inbox_linked_task_error_unavailable');
  assert.equal(resolveInboxTaskLinkErrorMessage({ ...baseErr, rawBody: 'Plain failure message' }), 'Plain failure message');
  assert.equal(resolveInboxTaskLinkErrorMessage({ ...baseErr, rawBody: 'x'.repeat(241), status: 409 }), 'inbox_linked_task_error_conflict');
  assert.equal(
    resolveInboxTaskLinkErrorMessage({
      ...baseErr,
      rawBody: '{"user_message":"' + 'x'.repeat(4 * 1024 * 1024 + 64) + '"}',
      status: 422
    }),
    'inbox_linked_task_error_invalid'
  );
  assert.equal(resolveInboxTaskLinkErrorMessage({ ...baseErr, isHttpFailure: false, message: '  boom  ' }), 'boom');

  assert.equal(buildHandoffMachineInput('', '', '', 'online', {}), null);
  assert.deepEqual(buildHandoffMachineInput('m1', 'Mac Studio', 'mgr', 'offline', {}), {
    id: 'm1', title: 'Mac Studio', manager: 'mgr', online: false, pending: false
  });
  const sess = buildHandoffSessionInput('mac1', 's1', 'id1', 'mgr', 'Title', 'stopped', {
    capabilities: { read: false, stop_cause: 'manual' }
  });
  assert.equal(sess.stopped, true);
  assert.equal(sess.capabilities_read, false);
  assert.equal(sess.capabilities_send, undefined);
  assert.equal(sess.capabilities_stop_cause, 'manual');

  assert.deepEqual(buildTasksKernelRosterEntry('m1', 'online', { tasks_inbox_v1: true }), {
    id: 'm1',
    online: true,
    tasks_contracts_v1: undefined,
    tasks_write_routes_v1: undefined,
    tasks_inbox_v1: true
  });
});

test('InboxMessageHelpers.ts stays pure, @kit-free, and ArkTS-strict', () => {
  const src = readFileSync(new URL('../entry/src/main/ets/core/InboxMessageHelpers.ts', import.meta.url), 'utf8');
  assert.equal(/from\s+['"]@kit\./.test(src), false);
  assert.equal(/:\s*(any|unknown)\s*(?=[=,;)>|&\r\n])|\bas\s+(any|unknown)\b/.test(src), false);
  assert.equal(/\bdelete\s+\w/.test(src), false);
  assert.equal(/['"]#[0-9a-fA-F]{3,8}['"]/.test(src), false);
  assert.equal(/\bthrow\s+(?!new\s+Error\b)/.test(src), false);
  const lineComments = src.match(/\/\/[^\n]*/g) || [];
  const blockComments = src.match(/\/\*[\s\S]*?\*\//g) || [];
  for (const comment of lineComments.concat(blockComments)) {
    assert.equal(/[\u4e00-\u9fff]/.test(comment), false, `CJK comment forbidden: ${comment}`);
  }
});
