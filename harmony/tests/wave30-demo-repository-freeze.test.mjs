import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

const ETS_ROOT = fileURLToPath(new URL('../entry/src/main/ets', import.meta.url));
const DEMO_REPO_PATH = join(ETS_ROOT, 'models', 'DemoRepository.ets');
const HUB_REPO_PATH = join(ETS_ROOT, 'models', 'HubRepository.ets');

const MAX_DEMO_REPO_LINES = 9497;
const MAX_DEMO_REPO_METHODS = 158;
const MAX_REST_PREFIXES = 37;

const FROZEN_REST_PREFIXES = new Set([
  'agents',
  'assistant',
  'auth',
  'bots',
  'channels',
  'collab',
  'connectors',
  'devices',
  'extensions',
  'inbox',
  'interactions',
  'kb',
  'kb-search',
  'kb-trash',
  'lark',
  'launchers',
  'machines',
  'mail',
  'managers',
  'messaging',
  'metrics',
  'model-config',
  'model-profiles',
  'modules',
  'mutes',
  'pins',
  'push',
  'recordings',
  'sessions',
  'settings',
  'tasks',
  'todos',
  'translate',
  'usage',
  'weekly-review',
  'weekly-reviews',
  'workspaces'
]);

const CORE_TRANSPORT_METHODS = new Set([
  'requestWithLegacyTwin',
  'callWithHeaders',
  'requestDirect',
  'upload',
  'close'
]);

const ALLOWED_NON_CORE_TRANSPORT_BYPASSES = new Set([
  'patchUIPlacements',
  'uploadArtifactDraft',
  'deliverKeptRelays'
]);

const ALLOWED_DEMO_REPO_IMPORTERS = new Set([
  'models/ClientConnectionController.ets',
  'models/ClientInteractionController.ets',
  'models/ClientModel.ets',
  'models/ClientSessionStore.ets',
  'models/ShellRoutes.ets'
]);

const CONTROL_KEYWORDS = new Set(['if', 'for', 'while', 'switch', 'catch', 'return', 'new', 'typeof', 'throw']);
const METHOD_DECL_RE = /^  (?:(?:public|private|protected|static|readonly|async|override|get|set)\s+)*([A-Za-z_$][A-Za-z0-9_$]*)\s*(?:<[^>{}()]*>)?\s*\(/;
const MULTILINE_TRANSPORT_MEMBER_RE = /\bthis\s*\.\s*transport\s*(?:\?\.|\.)/;

function stripCommentsPreservingLines(source) {
  let out = '';
  let i = 0;
  let state = 'code'; // code | sq | dq | tpl | line | block
  while (i < source.length) {
    const ch = source[i];
    const next = source[i + 1];
    if (state === 'code') {
      if (ch === '/' && next === '/') {
        out += '  ';
        i += 2;
        state = 'line';
      } else if (ch === '/' && next === '*') {
        out += '  ';
        i += 2;
        state = 'block';
      } else if (ch === "'") {
        out += ch;
        i += 1;
        state = 'sq';
      } else if (ch === '"') {
        out += ch;
        i += 1;
        state = 'dq';
      } else if (ch === '`') {
        out += ch;
        i += 1;
        state = 'tpl';
      } else {
        out += ch;
        i += 1;
      }
    } else if (state === 'line') {
      if (ch === '\n') {
        out += '\n';
        state = 'code';
      } else {
        out += ' ';
      }
      i += 1;
    } else if (state === 'block') {
      if (ch === '*' && next === '/') {
        out += '  ';
        i += 2;
        state = 'code';
      } else {
        out += ch === '\n' ? '\n' : ' ';
        i += 1;
      }
    } else {
      out += ch;
      if (ch === '\\' && i + 1 < source.length) {
        out += source[i + 1];
        i += 2;
      } else if ((state === 'sq' && ch === "'") || (state === 'dq' && ch === '"') || (state === 'tpl' && ch === '`')) {
        i += 1;
        state = 'code';
      } else {
        i += 1;
      }
    }
  }
  return out;
}

function stripStringLiterals(cleanedSource) {
  let out = '';
  let i = 0;
  let inStr = '';
  while (i < cleanedSource.length) {
    const ch = cleanedSource[i];
    if (inStr) {
      if (ch === '\\' && i + 1 < cleanedSource.length) {
        out += cleanedSource[i + 1] === '\n' ? ' \n' : '  ';
        i += 2;
      } else if (ch === inStr) {
        out += ' ';
        inStr = '';
        i += 1;
      } else {
        out += ch === '\n' ? '\n' : ' ';
        i += 1;
      }
    } else if (ch === "'" || ch === '"' || ch === '`') {
      out += ' ';
      inStr = ch;
      i += 1;
    } else {
      out += ch;
      i += 1;
    }
  }
  return out;
}

function lineCount(source) {
  if (!source.length) return 0;
  return source.replace(/\r?\n$/, '').split(/\r?\n/).length;
}

function listClassMethods(source, className) {
  const cleaned = stripCommentsPreservingLines(source);
  const lines = cleaned.split(/\r?\n/);
  const classStart = lines.findIndex((line) => new RegExp(`^export\\s+class\\s+${className}\\b`).test(line));
  assert.ok(classStart >= 0, `Could not locate class ${className}`);

  const methods = [];
  let depth = 0;
  let started = false;
  for (let i = classStart; i < lines.length; i += 1) {
    const line = lines[i];
    if (started && depth === 1) {
      const m = line.match(METHOD_DECL_RE);
      if (m && !CONTROL_KEYWORDS.has(m[1])) {
        methods.push({ name: m[1], line: i + 1 });
      }
    }
    let inStr = '';
    for (let j = 0; j < line.length; j += 1) {
      const c = line[j];
      if (inStr) {
        if (c === '\\') {
          j += 1;
        } else if (c === inStr) {
          inStr = '';
        }
      } else if (c === "'" || c === '"' || c === '`') {
        inStr = c;
      } else if (c === '{') {
        depth += 1;
        started = true;
      } else if (c === '}') {
        depth -= 1;
      }
    }
    if (started && depth === 0) {
      break;
    }
  }
  return methods;
}

function extractCallBody(source) {
  const cleaned = stripCommentsPreservingLines(source);
  const lines = cleaned.split(/\r?\n/);
  const callIdx = lines.findIndex((line) => /^  async\s+call\s*\(/.test(line));
  assert.ok(callIdx >= 0, 'Could not locate DemoRepository.call()');

  let seenOpenParen = false;
  let parenDepth = 0;
  let paramsClosed = false;
  let depth = 0;
  let bodyStarted = false;
  const bodyLines = [];

  for (let i = callIdx; i < lines.length; i += 1) {
    const line = lines[i];
    bodyLines.push(line);
    let inStr = '';
    for (let j = 0; j < line.length; j += 1) {
      const c = line[j];
      if (inStr) {
        if (c === '\\') {
          j += 1;
        } else if (c === inStr) {
          inStr = '';
        }
      } else if (c === "'" || c === '"' || c === '`') {
        inStr = c;
      } else if (!paramsClosed) {
        if (c === '(') {
          parenDepth += 1;
          seenOpenParen = true;
        } else if (c === ')') {
          parenDepth -= 1;
          if (seenOpenParen && parenDepth === 0) {
            paramsClosed = true;
          }
        }
      } else if (c === '{') {
        depth += 1;
        bodyStarted = true;
      } else if (c === '}') {
        depth -= 1;
      }
    }
    if (bodyStarted && depth === 0) {
      return bodyLines.join('\n');
    }
  }
  assert.fail('Unclosed braces while scanning DemoRepository.call()');
}

function extractRestPrefixes(callBody) {
  const prefixes = new Set();
  for (const m of callBody.matchAll(/\bresource\s*===\s*['"]([^'"]+)['"]/g)) {
    prefixes.add(m[1]);
  }
  for (const m of callBody.matchAll(/['"]([^'"]+)['"]\s*===\s*resource\b/g)) {
    prefixes.add(m[1]);
  }
  for (const m of callBody.matchAll(/\bcase\s+['"]([^'"]+)['"]\s*:/g)) {
    prefixes.add(m[1]);
  }
  for (const m of callBody.matchAll(/\[([^\]]+)\]\.includes\(\s*resource\s*\)/g)) {
    for (const q of m[1].matchAll(/['"]([^'"]+)['"]/g)) {
      prefixes.add(q[1]);
    }
  }
  return prefixes;
}

function findHubTransportBypassMethods(source) {
  const cleaned = stripCommentsPreservingLines(source);
  const codeOnly = stripStringLiterals(cleaned);
  const lines = codeOnly.split(/\r?\n/);
  const classStart = lines.findIndex((line) => /^export\s+class\s+HubRepository\b/.test(line));
  assert.ok(classStart >= 0, 'Could not locate class HubRepository');

  let depth = 0;
  let started = false;
  let currentMethod = '<class>';
  const methodBodies = new Map();

  for (let i = classStart; i < lines.length; i += 1) {
    const line = lines[i];
    if (started && depth === 1) {
      const m = line.match(METHOD_DECL_RE);
      if (m && !CONTROL_KEYWORDS.has(m[1])) {
        currentMethod = m[1];
      }
    }
    if (!methodBodies.has(currentMethod)) {
      methodBodies.set(currentMethod, []);
    }
    methodBodies.get(currentMethod).push(line);

    for (let j = 0; j < line.length; j += 1) {
      const c = line[j];
      if (c === '{') {
        depth += 1;
        started = true;
      } else if (c === '}') {
        depth -= 1;
      }
    }
    if (started && depth === 0) {
      break;
    }
  }

  const transportMethods = new Set();
  for (const [name, bodyLines] of methodBodies.entries()) {
    const body = bodyLines.join('\n');
    if (MULTILINE_TRANSPORT_MEMBER_RE.test(body)) {
      transportMethods.add(name);
    }
  }
  return [...transportMethods].filter((name) => !CORE_TRANSPORT_METHODS.has(name)).sort();
}

function walkSourceFiles(dir) {
  const results = [];
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    const st = statSync(full);
    if (st.isDirectory()) {
      results.push(...walkSourceFiles(full));
    } else if (entry.endsWith('.ets') || entry.endsWith('.ts')) {
      results.push(full);
    }
  }
  return results;
}

test('Wave 30: DemoRepository.ets line count, method count, and REST resource prefix ceilings are frozen', () => {
  const source = readFileSync(DEMO_REPO_PATH, 'utf8');
  const lines = lineCount(source);
  assert.ok(
    lines <= MAX_DEMO_REPO_LINES,
    `DemoRepository.ets grew to ${lines} lines (frozen ceiling: ${MAX_DEMO_REPO_LINES})`
  );

  const methods = listClassMethods(source, 'DemoRepository');
  assert.ok(
    methods.length <= MAX_DEMO_REPO_METHODS,
    `DemoRepository.ets method count grew to ${methods.length} (frozen ceiling: ${MAX_DEMO_REPO_METHODS})`
  );

  const callBody = extractCallBody(source);
  const prefixes = extractRestPrefixes(callBody);
  assert.ok(prefixes.size > 0, 'DemoRepository.call() prefix extractor returned 0 prefixes');
  assert.equal(FROZEN_REST_PREFIXES.size, MAX_REST_PREFIXES);
  assert.equal(
    prefixes.size,
    MAX_REST_PREFIXES,
    `DemoRepository.call() extracted ${prefixes.size} top-level REST prefixes (expected ${MAX_REST_PREFIXES})`
  );
  assert.deepEqual(
    [...prefixes].sort(),
    [...FROZEN_REST_PREFIXES].sort(),
    'DemoRepository.call() top-level REST prefixes drifted from the frozen 37-prefix set'
  );
});

test('Wave 30: ratchet extractors handle default object params and multiline transport bypasses', () => {
  const source = readFileSync(DEMO_REPO_PATH, 'utf8');
  const mutatedDemo = source.replace(
    "if (resource === 'workspaces') return this.workspacesRoute(parts, verb);",
    "if (resource === 'workspaces') return this.workspacesRoute(parts, verb);\n    if (resource === 'rogue-new-route') return {};"
  );
  assert.notEqual(mutatedDemo, source, 'mutation anchor in DemoRepository.call() must match');
  const mutatedPrefixes = extractRestPrefixes(extractCallBody(mutatedDemo));
  assert.equal(mutatedPrefixes.size, MAX_REST_PREFIXES + 1);
  assert.ok(mutatedPrefixes.has('rogue-new-route'));

  const syntheticHub = `
export class HubRepository {
  async requestDirect(): Promise<void> {
    return this.transport.request('/ok');
  }
  async patchUIPlacements(): Promise<void> {
    return this.transport.request('/placements');
  }
  async multilineBypass(): Promise<void> {
    return this.transport
      /* comment across lines */
      .request('/sneaky');
  }
  async optionalMultilineBypass(): Promise<void> {
    return this
      .transport
      ?.upload('/sneaky-upload');
  }
  async stringOnlyNotBypass(): Promise<string> {
    return 'this.transport.request()';
  }
}
`;
  assert.deepEqual(
    findHubTransportBypassMethods(syntheticHub),
    ['multilineBypass', 'optionalMultilineBypass', 'patchUIPlacements']
  );
});

test('Wave 30: HubRepository non-core this.transport.* bypasses match the exact 3-method allowlist', () => {
  const source = readFileSync(HUB_REPO_PATH, 'utf8');
  const nonCore = findHubTransportBypassMethods(source);
  const unexpected = nonCore.filter((name) => !ALLOWED_NON_CORE_TRANSPORT_BYPASSES.has(name));
  assert.deepEqual(
    unexpected,
    [],
    `New non-core HubRepository method(s) bypass this.call() onto this.transport.*: ${unexpected.join(', ')}`
  );
  assert.deepEqual(
    nonCore,
    [...ALLOWED_NON_CORE_TRANSPORT_BYPASSES].sort(),
    `HubRepository non-core this.transport.* allowlist drifted (found: ${nonCore.join(', ')})`
  );
});

test('Wave 30: zero new DemoRepository importers or references appear outside the 5 existing main/ets files', () => {
  const offenders = [];
  const matched = [];
  for (const file of walkSourceFiles(ETS_ROOT)) {
    const rel = relative(ETS_ROOT, file).replaceAll('\\', '/');
    if (rel === 'models/DemoRepository.ets') continue;
    const cleaned = stripCommentsPreservingLines(readFileSync(file, 'utf8'));
    if (/\bDemoRepository\b/.test(cleaned) || /['"][^'"]*\/DemoRepository(?:\.ets)?['"]/.test(cleaned)) {
      matched.push(rel);
      if (!ALLOWED_DEMO_REPO_IMPORTERS.has(rel)) {
        offenders.push(rel);
      }
    }
  }
  assert.deepEqual(
    offenders.sort(),
    [],
    `New DemoRepository importer/reference(s) outside the 5 frozen files: ${offenders.sort().join(', ')}`
  );
  assert.deepEqual(
    matched.sort(),
    [...ALLOWED_DEMO_REPO_IMPORTERS].sort(),
    `DemoRepository importer set drifted (found: ${matched.sort().join(', ')})`
  );
});
