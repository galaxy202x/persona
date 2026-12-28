import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  DUO_READABLE_WIDTH_VP,
  READABLE_WIDTH_VP,
  WIDE_READABLE_WIDTH_VP,
  resolveReadingMaxWidth,
  showsWideWidthToggle
} from '../entry/src/main/ets/core/FoldPosture.ts';

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');
const readRes = (rel) => readFileSync(new URL(`../entry/src/main/resources/${rel}`, import.meta.url), 'utf8');

function srgbChannelToLinear(byte) {
  const c = byte / 255;
  return c <= 0.03928 ? c / 12.92 : Math.pow((c + 0.055) / 1.055, 2.4);
}

function relativeLuminance(hex) {
  const clean = hex.replace(/^#/, '');
  const rgb = clean.length === 8 ? clean.slice(2) : clean;
  const r = parseInt(rgb.slice(0, 2), 16);
  const g = parseInt(rgb.slice(2, 4), 16);
  const b = parseInt(rgb.slice(4, 6), 16);
  return 0.2126 * srgbChannelToLinear(r) + 0.7152 * srgbChannelToLinear(g) + 0.0722 * srgbChannelToLinear(b);
}

function contrastRatio(hexA, hexB) {
  const l1 = relativeLuminance(hexA);
  const l2 = relativeLuminance(hexB);
  const lighter = Math.max(l1, l2);
  const darker = Math.min(l1, l2);
  return (lighter + 0.05) / (darker + 0.05);
}

test('Wave 16 (#45424): Wide Width toggle is hidden on phones and enabled only on regular non-phone layouts', () => {
  assert.equal(READABLE_WIDTH_VP, 760);
  assert.equal(DUO_READABLE_WIDTH_VP, 880);
  assert.equal(WIDE_READABLE_WIDTH_VP, 1024);

  // Slab phone (compact, phone)
  assert.equal(showsWideWidthToggle(false, true), false);
  // Foldable phone unfolded / Duo (regular width, still phone)
  assert.equal(showsWideWidthToggle(true, true), false);
  // Compact split view on tablet (not regular width)
  assert.equal(showsWideWidthToggle(false, false), false);
  // Full-width tablet / wide unfolded non-phone layout
  assert.equal(showsWideWidthToggle(true, false), true);

  assert.equal(resolveReadingMaxWidth(680, false, true, true), 680);
  assert.equal(resolveReadingMaxWidth(680, true, true, true), 680);
  assert.equal(resolveReadingMaxWidth(680, true, false, false), 680);
  assert.equal(resolveReadingMaxWidth(680, true, false, true), 1024);
  assert.equal(resolveReadingMaxWidth(1120, true, false, true), 1120);

  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const parsed = JSON.parse(readRes(`${loc}/element/string.json`));
    const keys = new Set(parsed.string.map((entry) => entry.name));
    assert.equal(keys.has('chat_wide_width'), true, `${loc} missing chat_wide_width`);
    assert.equal(keys.has('chat_standard_width'), true, `${loc} missing chat_standard_width`);
  }
});

test('Wave 16 (#45424): TabBarCount uses opaque paired color tokens with >=4.5:1 contrast and cutout ring', () => {
  const lightMap = new Map(JSON.parse(readRes('base/element/color.json')).color.map((e) => [e.name, e.value]));
  const darkMap = new Map(JSON.parse(readRes('dark/element/color.json')).color.map((e) => [e.name, e.value]));

  for (const [mode, map] of [['light', lightMap], ['dark', darkMap]]) {
    const bg = map.get('persona_tab_bar_badge');
    const ink = map.get('persona_tab_bar_badge_ink');
    assert.ok(bg && ink, `${mode} missing tab bar badge tokens`);
    assert.match(bg, /^#(?:[0-9A-Fa-f]{6}|[Ff]{2}[0-9A-Fa-f]{6})$/, `${mode} badge fill must be opaque`);
    assert.match(ink, /^#(?:[0-9A-Fa-f]{6}|[Ff]{2}[0-9A-Fa-f]{6})$/, `${mode} badge ink must be opaque`);
    assert.ok(contrastRatio(bg, ink) >= 4.5, `${mode} contrast ratio ${contrastRatio(bg, ink).toFixed(2)} < 4.5`);
  }

  const colorsSrc = readEts('design/Colors.ets');
  assert.match(colorsSrc, /readonly tabBarBadge: ResourceColor = \$r\('app\.color\.persona_tab_bar_badge'\);/);
  assert.match(colorsSrc, /readonly tabBarBadgeInk: ResourceColor = \$r\('app\.color\.persona_tab_bar_badge_ink'\);/);

  const phoneStyle = readEts('design/PhoneStyle.ets');
  assert.match(phoneStyle, /static readonly tabBarBadgeSize: number = 18;/);
  assert.match(phoneStyle, /static readonly tabBarBadgeRing: number = 2;/);
  assert.match(phoneStyle, /static readonly tabBarBadgeInset: number = 4;/);
  assert.match(phoneStyle, /export struct TabBarCount/);
  assert.match(phoneStyle, /this\.count > 99 \? '99\+' : String\(this\.count\)/);
  assert.match(phoneStyle, /\.fontFeature\(Tokens\.tabularNumerals\)/);
  assert.match(phoneStyle, /\.minFontScale\(Tokens\.typeMinScale\('label'\)\)/);
  assert.match(phoneStyle, /\.maxFontScale\(Tokens\.typeMaxScale\('label'\)\)/);
  assert.match(phoneStyle, /\.padding\(PhoneStyle\.tabBarBadgeRing\)/);
  assert.match(phoneStyle, /\.backgroundColor\(this\.ring\)/);
  assert.match(phoneStyle, /\.hitTestBehavior\(HitTestMode\.None\)/);
  assert.doesNotMatch(phoneStyle, /#[0-9A-Fa-f]{6,8}\b/);

  const needsYou = readEts('components/ShellNeedsYou.ets');
  assert.match(needsYou, /import \{[^}]*TabBarCount[^}]*\} from '\.\.\/design\/PhoneStyle';/);
  assert.match(needsYou, /TabBarCount\(\{\s*count: this\.bundle\.summary\.totalCount,\s*ring: Colors\.canvas,\s*identity: 'shell\.needs_you\.count'\s*\}\)/);
  assert.doesNotMatch(needsYou, /backgroundColor\(Colors\.needsWash\)\s*\.borderRadius\(Tokens\.radiusCapsule\)/);
});

test('Wave 16 (#45424): PhoneSessionHeading and AgentReadingBar provide two-line capsule chrome without unplaced buttons or growing Index.ets', () => {
  const heading = readEts('components/PhoneSessionHeading.ets');
  assert.match(heading, /import \{ PhoneIconButton, PhoneStyle } from '\.\.\/design\/PhoneStyle';/);
  assert.match(heading, /@Param capsule:boolean=true;/);
  assert.match(heading, /Tokens\.radiusCapsule/);
  assert.match(heading, /PhoneStyle\.floatingBorder\(this\.env\.dark\)/);
  assert.match(heading, /PhoneStyle\.floatingElevation\(this\.env\.dark\)/);
  assert.match(heading, /Math\.max\(40,\s*this\.available - 44\)/);
  assert.match(heading, /\.id\('chat\.title'\)/);
  assert.match(heading, /\.id\('chat\.title\.subtitle'\)/);
  // Title line stays chevron-free (two-line center only, zero extra Button in governed host).
  const headingBuild = heading.slice(heading.indexOf('build() {'));
  assert.doesNotMatch(headingBuild, /Symbols\.down|Symbols\.expand|assistant-top-more/);
  assert.doesNotMatch(heading, /#[0-9A-Fa-f]{6,8}\b/);

  const bar = readEts('components/AgentReadingBar.ets');
  assert.match(bar, /@Param capsule:boolean=false;/);
  assert.match(bar, /PhoneStyle\.floatingBorder\(this\.env\.dark\)/);
  assert.match(bar, /PhoneStyle\.floatingElevation\(this\.env\.dark\)/);
  assert.doesNotMatch(bar, /\bButton\(/);
  assert.doesNotMatch(bar, /#[0-9A-Fa-f]{6,8}\b/);

  const indexLines = readEts('pages/Index.ets').trimEnd().split('\n').length;
  assert.ok(indexLines < 4000, `Index.ets expected < 4000 lines, got ${indexLines}`);
});

test('Wave 16 (#45424): Full-width SourceMessage cards align edge-to-edge with bounded font scaling', () => {
  const eventLine = readEts('components/AgentEventLine.ets');
  const sourceBlock = eventLine.slice(eventLine.indexOf('@Builder source()'), eventLine.indexOf('@Builder heading()'));
  assert.match(sourceBlock, /\.width\('100%'\)/);
  assert.match(sourceBlock, /\.alignItems\(HorizontalAlign\.Start\)/);
  assert.match(sourceBlock, /\.backgroundColor\(Colors\.control\)/);
  assert.match(sourceBlock, /\.borderRadius\(Tokens\.radiusCard\)/);
  assert.match(sourceBlock, /\.minFontScale\(Tokens\.typeMinScale\('secondary'\)\)/);
  assert.match(sourceBlock, /\.maxFontScale\(Tokens\.typeMaxScale\('secondary'\)\)/);
  assert.doesNotMatch(sourceBlock, /Tokens\.section|spaceXl|xxl/);

  const row = readEts('components/ConversationMessageRow.ets');
  assert.match(row, /padding\(this\.line\.message!\.supervisionActivity \? 0 : \{ left: Tokens\.page, right: Tokens\.page \}\)/);
  assert.match(row, /MentionHistorySources\([\s\S]*?\}\.width\('100%'\)\.alignItems\(HorizontalAlign\.Start\)\.padding\(\{ left: Tokens\.page, right: Tokens\.page \}\)/);
  assert.doesNotMatch(row, /spaceXl|xxl/);

  const list = readEts('components/ConversationTranscriptList.ets');
  assert.match(list, /\.template\('message_event',[\s\S]*?\.width\('100%'\)\.alignItems\(HorizontalAlign\.Start\)/);
  assert.match(list, /\.template\('card',[\s\S]*?\.width\('100%'\)\.alignItems\(HorizontalAlign\.Start\)/);
  assert.doesNotMatch(list, /\b(?:Button|MenuItem)\s*\(|\.onClick\(|\.bindMenu\(/);

  const cards = readEts('components/AssistantCards.ets');
  assert.match(cards, /else if \(this\.item\) \{[\s\S]*?\.width\('100%'\)\.alignItems\(HorizontalAlign\.Start\)/);
  assert.match(cards, /id\('chat\.tasks\.edge_fade'\)/);
});

test('Wave 16 cleanups: PhonePairPreview openSettings rename (#45708) and ClientModel @Trace revisionItemsVersion', () => {
  const pair = readEts('components/PhonePairPreview.ets');
  assert.doesNotMatch(pair, /openCameraPermissionSettings/);
  assert.match(pair, /private async openSettings\(\): Promise<void>/);
  assert.match(pair, /void this\.openSettings\(\);/);

  const clientModel = readEts('models/ClientModel.ets');
  assert.match(clientModel, /@Trace revisionItemsVersion: number = 0;/);
  assert.match(clientModel, /get transcriptVersion\(\): number \{ return this\.revisionItemsVersion; \}/);

  const conv = readEts('components/Conversation.ets');
  assert.doesNotMatch(conv, /@Monitor\([^)]*'model\.transcriptVersion'/);
  assert.ok(conv.trimEnd().split('\n').length < 3500);
});
