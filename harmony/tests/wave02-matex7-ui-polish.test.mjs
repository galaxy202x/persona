import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { resolveSplitEmptyDetailState } from '../entry/src/main/ets/core/ShellRouteState.ts';

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');
const readJson = (rel) => JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${rel}`, import.meta.url), 'utf8'));

test('resolveSplitEmptyDetailState covers offline, assistant error, agents, and projects', () => {
  assert.deepEqual(
    resolveSplitEmptyDetailState({
      connected: false, demo: false, peer: 0, projectPlace: false,
      modelError: 'offline', projectCatalogPartial: false, hasProjects: false
    }),
    { symbol: 'offline', titleKey: 'offline', messageKey: 'shell_empty_offline_hint', loading: true }
  );
  assert.deepEqual(
    resolveSplitEmptyDetailState({
      connected: true, demo: false, peer: 0, projectPlace: false,
      modelError: 'assistant_offline', projectCatalogPartial: false, hasProjects: false
    }),
    { symbol: 'persona', titleKey: 'main_chat', messageKey: 'assistant_offline', loading: false }
  );
  assert.deepEqual(
    resolveSplitEmptyDetailState({
      connected: true, demo: false, peer: 0, projectPlace: false,
      modelError: '', projectCatalogPartial: false, hasProjects: false
    }),
    { symbol: 'persona', titleKey: 'main_chat', messageKey: 'shell_empty_assistant_hint', loading: false }
  );
  assert.deepEqual(
    resolveSplitEmptyDetailState({
      connected: true, demo: false, peer: 1, projectPlace: false,
      modelError: '', projectCatalogPartial: true, hasProjects: false
    }),
    { symbol: 'agents', titleKey: 'agents', messageKey: 'project_catalog_unavailable', loading: false }
  );
  assert.deepEqual(
    resolveSplitEmptyDetailState({
      connected: true, demo: false, peer: 1, projectPlace: false,
      modelError: '', projectCatalogPartial: false, hasProjects: true
    }),
    { symbol: 'agents', titleKey: 'agents', messageKey: 'shell_empty_agents_hint', loading: false }
  );
  assert.deepEqual(
    resolveSplitEmptyDetailState({
      connected: true, demo: false, peer: 0, projectPlace: true,
      modelError: '', projectCatalogPartial: true, hasProjects: false
    }),
    { symbol: 'folder', titleKey: 'projects', messageKey: 'project_catalog_unavailable', loading: false }
  );
});

test('Index split empty detail stays below 4,000 lines as an accessible Stack sibling behind Navigation', () => {
  const index = readEts('pages/Index.ets');
  const lines = index.trimEnd().split('\n').length;
  assert.ok(lines < 4000, `expected Index.ets < 4000 lines, got ${lines}`);
  const builderMatch = index.match(/@Builder private splitEmptyDetail\(\) \{[^]*?\n  }/);
  assert.ok(builderMatch, 'missing splitEmptyDetail builder');
  assert.doesNotMatch(builderMatch[0], /\bButton\(|IndexRouteHelpers/);
  assert.match(builderMatch[0], /\.accessibilityGroup\(true\)\.accessibilityLevel\('yes'\)\.id\('shell\.split\.detail_empty'\)/);
  assert.match(index, /\.backgroundColor\(this\.showSplitEmptyDetail\(\) \? Color\.Transparent : Colors\.canvas\)/);
  assert.doesNotMatch(index, /\.background\(this\.splitEmptyDetail/);
  assert.match(index, /Stack\(\{ alignContent: Alignment\.TopStart \}\) \{\s+if \(this\.showSplitEmptyDetail\(\)\) \{\s+this\.splitEmptyDetail\(\)\s+\}\s+Navigation\(this\.stack\)/);
});

test('SidebarConversationGroups retry uses scalable quiet style', () => {
  const src = readEts('components/SidebarConversationGroups.ets');
  assert.match(src, /import \{ ButtonStyles } from '\.\.\/design\/Controls';/);
  const retryMatch = src.match(/@Builder retry\(owner: GroupOwner\) \{[^]*?\n  }/);
  assert.ok(retryMatch, 'missing retry builder');
  assert.match(retryMatch[0], /\.attributeModifier\(ButtonStyles\.quiet\)/);
  assert.match(retryMatch[0], /\.constraintSize\(\{ minHeight: Tokens\.controlBar }\)/);
  assert.doesNotMatch(retryMatch[0], /minHeight: Tokens\.touch/);
});

test('ResourcesPage quota tile and FoldInspectorPanel pulse tiles allow 2-line wrapping', () => {
  const resources = readEts('components/ResourcesPage.ets');
  const quota = resources.slice(resources.indexOf('@Builder summaryTileQuota()'), resources.indexOf(".id('resources.tile.quotas')"));
  assert.match(quota, /resources_tile_tightest_quota[\s\S]{0,260}\.maxLines\(2\)/);
  assert.match(quota, /resources_tile_quota_unavailable[\s\S]{0,450}\.maxLines\(2\)/);

  const inspector = readEts('components/FoldInspectorPanel.ets');
  const pulseStart = inspector.indexOf('@Builder pulseCounterTile(');
  const pulse = inspector.slice(pulseStart, inspector.indexOf('.id(identity)', pulseStart));
  assert.match(pulse, /Text\(tr\(labelKey\)\)[\s\S]{0,260}\.textAlign\(TextAlign\.Center\)\s+\.maxLines\(2\)/);
  assert.match(pulse, /minHeight: 58/);
});

test('ClientConnectionController and TokenUsageSheet localize assistant_offline', () => {
  const conn = readEts('models/ClientConnectionController.ets');
  assert.match(conn, /error\.code === 'assistant_offline' \? 'assistant_offline'/);

  const usage = readEts('components/TokenUsageSheet.ets');
  assert.match(usage, /import \{ tr, trError } from '\.\.\/design\/Strings';/);
  assert.match(usage, /private errorKey\(err: Object\): string[\s\S]{0,260}'assistant_offline'/);
  assert.match(usage, /this\.loadError = this\.errorKey\(err as Object\);/);
  assert.match(usage, /this\.detailError = this\.errorKey\(err as Object\);/);
  assert.match(usage, /Text\(trError\(this\.loadError\)\)/);
  assert.match(usage, /Text\(trError\(this\.detailError\)\)/);
});

test('all four locale packs provide assistant_offline and split empty detail strings', () => {
  const required = [
    'assistant_offline',
    'shell_empty_assistant_hint',
    'shell_empty_agents_hint',
    'shell_empty_offline_hint'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const table = new Map(readJson(`${locale}/element/string.json`).string.map((entry) => [entry.name, entry.value]));
    for (const key of required) {
      assert.ok(table.get(key)?.trim(), `${locale} missing ${key}`);
    }
  }
});

test('phone Assistant Home rows do not block taps on drawerAcceptsTap when wide=false and spacesShown=false', () => {
  const index = readEts('pages/Index.ets');
  const phoneNav = readEts('models/ShellPhoneNavigation.ets');

  // Confirm ShellPhoneNavigation.drawerAcceptsTap() is false on slab phones with the drawer closed.
  assert.match(phoneNav, /drawerAcceptsTap\(\):boolean\s*\{\s*return this\.host\.wide\(\) \|\| this\.host\.spacesShown\(\)/);

  // spaceRow defaults to inDrawer=true (drawer enforces drawerAcceptsTap), while widePlaces passes inDrawer=false.
  const spaceRowStart = index.indexOf('@Builder spaceRow(');
  const spaceRow = index.slice(spaceRowStart, index.indexOf('@Builder private spaceRowLabel(', spaceRowStart));
  assert.match(spaceRow, /@Builder spaceRow\(kind: string, inDrawer: boolean = true\)/);
  assert.match(spaceRow, /onActivate: \(\) => \{ if \(!inDrawer \|\| this\.drawerAcceptsTap\(\)\) this\.openSpace\(kind\); }/);
  assert.match(spaceRow, /onTarget: \(row: ResourceRow\) => this\.openSidebarTreeTarget\(row, inDrawer\)/);
  assert.match(spaceRow, /\(!inDrawer \|\| this\.drawerAcceptsTap\(\)\) this\.openSpace\(kind\)/);

  const widePlacesStart = index.indexOf('@Builder widePlaces()');
  const widePlaces = index.slice(widePlacesStart, index.indexOf('@Builder agentsList()', widePlacesStart));
  assert.match(widePlaces, /this\.spaceRow\(kind, false\)/);

  // sidebarChats(false) on phone home must toggle and open tree targets without drawerAcceptsTap.
  const sidebarChatsStart = index.indexOf('@Builder sidebarChats(drawer: boolean)');
  const sidebarChats = index.slice(sidebarChatsStart, index.indexOf('private sidebarRowVisible(', sidebarChatsStart));
  assert.match(sidebarChats, /onTreeTarget: \(row: ResourceRow\) => this\.openSidebarTreeTarget\(row, drawer\)/);
  assert.match(sidebarChats, /onToggle: \(\) => \{ if \(!drawer \|\| this\.drawerAcceptsTap\(\)\) this\.recentExpanded = !this\.recentExpanded; }/);

  // openSidebarTreeTarget defaults to inDrawer=true and mainEntry passes inDrawer=false.
  const treeTargetStart = index.indexOf('private openSidebarTreeTarget(');
  const treeTarget = index.slice(treeTargetStart, index.indexOf('@Builder connectionState()', treeTargetStart));
  assert.match(treeTarget, /private openSidebarTreeTarget\(row: ResourceRow, inDrawer: boolean = true\): void/);
  assert.match(treeTarget, /if \(inDrawer && !this\.drawerAcceptsTap\(\)\) return;/);

  const mainEntryStart = index.indexOf('@Builder mainEntry()');
  const mainEntry = index.slice(mainEntryStart, widePlacesStart);
  assert.match(mainEntry, /onTarget: \(row: ResourceRow\) => this\.openSidebarTreeTarget\(row, false\)/);

  // Behavioral check across both surfaces (phone home: wide=false, spacesShown=false; closed drawer vs open drawer).
  const runTapGate = ({ wide, spacesShown, inDrawer }) => {
    const drawerAcceptsTap = () => wide || spacesShown;
    let openedSpace = 0;
    let toggled = 0;
    let openedTree = 0;
    if (!inDrawer || drawerAcceptsTap()) openedSpace++;
    if (!inDrawer || drawerAcceptsTap()) toggled++;
    if (!(inDrawer && !drawerAcceptsTap())) openedTree++;
    return { openedSpace, toggled, openedTree };
  };
  assert.deepEqual(runTapGate({ wide: false, spacesShown: false, inDrawer: false }), { openedSpace: 1, toggled: 1, openedTree: 1 });
  assert.deepEqual(runTapGate({ wide: false, spacesShown: false, inDrawer: true }), { openedSpace: 0, toggled: 0, openedTree: 0 });
  assert.deepEqual(runTapGate({ wide: false, spacesShown: true, inDrawer: true }), { openedSpace: 1, toggled: 1, openedTree: 1 });
  assert.deepEqual(runTapGate({ wide: true, spacesShown: false, inDrawer: true }), { openedSpace: 1, toggled: 1, openedTree: 1 });
});
