export type NotebookCellKind = 'markdown' | 'code' | 'raw';
export type NotebookOutputKind = 'stream' | 'text' | 'html' | 'image' | 'error';

export const NOTEBOOK_FOLDED_LINES: number = 60;

export interface NotebookOutput {
  kind: NotebookOutputKind;
  streamName: string;
  text: string;
  html: string;
  plainText: string;
  mime: string;
  base64: string;
  errorName: string;
  errorValue: string;
  traceback: string;
}

export interface NotebookCell {
  id: number;
  kind: NotebookCellKind;
  source: string;
  executionCount: number | undefined;
  outputs: NotebookOutput[];
}

export interface NotebookDocument {
  nbformat: number;
  language: string;
  cells: NotebookCell[];
}

export interface FoldedLinesResult {
  text: string;
  totalLines: number;
  folded: boolean;
}

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function asText(value: Object | undefined): string {
  if (typeof value === 'string') return value as string;
  if (Array.isArray(value)) {
    const items = value as Object[];
    const parts: string[] = [];
    for (let i = 0; i < items.length; i++) {
      if (typeof items[i] === 'string') parts.push(items[i] as string);
    }
    return parts.join('');
  }
  return '';
}

export function stripAnsiEscapes(input: string): string {
  if (!input.includes('\u001b')) return input;
  let out = '';
  let i = 0;
  while (i < input.length) {
    const code = input.charCodeAt(i);
    if (code !== 0x1b) {
      out += input[i];
      i++;
      continue;
    }
    i++;
    if (i >= input.length) break;
    const next = input[i];
    if (next === '[') {
      i++;
      while (i < input.length) {
        const c = input.charCodeAt(i);
        if (c < 0x30 || c > 0x3f) break;
        i++;
      }
      while (i < input.length) {
        const c = input.charCodeAt(i);
        if (c < 0x20 || c > 0x2f) break;
        i++;
      }
      if (i < input.length) {
        const c = input.charCodeAt(i);
        if (c >= 0x40 && c <= 0x7e) {
          i++;
        }
      }
    } else if (next === ']' || next === 'P' || next === 'X' || next === '^' || next === '_') {
      i++;
      while (i < input.length) {
        const c = input.charCodeAt(i);
        if (c === 0x0a || c === 0x0d) {
          break;
        }
        if (c === 0x07 || c === 0x9c) {
          i++;
          break;
        }
        if (c === 0x1b && i + 1 < input.length && input[i + 1] === '\\') {
          i += 2;
          break;
        }
        i++;
      }
    } else {
      while (i < input.length) {
        const c = input.charCodeAt(i);
        if (c < 0x20 || c > 0x2f) break;
        i++;
      }
      if (i < input.length) {
        const c = input.charCodeAt(i);
        if (c >= 0x30 && c <= 0x7e) {
          i++;
        }
      }
    }
  }
  return out;
}

const STRIPPED_NOTEBOOK_TAGS: readonly string[] = [
  'script',
  'iframe',
  'object',
  'embed',
  'meta',
  'base',
  'link',
  'html',
  'head',
  'body',
  'frame',
  'frameset'
];

const URL_ATTR_NAMES: readonly string[] = [
  'href',
  'src',
  'action',
  'formaction',
  'xlink:href'
];

const SAFE_NOTEBOOK_DATA_IMAGE_RE: RegExp =
  /^data:image\/(?:png|jpeg|jpg|gif|webp|bmp|avif|x-icon|vnd\.microsoft\.icon)[;,]/;

function isHtmlAsciiSpace(code: number): boolean {
  return code === 0x20 || code === 0x09 || code === 0x0a || code === 0x0d || code === 0x0c;
}

function findNotebookTagEnd(html: string, start: number): number {
  const len = html.length;
  let i = start + 1;
  while (i < len && isHtmlAsciiSpace(html.charCodeAt(i))) i++;
  if (i < len && html[i] === '/') {
    i++;
    while (i < len && isHtmlAsciiSpace(html.charCodeAt(i))) i++;
  }
  while (i < len && !isHtmlAsciiSpace(html.charCodeAt(i)) && html[i] !== '>' && html[i] !== '/') {
    i++;
  }
  while (i < len) {
    while (i < len && isHtmlAsciiSpace(html.charCodeAt(i))) i++;
    if (i >= len) return -1;
    if (html[i] === '>') return i;
    if (html[i] === '/') {
      i++;
      continue;
    }
    while (
      i < len &&
      !isHtmlAsciiSpace(html.charCodeAt(i)) &&
      html[i] !== '=' &&
      html[i] !== '>' &&
      html[i] !== '/'
    ) {
      i++;
    }
    while (i < len && isHtmlAsciiSpace(html.charCodeAt(i))) i++;
    if (i < len && html[i] === '=') {
      i++;
      while (i < len && isHtmlAsciiSpace(html.charCodeAt(i))) i++;
      if (i < len && (html[i] === '"' || html[i] === "'")) {
        const quote = html[i];
        i++;
        while (i < len && html[i] !== quote) i++;
        if (i >= len) return -1;
        i++;
      } else {
        while (i < len && !isHtmlAsciiSpace(html.charCodeAt(i)) && html[i] !== '>') i++;
      }
    }
  }
  return -1;
}

function findNotebookClosingTagEnd(html: string, from: number, lowerTag: string): number {
  const closeRe = new RegExp('<\\s*\\/\\s*' + lowerTag + '(?=[\\s/>]|$)', 'gi');
  closeRe.lastIndex = from;
  const match = closeRe.exec(html);
  if (!match) return html.length;
  const closeEnd = findNotebookTagEnd(html, match.index);
  return closeEnd >= 0 ? closeEnd + 1 : html.length;
}

function isUnsafeNotebookAttrUrl(rawValue: string): boolean {
  const decoded = rawValue
    .replace(/&#x([0-9a-f]+);?/gi, (_m: string, hex: string): string => {
      const cp = parseInt(hex, 16);
      return Number.isFinite(cp) && cp >= 0 && cp <= 0x10ffff ? String.fromCodePoint(cp) : '';
    })
    .replace(/&#(\d+);?/g, (_m: string, dec: string): string => {
      const cp = parseInt(dec, 10);
      return Number.isFinite(cp) && cp >= 0 && cp <= 0x10ffff ? String.fromCodePoint(cp) : '';
    })
    .replace(/&colon;/gi, ':')
    .replace(/&tab;/gi, '\t')
    .replace(/&newline;/gi, '\n');
  const compact = decoded.replace(/[\u0000-\u0020\u007f]+/g, '').toLowerCase();
  if (compact.startsWith('javascript:') || compact.startsWith('vbscript:')) return true;
  if (compact.startsWith('data:') && !SAFE_NOTEBOOK_DATA_IMAGE_RE.test(compact)) return true;
  return false;
}

function sanitizeNotebookOpeningTag(tag: string, tagName: string, nameEndOffset: number): string {
  const selfClosing = /\/\s*>$/.test(tag);
  const innerStart = nameEndOffset;
  const innerEnd = selfClosing ? tag.lastIndexOf('/') : tag.length - 1;
  if (innerStart >= innerEnd) return tag;
  const attrSource = tag.slice(innerStart, innerEnd);
  if (!attrSource.trim()) return tag;

  const kept: string[] = [];
  let i = 0;
  const len = attrSource.length;
  while (i < len) {
    while (i < len && /[\s/]/.test(attrSource[i])) i++;
    if (i >= len) break;
    const nameStart = i;
    while (i < len && !/[\s=/>]/.test(attrSource[i])) i++;
    const rawName = attrSource.slice(nameStart, i);
    if (!rawName) {
      i++;
      continue;
    }
    const lowerName = rawName.toLowerCase();
    while (i < len && /\s/.test(attrSource[i])) i++;
    let hasValue = false;
    let rawValueToken = '';
    let unquotedValue = '';
    if (i < len && attrSource[i] === '=') {
      hasValue = true;
      i++;
      while (i < len && /\s/.test(attrSource[i])) i++;
      if (i < len && (attrSource[i] === '"' || attrSource[i] === "'")) {
        const quote = attrSource[i];
        const valStart = i;
        i++;
        while (i < len && attrSource[i] !== quote) i++;
        if (i < len) i++;
        rawValueToken = attrSource.slice(valStart, i);
        unquotedValue = rawValueToken.slice(1, rawValueToken.endsWith(quote) ? -1 : rawValueToken.length);
      } else {
        const valStart = i;
        while (i < len && !/[\s>]/.test(attrSource[i])) i++;
        rawValueToken = attrSource.slice(valStart, i);
        unquotedValue = rawValueToken;
      }
    }
    if (/^on[a-z]/.test(lowerName) || lowerName === 'srcdoc') {
      continue;
    }
    if (hasValue && URL_ATTR_NAMES.includes(lowerName) && isUnsafeNotebookAttrUrl(unquotedValue)) {
      continue;
    }
    kept.push(hasValue ? rawName + '=' + rawValueToken : rawName);
  }
  const suffix = selfClosing ? ' />' : '>';
  return kept.length > 0 ? '<' + tagName + ' ' + kept.join(' ') + suffix : '<' + tagName + suffix;
}

function sanitizeNotebookHtmlBody(html: string): string {
  let current = html || '';
  for (let pass = 0; pass < 3; pass++) {
    let next = '';
    let i = 0;
    const len = current.length;
    while (i < len) {
      const lt = current.indexOf('<', i);
      if (lt < 0) {
        next += current.slice(i);
        break;
      }
      next += current.slice(i, lt);
      if (current.startsWith('<!--', lt)) {
        const commentEnd = current.indexOf('-->', lt + 4);
        i = commentEnd >= 0 ? commentEnd + 3 : len;
        continue;
      }
      const head = current.slice(lt, lt + 128);
      const closingMatch = /^<\s*\/\s*([a-zA-Z][a-zA-Z0-9:-]*)(?=[\s/>]|$)/.exec(head);
      if (closingMatch) {
        const tagEnd = findNotebookTagEnd(current, lt);
        if (tagEnd >= 0) {
          const lower = closingMatch[1].toLowerCase();
          if (!STRIPPED_NOTEBOOK_TAGS.includes(lower)) {
            next += current.slice(lt, tagEnd + 1);
          }
          i = tagEnd + 1;
          continue;
        }
      }
      const openMatch = /^<\s*([a-zA-Z][a-zA-Z0-9:-]*)(?=[\s/>]|$)/.exec(head);
      if (openMatch) {
        const tagEnd = findNotebookTagEnd(current, lt);
        if (tagEnd >= 0) {
          const name = openMatch[1];
          const lower = name.toLowerCase();
          if (lower === 'script' || lower === 'iframe' || lower === 'object') {
            i = findNotebookClosingTagEnd(current, tagEnd + 1, lower);
            continue;
          }
          if (STRIPPED_NOTEBOOK_TAGS.includes(lower)) {
            i = tagEnd + 1;
            continue;
          }
          next += sanitizeNotebookOpeningTag(current.slice(lt, tagEnd + 1), name, openMatch[0].length);
          i = tagEnd + 1;
          continue;
        }
      }
      next += '<';
      i = lt + 1;
    }
    if (next === current) break;
    current = next;
  }
  return current;
}

export function stripNotebookHtmlToText(html: string): string {
  let s = '';
  let i = 0;
  const len = html.length;
  while (i < len) {
    const lt = html.indexOf('<', i);
    if (lt < 0) {
      s += html.slice(i);
      break;
    }
    s += html.slice(i, lt);
    if (html.startsWith('<!--', lt)) {
      const commentEnd = html.indexOf('-->', lt + 4);
      i = commentEnd >= 0 ? commentEnd + 3 : len;
      continue;
    }
    const head = html.slice(lt, lt + 128);
    const closingMatch = /^<\s*\/\s*([a-zA-Z][a-zA-Z0-9:-]*)(?=[\s/>]|$)/.exec(head);
    if (closingMatch) {
      const tagEnd = findNotebookTagEnd(html, lt);
      if (tagEnd >= 0) {
        const lower = closingMatch[1].toLowerCase();
        if (/^(?:p|div|tr|h[1-6]|li)$/.test(lower)) {
          s += '\n';
        } else if (lower === 'td' || lower === 'th') {
          s += '\t';
        }
        i = tagEnd + 1;
        continue;
      }
    }
    const openMatch = /^<\s*([a-zA-Z][a-zA-Z0-9:-]*)(?=[\s/>]|$)/.exec(head);
    if (openMatch) {
      const tagEnd = findNotebookTagEnd(html, lt);
      if (tagEnd >= 0) {
        const lower = openMatch[1].toLowerCase();
        if (lower === 'style' || lower === 'script') {
          i = findNotebookClosingTagEnd(html, tagEnd + 1, lower);
          continue;
        }
        if (lower === 'br') {
          s += '\n';
        }
        i = tagEnd + 1;
        continue;
      }
    }
    if (lt + 1 < len && (html[lt + 1] === '!' || html[lt + 1] === '?')) {
      const declEnd = html.indexOf('>', lt + 2);
      if (declEnd >= 0) {
        i = declEnd + 1;
        continue;
      }
    }
    s += '<';
    i = lt + 1;
  }
  s = s
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&nbsp;/g, ' ')
    .replace(/&amp;/g, '&');
  s = s.replace(/\n{3,}/g, '\n\n');
  return s.trim();
}

function hasOwn(obj: Record<string, Object>, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(obj, key);
}

export function foldNotebookOutputLines(text: string, maxLines: number = NOTEBOOK_FOLDED_LINES): FoldedLinesResult {
  const parsedLimit = Number.isFinite(maxLines) ? Math.floor(maxLines) : 0;
  const limit = parsedLimit > 0 ? parsedLimit : NOTEBOOK_FOLDED_LINES;
  const lf = text.replace(/\r\n?/g, '\n');
  const normalized = lf.endsWith('\n') ? lf.slice(0, -1) : lf;
  if (!normalized) {
    return { text: '', totalLines: 0, folded: false };
  }
  const lines = normalized.split('\n');
  if (lines.length <= limit) {
    return { text: normalized, totalLines: lines.length, folded: false };
  }
  return {
    text: lines.slice(0, limit).join('\n'),
    totalLines: lines.length,
    folded: true
  };
}

export function buildNotebookHtmlSnippet(html: string, dark: boolean): string {
  const colorScheme = dark ? 'dark' : 'light';
  const textColor = dark ? '#F2F4F7' : '#111827';
  const csp = "default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src data:; object-src 'none'; frame-src 'none'; base-uri 'none'; form-action 'none';";
  const safeBody = sanitizeNotebookHtmlBody(html);
  return [
    '<!doctype html>',
    '<html><head><meta charset="utf-8">',
    '<meta name="viewport" content="width=device-width,initial-scale=1">',
    '<meta http-equiv="Content-Security-Policy" content="' + csp + '">',
    '<style>:root{color-scheme:' + colorScheme + ';}',
    'body{margin:0;padding:4px;color:' + textColor + ';font:13px/1.4 system-ui,-apple-system,sans-serif;}',
    'table{border-collapse:collapse;}th,td{border:1px solid rgba(128,128,128,0.35);padding:4px 8px;text-align:right;}',
    'th{font-weight:600;text-align:left;}tr:nth-child(even) td{background:rgba(128,128,128,0.08);}</style>',
    '</head><body>',
    safeBody,
    '</body></html>'
  ].join('');
}

function parseOutput(rawOutput: Object): NotebookOutput | undefined {
  const obj = asRecord(rawOutput);
  if (!obj) return undefined;
  const outputType = typeof obj['output_type'] === 'string' ? obj['output_type'] as string : '';
  if (outputType === 'stream') {
    const name = typeof obj['name'] === 'string' ? obj['name'] as string : 'stdout';
    return {
      kind: 'stream',
      streamName: name,
      text: stripAnsiEscapes(asText(obj['text'])),
      html: '',
      plainText: '',
      mime: '',
      base64: '',
      errorName: '',
      errorValue: '',
      traceback: ''
    };
  }
  if (outputType === 'error') {
    const ename = typeof obj['ename'] === 'string' ? obj['ename'] as string : 'Error';
    const evalue = typeof obj['evalue'] === 'string' ? stripAnsiEscapes(obj['evalue'] as string) : '';
    const traceRaw = Array.isArray(obj['traceback']) ? obj['traceback'] as Object[] : [];
    const traceLines: string[] = [];
    for (let i = 0; i < traceRaw.length; i++) {
      if (typeof traceRaw[i] === 'string') {
        traceLines.push(stripAnsiEscapes(traceRaw[i] as string));
      }
    }
    return {
      kind: 'error',
      streamName: '',
      text: '',
      html: '',
      plainText: '',
      mime: '',
      base64: '',
      errorName: ename,
      errorValue: evalue,
      traceback: traceLines.join('\n')
    };
  }
  if (outputType === 'execute_result' || outputType === 'display_data') {
    const data = asRecord(obj['data']);
    if (!data) return undefined;
    const imageMimes: string[] = ['image/png', 'image/jpeg', 'image/gif'];
    for (let i = 0; i < imageMimes.length; i++) {
      const mime = imageMimes[i];
      if (hasOwn(data, mime) && data[mime] !== undefined && data[mime] !== null) {
        const b64 = asText(data[mime]).replace(/[\r\n\s]+/g, '');
        if (b64) {
          return {
            kind: 'image',
            streamName: '',
            text: '',
            html: '',
            plainText: '',
            mime: mime,
            base64: b64,
            errorName: '',
            errorValue: '',
            traceback: ''
          };
        }
      }
    }
    const hasPlain = hasOwn(data, 'text/plain') && data['text/plain'] !== undefined && data['text/plain'] !== null;
    const plain = hasPlain ? stripAnsiEscapes(asText(data['text/plain'])) : '';
    if (hasOwn(data, 'text/html') && data['text/html'] !== undefined && data['text/html'] !== null) {
      const html = asText(data['text/html']);
      if (html.trim().length > 0) {
        return {
          kind: 'html',
          streamName: '',
          text: '',
          html: html,
          plainText: plain.trim().length > 0 ? plain : stripNotebookHtmlToText(html),
          mime: 'text/html',
          base64: '',
          errorName: '',
          errorValue: '',
          traceback: ''
        };
      }
    }
    if (hasOwn(data, 'text/markdown') && data['text/markdown'] !== undefined && data['text/markdown'] !== null) {
      const md = asText(data['text/markdown']);
      if (md.trim().length > 0) {
        return {
          kind: 'text',
          streamName: '',
          text: md,
          html: '',
          plainText: '',
          mime: 'text/markdown',
          base64: '',
          errorName: '',
          errorValue: '',
          traceback: ''
        };
      }
    }
    if (hasPlain) {
      return {
        kind: 'text',
        streamName: '',
        text: plain,
        html: '',
        plainText: '',
        mime: 'text/plain',
        base64: '',
        errorName: '',
        errorValue: '',
        traceback: ''
      };
    }
  }
  return undefined;
}

export function parseNotebook(rawJson: string): NotebookDocument {
  let parsed: Object;
  try {
    parsed = JSON.parse(rawJson) as Object;
  } catch (_) {
    throw new Error('notebook_invalid_json');
  }
  const root = asRecord(parsed);
  if (!root) {
    throw new Error('notebook_invalid_json');
  }
  const nbformatRaw = root['nbformat'];
  const nbformat = typeof nbformatRaw === 'number' && Number.isFinite(nbformatRaw as number) ? (nbformatRaw as number) : 4;
  if (nbformat < 4 || !Array.isArray(root['cells'])) {
    throw new Error('notebook_unsupported_version');
  }
  const metadata = asRecord(root['metadata']);
  const langInfo = metadata ? asRecord(metadata['language_info']) : undefined;
  const kernelspec = metadata ? asRecord(metadata['kernelspec']) : undefined;
  const langInfoName = langInfo && typeof langInfo['name'] === 'string' ? (langInfo['name'] as string).trim() : '';
  const kernelLang = kernelspec && typeof kernelspec['language'] === 'string' ? (kernelspec['language'] as string).trim() : '';
  const language = langInfoName || kernelLang || 'python';

  const rawCells = root['cells'] as Object[];
  const cells: NotebookCell[] = [];
  for (let i = 0; i < rawCells.length; i++) {
    const cellObj = asRecord(rawCells[i]);
    if (!cellObj) continue;
    const rawKind = typeof cellObj['cell_type'] === 'string' ? cellObj['cell_type'] as string : '';
    const kind: NotebookCellKind = rawKind === 'markdown' || rawKind === 'code' ? rawKind : 'raw';
    const execCountRaw = cellObj['execution_count'];
    const executionCount =
      typeof execCountRaw === 'number' && Number.isFinite(execCountRaw as number) ? (execCountRaw as number) : undefined;
    const outputs: NotebookOutput[] = [];
    if (kind === 'code' && Array.isArray(cellObj['outputs'])) {
      const rawOutputs = cellObj['outputs'] as Object[];
      for (let j = 0; j < rawOutputs.length; j++) {
        const out = parseOutput(rawOutputs[j]);
        if (out) outputs.push(out);
      }
    }
    cells.push({
      id: i,
      kind: kind,
      source: asText(cellObj['source']),
      executionCount: executionCount,
      outputs: outputs
    });
  }

  return {
    nbformat: nbformat,
    language: language,
    cells: cells
  };
}
