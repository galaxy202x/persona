export const HTML_INLINE_MAX_FILES: number = 64;
export const HTML_INLINE_MAX_FILE_BYTES: number = 8 * 1024 * 1024;
export const HTML_INLINE_MAX_TOTAL_BYTES: number = 24 * 1024 * 1024;
export const HTML_INLINE_MAX_IMPORT_DEPTH: number = 3;

export type HTMLResourceFetcher = (path: string) => Promise<Uint8Array | undefined>;

export interface HTMLInlineResult {
  html: string;
  loaded: number;
  missing: number;
}

const MIME_MAP: Map<string, string> = new Map([
  ['png', 'image/png'],
  ['jpg', 'image/jpeg'],
  ['jpeg', 'image/jpeg'],
  ['gif', 'image/gif'],
  ['webp', 'image/webp'],
  ['svg', 'image/svg+xml'],
  ['ico', 'image/x-icon'],
  ['css', 'text/css'],
  ['js', 'text/javascript'],
  ['mjs', 'text/javascript'],
  ['woff2', 'font/woff2'],
  ['woff', 'font/woff'],
  ['ttf', 'font/ttf'],
  ['otf', 'font/otf'],
  ['mp3', 'audio/mpeg'],
  ['wav', 'audio/wav'],
  ['m4a', 'audio/mp4'],
  ['ogg', 'audio/ogg'],
  ['mp4', 'video/mp4'],
  ['json', 'application/json']
]);

export function isRelativeResourceRef(ref: string): boolean {
  const trimmed = ref.trim();
  if (!trimmed || trimmed.startsWith('#') || trimmed.startsWith('/')) return false;
  const colon = trimmed.indexOf(':');
  if (colon > 0) {
    const scheme = trimmed.slice(0, colon);
    if (/^[a-zA-Z0-9+.-]+$/.test(scheme)) return false;
  }
  return true;
}

function normalizePosixDir(dir: string): string {
  const parts = dir.replace(/\\/g, '/').split('/').filter((seg: string) => seg.length > 0 && seg !== '.');
  const out: string[] = [];
  for (let i = 0; i < parts.length; i++) {
    if (parts[i] === '..') {
      if (out.length > 0) out.pop();
    } else {
      out.push(parts[i]);
    }
  }
  return '/' + out.join('/');
}

function isPathWithinRoot(resolvedPath: string, rootDir: string): boolean {
  if (!resolvedPath || resolvedPath.indexOf('\u0000') >= 0) return false;
  if (rootDir === '/') return resolvedPath.startsWith('/');
  return resolvedPath === rootDir || resolvedPath.startsWith(rootDir + '/');
}

export function resolveRelativeResourcePath(dir: string, ref: string): string {
  let clean = ref.trim();
  const queryAt = clean.indexOf('?');
  const hashAt = clean.indexOf('#');
  const cut = queryAt >= 0 && hashAt >= 0 ? Math.min(queryAt, hashAt) : Math.max(queryAt, hashAt);
  if (cut >= 0) clean = clean.slice(0, cut);
  let decoded: string;
  try {
    decoded = decodeURIComponent(clean);
  } catch (_) {
    return '';
  }
  if (decoded.indexOf('\u0000') >= 0) return '';
  clean = decoded.replace(/\\/g, '/');

  const parts = normalizePosixDir(dir).split('/').filter((seg: string) => seg.length > 0);
  const relSegments = clean.split('/');
  for (let i = 0; i < relSegments.length; i++) {
    const seg = relSegments[i];
    if (!seg || seg === '.') continue;
    if (seg === '..') {
      if (parts.length > 0) parts.pop();
    } else {
      parts.push(seg);
    }
  }
  return '/' + parts.join('/');
}

export function parentDirectoryOf(path: string): string {
  const idx = path.lastIndexOf('/');
  if (idx <= 0) return '/';
  return path.slice(0, idx);
}

export function mimeTypeForResourcePath(path: string): string {
  const slash = Math.max(path.lastIndexOf('/'), path.lastIndexOf('\\'));
  const base = slash >= 0 ? path.slice(slash + 1) : path;
  const dot = base.lastIndexOf('.');
  if (dot <= 0 || dot === base.length - 1) return 'application/octet-stream';
  const ext = base.slice(dot + 1).toLowerCase();
  return MIME_MAP.get(ext) || 'application/octet-stream';
}

const BASE64_ALPHABET: string = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';

export function uint8ArrayToBase64(bytes: Uint8Array): string {
  let out = '';
  for (let i = 0; i < bytes.length; i += 3) {
    const b0 = bytes[i];
    const has1 = i + 1 < bytes.length;
    const has2 = i + 2 < bytes.length;
    const b1 = has1 ? bytes[i + 1] : 0;
    const b2 = has2 ? bytes[i + 2] : 0;
    const triplet = (b0 << 16) | (b1 << 8) | b2;
    out += BASE64_ALPHABET[(triplet >> 18) & 0x3f];
    out += BASE64_ALPHABET[(triplet >> 12) & 0x3f];
    out += has1 ? BASE64_ALPHABET[(triplet >> 6) & 0x3f] : '=';
    out += has2 ? BASE64_ALPHABET[triplet & 0x3f] : '=';
  }
  return out;
}

function decodeUtf8(bytes: Uint8Array): string {
  let out = '';
  let i = 0;
  if (bytes.length >= 3 && bytes[0] === 0xef && bytes[1] === 0xbb && bytes[2] === 0xbf) {
    i = 3;
  }
  while (i < bytes.length) {
    const b0 = bytes[i++];
    if (b0 < 0x80) {
      out += String.fromCharCode(b0);
    } else if (b0 >= 0xc2 && b0 <= 0xdf) {
      if (i < bytes.length && (bytes[i] & 0xc0) === 0x80) {
        const b1 = bytes[i++];
        out += String.fromCharCode(((b0 & 0x1f) << 6) | (b1 & 0x3f));
      } else {
        out += '\ufffd';
      }
    } else if (b0 >= 0xe0 && b0 <= 0xef) {
      const minB1 = b0 === 0xe0 ? 0xa0 : 0x80;
      const maxB1 = b0 === 0xed ? 0x9f : 0xbf;
      if (i < bytes.length && bytes[i] >= minB1 && bytes[i] <= maxB1) {
        const b1 = bytes[i++];
        if (i < bytes.length && (bytes[i] & 0xc0) === 0x80) {
          const b2 = bytes[i++];
          out += String.fromCharCode(((b0 & 0x0f) << 12) | ((b1 & 0x3f) << 6) | (b2 & 0x3f));
        } else {
          out += '\ufffd';
        }
      } else {
        out += '\ufffd';
      }
    } else if (b0 >= 0xf0 && b0 <= 0xf4) {
      const minB1 = b0 === 0xf0 ? 0x90 : 0x80;
      const maxB1 = b0 === 0xf4 ? 0x8f : 0xbf;
      if (i < bytes.length && bytes[i] >= minB1 && bytes[i] <= maxB1) {
        const b1 = bytes[i++];
        if (i < bytes.length && (bytes[i] & 0xc0) === 0x80) {
          const b2 = bytes[i++];
          if (i < bytes.length && (bytes[i] & 0xc0) === 0x80) {
            const b3 = bytes[i++];
            const cp = ((b0 & 0x07) << 18) | ((b1 & 0x3f) << 12) | ((b2 & 0x3f) << 6) | (b3 & 0x3f);
            const offset = cp - 0x10000;
            out += String.fromCharCode(0xd800 + (offset >> 10), 0xdc00 + (offset & 0x3ff));
          } else {
            out += '\ufffd';
          }
        } else {
          out += '\ufffd';
        }
      } else {
        out += '\ufffd';
      }
    } else {
      out += '\ufffd';
    }
  }
  return out;
}

interface TagAttributeMatch {
  value: string;
  valueStart: number;
  valueEnd: number;
}

interface CssImportMatch {
  whole: string;
  ref: string;
  media: string;
}

interface HtmlTagSpan {
  start: number;
  end: number;
  tagName: string;
}

function isAsciiSpace(code: number): boolean {
  return code === 0x20 || code === 0x09 || code === 0x0a || code === 0x0d || code === 0x0c;
}

function escapeHtmlAttr(value: string): string {
  return value
    .replace(/&/g, '&amp;')
    .replace(/"/g, '&quot;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;');
}

function findHtmlTagEnd(html: string, start: number): number {
  const len = html.length;
  let i = start + 1;
  while (i < len && !isAsciiSpace(html.charCodeAt(i)) && html[i] !== '>' && html[i] !== '/') {
    i++;
  }
  while (i < len) {
    while (i < len && isAsciiSpace(html.charCodeAt(i))) i++;
    if (i >= len) return -1;
    if (html[i] === '>') return i;
    if (html[i] === '/') {
      i++;
      continue;
    }
    while (
      i < len &&
      !isAsciiSpace(html.charCodeAt(i)) &&
      html[i] !== '=' &&
      html[i] !== '>' &&
      html[i] !== '/'
    ) {
      i++;
    }
    while (i < len && isAsciiSpace(html.charCodeAt(i))) i++;
    if (i < len && html[i] === '=') {
      i++;
      while (i < len && isAsciiSpace(html.charCodeAt(i))) i++;
      if (i < len && (html[i] === '"' || html[i] === "'")) {
        const quote = html[i];
        i++;
        while (i < len && html[i] !== quote) i++;
        if (i >= len) return -1;
        i++;
      } else {
        while (i < len && !isAsciiSpace(html.charCodeAt(i)) && html[i] !== '>') i++;
      }
    }
  }
  return -1;
}

function readTagNameAt(html: string, ltPos: number): string {
  const len = html.length;
  const start = ltPos + 1;
  if (start >= len) return '';
  const first = html.charCodeAt(start);
  const isAlpha = (first >= 0x41 && first <= 0x5a) || (first >= 0x61 && first <= 0x7a);
  if (!isAlpha) return '';
  let i = start + 1;
  while (i < len) {
    const c = html.charCodeAt(i);
    const ok =
      (c >= 0x41 && c <= 0x5a) ||
      (c >= 0x61 && c <= 0x7a) ||
      (c >= 0x30 && c <= 0x39) ||
      c === 0x2d ||
      c === 0x3a;
    if (!ok) break;
    i++;
  }
  if (i < len && !isAsciiSpace(html.charCodeAt(i)) && html[i] !== '>' && html[i] !== '/') {
    return '';
  }
  return html.slice(start, i).toLowerCase();
}

function matchStartTagAt(html: string, pos: number, tagName: string): number {
  if (pos >= html.length || html[pos] !== '<') return -1;
  if (readTagNameAt(html, pos) !== tagName) return -1;
  const tagEnd = findHtmlTagEnd(html, pos);
  return tagEnd >= 0 ? tagEnd + 1 : -1;
}

function findRawTextCloseEnd(html: string, from: number, tagName: string): number {
  const closeRe = new RegExp('<\\/' + tagName + '(?=[\\s/>]|$)', 'gi');
  closeRe.lastIndex = from;
  const match = closeRe.exec(html);
  if (!match) return html.length;
  const closeEnd = html.indexOf('>', match.index + 2 + tagName.length);
  return closeEnd >= 0 ? closeEnd + 1 : html.length;
}

function findStartTagSpans(html: string, tagNames: readonly string[]): HtmlTagSpan[] {
  const spans: HtmlTagSpan[] = [];
  const len = html.length;
  let i = 0;
  while (i < len) {
    const lt = html.indexOf('<', i);
    if (lt < 0) break;
    if (html.startsWith('<!--', lt)) {
      const commentEnd = html.indexOf('-->', lt + 4);
      i = commentEnd >= 0 ? commentEnd + 3 : len;
      continue;
    }
    const name = readTagNameAt(html, lt);
    if (!name) {
      i = lt + 1;
      continue;
    }
    const tagEnd = findHtmlTagEnd(html, lt);
    if (tagEnd < 0) {
      i = lt + 1;
      continue;
    }
    const afterTag = tagEnd + 1;
    if (tagNames.includes(name)) {
      spans.push({ start: lt, end: afterTag, tagName: name });
    }
    if (name === 'script' || name === 'style') {
      i = findRawTextCloseEnd(html, afterTag, name);
      continue;
    }
    i = afterTag;
  }
  return spans;
}

function findTagAttribute(tag: string, name: string): TagAttributeMatch | undefined {
  const want = name.toLowerCase();
  const len = tag.length;
  let i = 0;
  if (i < len && tag[i] === '<') i++;
  while (i < len && !isAsciiSpace(tag.charCodeAt(i)) && tag[i] !== '>' && tag[i] !== '/') {
    i++;
  }
  while (i < len) {
    while (i < len && isAsciiSpace(tag.charCodeAt(i))) i++;
    if (i >= len || tag[i] === '>' || (tag[i] === '/' && i + 1 < len && tag[i + 1] === '>')) {
      break;
    }
    if (tag[i] === '/') {
      i++;
      continue;
    }
    const nameStart = i;
    while (
      i < len &&
      !isAsciiSpace(tag.charCodeAt(i)) &&
      tag[i] !== '=' &&
      tag[i] !== '>' &&
      tag[i] !== '/'
    ) {
      i++;
    }
    const attrName = tag.slice(nameStart, i).toLowerCase();
    while (i < len && isAsciiSpace(tag.charCodeAt(i))) i++;
    if (i >= len || tag[i] !== '=') {
      continue;
    }
    i++;
    while (i < len && isAsciiSpace(tag.charCodeAt(i))) i++;
    if (i >= len || tag[i] === '>') break;

    const valueStart = i;
    let value = '';
    let valueEnd = i;
    const quote = tag[i];
    if (quote === '"' || quote === "'") {
      i++;
      const contentStart = i;
      while (i < len && tag[i] !== quote) i++;
      value = tag.slice(contentStart, i);
      if (i < len && tag[i] === quote) i++;
      valueEnd = i;
    } else {
      while (
        i < len &&
        !isAsciiSpace(tag.charCodeAt(i)) &&
        tag[i] !== '>' &&
        !(tag[i] === '/' && i + 1 < len && tag[i + 1] === '>')
      ) {
        i++;
      }
      value = tag.slice(valueStart, i);
      valueEnd = i;
    }
    if (attrName === want) {
      return { value, valueStart, valueEnd };
    }
  }
  return undefined;
}

function readTagAttribute(tag: string, name: string): string | undefined {
  const match = findTagAttribute(tag, name);
  return match ? match.value : undefined;
}

function replaceTagAttribute(tag: string, name: string, value: string): string {
  const match = findTagAttribute(tag, name);
  if (!match) return tag;
  return tag.slice(0, match.valueStart) + '"' + value + '"' + tag.slice(match.valueEnd);
}

class ResourceReader {
  private readonly fetch: HTMLResourceFetcher;
  private readonly rootDir: string;
  private readonly cache: Map<string, Uint8Array | undefined> = new Map();
  private totalBytes: number = 0;
  loaded: number = 0;
  missing: number = 0;

  constructor(fetch: HTMLResourceFetcher, rootDir: string) {
    this.fetch = fetch;
    this.rootDir = normalizePosixDir(rootDir);
  }

  async readBytes(path: string): Promise<Uint8Array | undefined> {
    if (!isPathWithinRoot(path, this.rootDir)) {
      return undefined;
    }
    if (this.cache.has(path)) {
      return this.cache.get(path);
    }
    if (this.cache.size >= HTML_INLINE_MAX_FILES || this.totalBytes >= HTML_INLINE_MAX_TOTAL_BYTES) {
      this.missing++;
      return undefined;
    }
    let data: Uint8Array | undefined;
    try {
      data = await this.fetch(path);
    } catch (_) {
      data = undefined;
    }
    const ok =
      data !== undefined &&
      data.byteLength <= HTML_INLINE_MAX_FILE_BYTES &&
      this.totalBytes + data.byteLength <= HTML_INLINE_MAX_TOTAL_BYTES;
    if (ok && data !== undefined) {
      this.cache.set(path, data);
      this.totalBytes += data.byteLength;
      this.loaded++;
      return data;
    }
    this.cache.set(path, undefined);
    this.missing++;
    return undefined;
  }

  async readText(path: string): Promise<string | undefined> {
    const bytes = await this.readBytes(path);
    return bytes ? decodeUtf8(bytes) : undefined;
  }

  async readDataURL(path: string): Promise<string | undefined> {
    const bytes = await this.readBytes(path);
    if (!bytes) return undefined;
    return 'data:' + mimeTypeForResourcePath(path) + ';base64,' + uint8ArrayToBase64(bytes);
  }
}

async function inlineCSS(css: string, dir: string, reader: ResourceReader, depth: number): Promise<string> {
  let out = css;
  if (depth < HTML_INLINE_MAX_IMPORT_DEPTH) {
    const importRe = /@import\s+(?:url\(\s*(?:"([^"]+)"|'([^']+)'|([^"')\s;]+))\s*\)|"([^"]+)"|'([^']+)')([^;]*);/gi;
    const importMatches: CssImportMatch[] = [];
    const seen = new Set<string>();
    let m: RegExpExecArray | null = importRe.exec(out);
    while (m !== null) {
      const whole = m[0];
      const ref = m[1] || m[2] || m[3] || m[4] || m[5] || '';
      const media = (m[6] || '').trim();
      if (!seen.has(whole) && isRelativeResourceRef(ref)) {
        seen.add(whole);
        importMatches.push({ whole, ref, media });
      }
      m = importRe.exec(out);
    }
    for (let i = 0; i < importMatches.length; i++) {
      const entry = importMatches[i];
      const resolved = resolveRelativeResourcePath(dir, entry.ref);
      const sub = await reader.readText(resolved);
      if (sub === undefined) continue;
      const inlined = await inlineCSS(sub, parentDirectoryOf(resolved), reader, depth + 1);
      const wrapped = entry.media && !/^(?:layer(?:\s|\(|$)|supports\s*\()/i.test(entry.media)
        ? '@media ' + entry.media + ' {\n' + inlined + '\n}'
        : inlined;
      out = out.split(entry.whole).join(wrapped);
    }
  }

  const urlRe = /url\(\s*["']?([^"')]+)["']?\s*\)/gi;
  const urlMatches: Array<[string, string]> = [];
  const seenUrls = new Set<string>();
  let um: RegExpExecArray | null = urlRe.exec(out);
  while (um !== null) {
    const whole = um[0];
    const ref = um[1];
    if (!seenUrls.has(whole) && isRelativeResourceRef(ref)) {
      seenUrls.add(whole);
      urlMatches.push([whole, ref]);
    }
    um = urlRe.exec(out);
  }
  for (let i = 0; i < urlMatches.length; i++) {
    const whole = urlMatches[i][0];
    const ref = urlMatches[i][1];
    const dataUrl = await reader.readDataURL(resolveRelativeResourcePath(dir, ref));
    if (dataUrl === undefined) continue;
    out = out.split(whole).join('url("' + dataUrl + '")');
  }
  return out;
}

export async function inlineHTMLFileResources(
  html: string,
  dir: string,
  fetch: HTMLResourceFetcher
): Promise<HTMLInlineResult> {
  const reader = new ResourceReader(fetch, dir);
  let out = html;

  const styleOpenSpans = findStartTagSpans(out, ['style']);
  if (styleOpenSpans.length > 0) {
    let rebuilt = '';
    let cursor = 0;
    const closeStyleRe = /<\/style(?:\s[^>]*)?>/gi;
    for (let i = 0; i < styleOpenSpans.length; i++) {
      const span = styleOpenSpans[i];
      if (span.start < cursor) continue;
      closeStyleRe.lastIndex = span.end;
      const closeMatch = closeStyleRe.exec(out);
      if (!closeMatch) continue;
      const cssBody = out.slice(span.end, closeMatch.index);
      const sheet = await inlineCSS(cssBody, dir, reader, 0);
      if (sheet !== cssBody) {
        const safeSheet = sheet.replace(/<\/style/gi, '<\\/style');
        rebuilt += out.slice(cursor, span.end) + safeSheet + closeMatch[0];
        cursor = closeMatch.index + closeMatch[0].length;
      }
    }
    if (cursor > 0) {
      out = rebuilt + out.slice(cursor);
    }
  }

  const linkSpans = findStartTagSpans(out, ['link']);
  if (linkSpans.length > 0) {
    let rebuilt = '';
    let cursor = 0;
    for (let i = 0; i < linkSpans.length; i++) {
      const span = linkSpans[i];
      const tag = out.slice(span.start, span.end);
      const rel = readTagAttribute(tag, 'rel');
      const href = readTagAttribute(tag, 'href');
      if (!rel || !rel.toLowerCase().includes('stylesheet') || !href || !isRelativeResourceRef(href)) continue;
      const resolved = resolveRelativeResourcePath(dir, href);
      const css = await reader.readText(resolved);
      if (css === undefined) continue;
      const sheet = await inlineCSS(css, parentDirectoryOf(resolved), reader, 0);
      const safeSheet = sheet.replace(/<\/style/gi, '<\\/style');
      const media = readTagAttribute(tag, 'media');
      const mediaTrimmed = media ? media.trim() : '';
      const openStyle = mediaTrimmed ? '<style media="' + escapeHtmlAttr(mediaTrimmed) + '">' : '<style>';
      rebuilt += out.slice(cursor, span.start) + openStyle + '\n' + safeSheet + '\n</style>';
      cursor = span.end;
    }
    if (cursor > 0) {
      out = rebuilt + out.slice(cursor);
    }
  }

  const srcSpans = findStartTagSpans(out, ['img', 'script', 'source', 'audio', 'video', 'input']);
  if (srcSpans.length > 0) {
    let rebuilt = '';
    let cursor = 0;
    for (let i = 0; i < srcSpans.length; i++) {
      const span = srcSpans[i];
      const tag = out.slice(span.start, span.end);
      const src = readTagAttribute(tag, 'src');
      if (!src || !isRelativeResourceRef(src)) continue;
      const dataUrl = await reader.readDataURL(resolveRelativeResourcePath(dir, src));
      if (dataUrl === undefined) continue;
      rebuilt += out.slice(cursor, span.start) + replaceTagAttribute(tag, 'src', dataUrl);
      cursor = span.end;
    }
    if (cursor > 0) {
      out = rebuilt + out.slice(cursor);
    }
  }

  return {
    html: out,
    loaded: reader.loaded,
    missing: reader.missing
  };
}

function skipHtmlPreamble(html: string, start: number): number {
  let pos = start;
  while (pos < html.length) {
    while (pos < html.length && html.charCodeAt(pos) <= 0x20) {
      pos++;
    }
    if (html.startsWith('<!--', pos)) {
      const endComment = html.indexOf('-->', pos + 4);
      if (endComment < 0) return html.length;
      pos = endComment + 3;
      continue;
    }
    if (html.startsWith('<?', pos)) {
      const endPi = html.indexOf('?>', pos + 2);
      if (endPi < 0) return html.length;
      pos = endPi + 2;
      continue;
    }
    if (/^<!doctype\b/i.test(html.slice(pos))) {
      const endDecl = html.indexOf('>', pos + 2);
      if (endDecl < 0) return html.length;
      pos = endDecl + 1;
      continue;
    }
    break;
  }
  return pos;
}

export function wrapIsolatedHTMLFile(
  html: string,
  scriptsEnabled: boolean,
  networkEnabled: boolean,
  dark: boolean
): string {
  const colorScheme = dark ? 'dark' : 'light';
  const scriptSrc = scriptsEnabled
    ? networkEnabled
      ? "script-src * 'unsafe-inline' 'unsafe-eval' data: blob:"
      : "script-src 'unsafe-inline' 'unsafe-eval' data: blob:"
    : "script-src 'none'";
  const cspParts = networkEnabled
    ? [
        "default-src * data: blob: 'unsafe-inline'",
        scriptSrc,
        "object-src 'none'",
        "base-uri 'none'"
      ]
    : [
        "default-src 'none'",
        scriptSrc,
        "style-src 'unsafe-inline' data: blob:",
        "img-src data: blob:",
        "font-src data: blob:",
        "media-src data: blob:",
        "connect-src 'none'",
        "frame-src 'none'",
        "object-src 'none'",
        "base-uri 'none'",
        "form-action 'none'"
      ];
  const metaSpans = findStartTagSpans(html, ['meta']);
  let hasViewportMeta = false;
  for (let i = 0; i < metaSpans.length; i++) {
    const span = metaSpans[i];
    const metaName = readTagAttribute(html.slice(span.start, span.end), 'name');
    if (metaName !== undefined && metaName.trim().toLowerCase() === 'viewport') {
      hasViewportMeta = true;
      break;
    }
  }
  const viewportMeta = hasViewportMeta
    ? ''
    : '<meta name="viewport" content="width=device-width,initial-scale=1">';
  const headInjection =
    '<meta charset="utf-8">' +
    viewportMeta +
    '<meta http-equiv="Content-Security-Policy" content="' + cspParts.join('; ') + '">' +
    '<style>:root{color-scheme:' + colorScheme + ';}</style>';

  const startPos = skipHtmlPreamble(html, 0);
  const afterHtml = matchStartTagAt(html, startPos, 'html');
  if (afterHtml >= 0) {
    const afterHtmlPos = skipHtmlPreamble(html, afterHtml);
    const afterHead = matchStartTagAt(html, afterHtmlPos, 'head');
    if (afterHead >= 0) {
      return html.slice(0, afterHead) + headInjection + html.slice(afterHead);
    }
    return html.slice(0, afterHtml) + '<head>' + headInjection + '</head>' + html.slice(afterHtml);
  }
  const afterBareHead = matchStartTagAt(html, startPos, 'head');
  if (afterBareHead >= 0) {
    return html.slice(0, afterBareHead) + headInjection + html.slice(afterBareHead);
  }
  return '<!doctype html><html><head>' + headInjection + '</head><body>' + html + '</body></html>';
}
