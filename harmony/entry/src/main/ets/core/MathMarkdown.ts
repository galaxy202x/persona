/**
 * Rewrites inline and display math formulas in Markdown into canonical fence and
 * `persona-math:` image destinations before block/inline Markdown parsing,
 * matching `apple/Packages/PersonaKit/Sources/PersonaKit/MathMarkdown.swift`.
 */

export const MATH_SCHEME: string = 'persona-math';
export const MATH_FENCE: string = 'math';

interface FenceInfo {
  readonly char: string;
  readonly length: number;
  readonly baseIndent: number;
}

interface TableState {
  readonly depth: number;
  readonly inItem: boolean;
}

interface QuoteStrip {
  readonly depth: number;
  readonly rest: string;
}

export interface MathSpan {
  readonly start: number;
  readonly end: number;
  readonly tex: string;
}

function leadingSpaceCount(line: string): number {
  let cols = 0;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (ch === ' ') cols++;
    else if (ch === '\t') cols += 4 - (cols % 4);
    else break;
  }
  return cols;
}

function isIndentedCode(line: string, baseIndent: number = 0): boolean {
  return leadingSpaceCount(line) >= baseIndent + 4;
}

function stripFenceIndent(line: string, baseIndent: number): string | undefined {
  const indent = leadingSpaceCount(line);
  if (indent < baseIndent || indent > baseIndent + 3) return undefined;
  return line.replace(/^[ \t]+/, '');
}

function listMarkerContentIndent(line: string, baseIndent: number): number | undefined {
  const indent = leadingSpaceCount(line);
  if (indent > baseIndent + 3) return undefined;
  const rest = line.replace(/^[ \t]+/, '');
  if (isThematicBreak(rest)) return undefined;
  const match = /^([-+*]|\d{1,9}[.)])(?:([ \t]+)|$)/.exec(rest);
  if (!match) return undefined;
  return indent + match[1].length + (match[2] ? match[2].length : 1);
}

function openingFence(line: string, baseIndent: number): FenceInfo | undefined {
  const rest = stripFenceIndent(line, baseIndent);
  if (rest === undefined) return undefined;
  const char = rest[0];
  if (char !== '`' && char !== '~') return undefined;
  let length = 1;
  while (rest[length] === char) length++;
  if (length < 3 || (char === '`' && rest.includes('`', length))) return undefined;
  return { char, length, baseIndent };
}

function closesFence(line: string, fence: FenceInfo): boolean {
  const rest = stripFenceIndent(line, fence.baseIndent);
  if (rest === undefined) return false;
  let count = 0;
  while (count < rest.length && rest[count] === fence.char) count++;
  return count >= fence.length && rest.slice(count).trim().length === 0;
}

function unquoteLine(trimmed: string): QuoteStrip {
  let depth = 0;
  let rest = trimmed;
  while (rest.startsWith('>')) {
    depth++;
    rest = rest.slice(1).replace(/^[ \t]+/, '');
  }
  return { depth, rest };
}

function stripListMarker(text: string): string | undefined {
  const bullet = /^[-+*](?:[ \t]+|$)/.exec(text);
  if (bullet) return text.slice(bullet[0].length).replace(/^[ \t]+/, '');
  const ordered = /^\d{1,9}[.)](?:[ \t]+|$)/.exec(text);
  if (ordered) return text.slice(ordered[0].length).replace(/^[ \t]+/, '');
  return undefined;
}

function isAtxHeading(text: string): boolean {
  return /^#{1,6}(?:[ \t]|$)/.test(text);
}

function isThematicBreak(text: string): boolean {
  return /^(?:-[ \t]*){3,}$|^(?:\*[ \t]*){3,}$|^(?:_[ \t]*){3,}$/.test(text);
}

function findCodeSpanEnd(value: string, start: number, count: number): number {
  let i = start + count;
  while (i < value.length) {
    if (value[i] === '`') {
      let end = i + 1;
      while (end < value.length && value[end] === '`') end++;
      if (end - i === count) return i;
      i = end;
    } else {
      i++;
    }
  }
  return -1;
}

function endsWithEscapedPipe(value: string): boolean {
  if (!value.endsWith('|')) return false;
  let slashes = 0;
  for (let i = value.length - 2; i >= 0 && value[i] === '\\'; i--) slashes++;
  return slashes % 2 === 1;
}

function splitTableCells(row: string): string[] {
  let value = row.trim();
  if (value.startsWith('|')) value = value.slice(1);
  if (value.endsWith('|') && !endsWithEscapedPipe(value)) value = value.slice(0, -1);
  const parts: string[] = [];
  let current = '';
  let codeTicks = 0;
  for (let i = 0; i < value.length;) {
    const ch = value[i];
    if (ch === '\\' && i + 1 < value.length && (codeTicks === 0 || value[i + 1] === '|')) {
      current += ch + value[i + 1];
      i += 2;
      continue;
    }
    if (ch === '`') {
      let end = i + 1;
      while (end < value.length && value[end] === '`') end++;
      const count = end - i;
      if (codeTicks === 0) {
        if (findCodeSpanEnd(value, i, count) >= 0) codeTicks = count;
      } else if (codeTicks === count) {
        codeTicks = 0;
      }
      current += value.slice(i, end);
      i = end;
      continue;
    }
    if (ch === '|' && codeTicks === 0) {
      parts.push(current);
      current = '';
    } else {
      current += ch;
    }
    i++;
  }
  parts.push(current);
  return parts;
}

function hasTableSeparator(text: string): boolean {
  const trimmed = text.trim();
  return splitTableCells(trimmed).length > 1 || trimmed.startsWith('|') ||
    (trimmed.endsWith('|') && !endsWithEscapedPipe(trimmed));
}

function isDelimiterRow(text: string): boolean {
  if (!text.includes('-')) return false;
  const cells = splitTableCells(text);
  if (cells.length === 0) return false;
  for (let i = 0; i < cells.length; i++) {
    if (!/^:?-{1,}:?$/.test(cells[i].trim())) return false;
  }
  return true;
}

function opensTable(trimmed: string, nextLine: string): TableState | undefined {
  if (!trimmed.includes('|') || !nextLine.includes('|')) return undefined;
  const headQ = unquoteLine(trimmed);
  const divQ = unquoteLine(nextLine.trim());
  if (headQ.depth !== divQ.depth) return undefined;
  const itemContent = stripListMarker(headQ.rest);
  const inItem = itemContent !== undefined;
  if (headQ.depth === 0) {
    if (inItem) {
      if (!(nextLine.startsWith(' ') || nextLine.startsWith('\t'))) return undefined;
    } else if (isIndentedCode(nextLine)) {
      return undefined;
    }
  }
  if (!hasTableSeparator(divQ.rest) || !isDelimiterRow(divQ.rest) || isAtxHeading(headQ.rest)) return undefined;
  const headerText = itemContent !== undefined ? itemContent : headQ.rest;
  if (!hasTableSeparator(headerText)) return undefined;
  if (splitTableCells(headerText).length !== splitTableCells(divQ.rest).length) return undefined;
  return { depth: headQ.depth, inItem };
}

function continuesTable(table: TableState, line: string, trimmed: string): boolean {
  const q = unquoteLine(trimmed);
  if (q.depth !== table.depth || !q.rest || !hasTableSeparator(q.rest)) return false;
  if (table.inItem && table.depth === 0 && !(line.startsWith(' ') || line.startsWith('\t'))) return false;
  if (isAtxHeading(q.rest) || isThematicBreak(q.rest) || stripListMarker(q.rest) !== undefined) return false;
  return true;
}

function isWhitespaceChar(ch: string): boolean {
  return ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r';
}

function isDigitChar(ch: string): boolean {
  return ch >= '0' && ch <= '9';
}

function findCharPair(value: string, first: string, second: string, from: number): number {
  for (let i = from; i + 1 < value.length; i++) {
    if (first === '\\' && value[i] === '\\' && value[i + 1] === '\\') {
      i++;
      continue;
    }
    if (value[i] === first && value[i + 1] === second) return i;
  }
  return -1;
}

function plausibleMathTex(tex: string): boolean {
  if (!tex || tex.length > 400) return false;
  let hasWide = false;
  for (let i = 0; i < tex.length; i++) {
    const cp = tex.charCodeAt(i);
    if ((cp >= 0x3000 && cp <= 0x9fff) || (cp >= 0xff00 && cp <= 0xffef)) {
      hasWide = true;
      break;
    }
  }
  return !hasWide || tex.includes('\\text');
}

export function inlineMathSpans(line: string): MathSpan[] {
  const spans: MathSpan[] = [];
  let i = 0;
  let tick = 0;
  // An unsuccessful search has already scanned the rest of this line. Do not rescan
  // each suffix of a malformed stream of openers; keep looking for other kinds of math.
  let noParenCloser = false;
  while (i < line.length) {
    if (line[i] === '`') {
      let n = 0;
      while (i + n < line.length && line[i + n] === '`') n++;
      tick = tick === 0 ? n : (tick === n ? 0 : tick);
      i += n;
      continue;
    }
    if (tick > 0) {
      i++;
      continue;
    }
    if (line[i] === '\\' && i + 1 < line.length) {
      if (!noParenCloser && line[i + 1] === '(') {
        const end = findCharPair(line, '\\', ')', i + 2);
        if (end >= 0) {
          if (end - i - 2 <= 16 * 1024) {
            const tex = line.slice(i + 2, end);
            if (tex.trim().length > 0) spans.push({ start: i, end: end + 2, tex });
          }
          i = end + 2;
          continue;
        }
        noParenCloser = true;
      }
      i += 2;
      continue;
    }
    if (line[i] === '$' && i + 1 < line.length && line[i + 1] !== '$' && !isWhitespaceChar(line[i + 1])) {
      let j = i + 1;
      let close = -1;
      while (j < line.length) {
        if (line[j] === '\\') {
          j += 2;
          continue;
        }
        if (line[j] === '$') {
          const afterDigit = j + 1 < line.length && isDigitChar(line[j + 1]);
          if (!isWhitespaceChar(line[j - 1]) && !afterDigit && (j + 1 >= line.length || line[j + 1] !== '$')) {
            close = j;
          }
          break;
        }
        j++;
      }
      if (close > i + 1) {
        const tex = line.slice(i + 1, close);
        if (plausibleMathTex(tex)) {
          spans.push({ start: i, end: close + 1, tex });
          i = close + 1;
          continue;
        }
      }
    }
    i++;
  }
  return spans;
}

export function displayMathLine(trimmed: string): string | undefined {
  const pairs: [string, string][] = [['$$', '$$'], ['\\[', '\\]']];
  for (let p = 0; p < pairs.length; p++) {
    const open = pairs[p][0];
    const close = pairs[p][1];
    if (trimmed.length > open.length + close.length && trimmed.startsWith(open) && trimmed.endsWith(close)) {
      const inner = trimmed.slice(open.length, trimmed.length - close.length);
      if (!inner.includes(close) && inner.trim().length > 0) {
        return inner.trim();
      }
    }
  }
  const spans = inlineMathSpans(trimmed);
  if (spans.length === 1 && spans[0].start === 0 && spans[0].end === trimmed.length) {
    return spans[0].tex;
  }
  return undefined;
}

function escapeMathLabel(tex: string): string {
  return tex.replace(/\[/g, '(').replace(/\]/g, ')').replace(/\n/g, ' ');
}

function replaceLoneSurrogates(value: string): string {
  let out = '';
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff) {
      if (i + 1 < value.length) {
        const next = value.charCodeAt(i + 1);
        if (next >= 0xdc00 && next <= 0xdfff) {
          out += value[i] + value[i + 1];
          i++;
          continue;
        }
      }
      out += '\uFFFD';
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      out += '\uFFFD';
    } else {
      out += value[i];
    }
  }
  return out;
}

export function mathUriForTex(tex: string): string {
  const encoded = encodeURIComponent(replaceLoneSurrogates(tex))
    .replace(/\(/g, '%28')
    .replace(/\)/g, '%29');
  return MATH_SCHEME + ':' + encoded;
}

export function texFromMathUri(uri: string): string | undefined {
  const prefix = MATH_SCHEME + ':';
  if (!uri || !uri.startsWith(prefix)) return undefined;
  try {
    return decodeURIComponent(uri.slice(prefix.length));
  } catch (_) {
    return undefined;
  }
}

function rewriteInlineLine(line: string): string {
  const spans = inlineMathSpans(line);
  if (spans.length === 0) return line;
  let out = '';
  let at = 0;
  for (let i = 0; i < spans.length; i++) {
    const span = spans[i];
    out += line.slice(at, span.start);
    out += '![' + escapeMathLabel(span.tex) + '](' + mathUriForTex(span.tex) + ')';
    at = span.end;
  }
  return out + line.slice(at);
}

function rewriteTableRow(line: string): string {
  let out = '';
  let cell = '';
  let codeTicks = 0;
  for (let i = 0; i < line.length;) {
    const ch = line[i];
    if (ch === '\\' && i + 1 < line.length && (codeTicks === 0 || line[i + 1] === '|')) {
      cell += ch + line[i + 1];
      i += 2;
      continue;
    }
    if (ch === '`') {
      let end = i + 1;
      while (end < line.length && line[end] === '`') end++;
      const count = end - i;
      if (codeTicks === 0) {
        if (findCodeSpanEnd(line, i, count) >= 0) codeTicks = count;
      } else if (codeTicks === count) {
        codeTicks = 0;
      }
      cell += line.slice(i, end);
      i = end;
      continue;
    }
    if (ch === '|' && codeTicks === 0) {
      out += rewriteInlineLine(cell) + '|';
      cell = '';
    } else {
      cell += ch;
    }
    i++;
  }
  return out + rewriteInlineLine(cell);
}

export function rewriteMathMarkdown(md: string): string {
  if (!md || (!md.includes('$') && !md.includes('\\(') && !md.includes('\\['))) {
    return md;
  }
  const normalized = md.replace(/\r\n?/g, '\n');
  const lines = normalized.split('\n');
  const out: string[] = [];
  let fence: FenceInfo | undefined = undefined;
  let table: TableState | undefined = undefined;
  const listIndents: number[] = [];
  let blockEnd = '';
  let blockStart = 0;

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();
    if (blockEnd) {
      if (trimmed === blockEnd) {
        out.push('```' + MATH_FENCE);
        for (let k = blockStart + 1; k < i; k++) out.push(lines[k]);
        out.push('```');
        blockEnd = '';
      }
      continue;
    }
    if (fence) {
      if (fence.baseIndent > 0 && trimmed.length > 0 && leadingSpaceCount(line) < fence.baseIndent) {
        fence = undefined;
      } else {
        if (closesFence(line, fence)) fence = undefined;
        out.push(line);
        continue;
      }
    }
    if (trimmed.length > 0) {
      const indent = leadingSpaceCount(line);
      while (listIndents.length > 0 && indent < listIndents[listIndents.length - 1]) {
        listIndents.pop();
      }
    }
    const activeListIndent = listIndents.length > 0 ? listIndents[listIndents.length - 1] : 0;
    const markerIndent = listMarkerContentIndent(line, activeListIndent);
    if (markerIndent !== undefined) {
      listIndents.push(markerIndent);
    }
    const baseIndent = listIndents.length > 0 ? listIndents[listIndents.length - 1] : 0;
    const opened = openingFence(line, baseIndent);
    if (opened) {
      fence = opened;
      table = undefined;
      out.push(line);
      continue;
    }
    if (isIndentedCode(line, baseIndent)) {
      table = undefined;
      out.push(line);
      continue;
    }
    if (table && !continuesTable(table, line, trimmed)) {
      table = undefined;
    }
    if (!table && i + 1 < lines.length) {
      table = opensTable(trimmed, lines[i + 1]);
    }
    if (trimmed === '$$' || trimmed === '\\[') {
      blockEnd = trimmed === '$$' ? '$$' : '\\]';
      blockStart = i;
      table = undefined;
      continue;
    }
    const single = displayMathLine(trimmed);
    if (table && trimmed.includes('|') && (single === undefined || (!trimmed.startsWith('$$') && !trimmed.startsWith('\\[')))) {
      out.push(rewriteTableRow(line));
      continue;
    }
    if (single !== undefined) {
      out.push('```' + MATH_FENCE);
      out.push(single);
      out.push('```');
      table = undefined;
      continue;
    }
    out.push(rewriteInlineLine(line));
  }

  if (blockEnd) {
    for (let k = blockStart; k < lines.length; k++) out.push(lines[k]);
  }
  return out.join('\n');
}
