// Display only. Keep the id the provider supplied for copying, selection and requests.
// The same examples are exercised by server/internal/modelname and web/src/lib/model-display.ts.
const tiers: string[] = ['opus', 'sonnet', 'haiku', 'fable'];

export function cleanModelRef(raw: string): string {
  let value = raw.replace(/\x1b\[[\d;]*[@-~]/g, '');
  const at = value.toLowerCase().indexOf(' and saved as ');
  if (at > 0) value = value.slice(0, at);
  return value.replace(/^[\s\x60*"']+|[\s\x60*"']+$/g, '');
}

const windowSuffix = /(?:\[(\d+(?:\.\d+)?[km])\]|\(\s*(\d+(?:\.\d+)?[km])\s+context\s*\))$/i;

export function modelContextSize(raw: string): string {
  const match = windowSuffix.exec(cleanModelRef(raw));
  return match && match.index > 0 ? (match[1] || match[2]).toUpperCase() : '';
}

const snapshotDateSuffix = /-(?:\d{8}|\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01]))(?:-\d{1,2})?$/;

function core(value: string): string {
  if (!value || (value.startsWith('<') && value.endsWith('>'))) return '';
  let name = value.replace(windowSuffix, '').trim().replace(/\/+$/, '');
  name = name.slice(name.lastIndexOf('/') + 1).replace(/^~/, '').replace(/^(?:[a-z]{1,8}\.)?anthropic\./i, '');
  const vertex = name.lastIndexOf('@');
  if (vertex > 0) name = name.slice(0, vertex);
  name = name.replace(/-v\d+:\d+$/i, '');
  return name.replace(snapshotDateSuffix, (m: string, offset: number) => (offset > 0 ? '' : m)) || name;
}

function upperFirst(value: string): string {
  return value.charAt(0).toUpperCase() + value.slice(1);
}

function word(value: string): string {
  if (value === 'deepseek') return 'DeepSeek';
  if (value === 'minimax') return 'MiniMax';
  if (value === 'openai') return 'OpenAI';
  if (/^o\d+$/.test(value)) return value;
  if (/^[b-df-hj-np-tv-xz]{1,4}$|^\d+[bkm]$/.test(value)) return value.toUpperCase();
  return upperFirst(value);
}

function claudeName(value: string): string {
  if (tiers.includes(value)) return upperFirst(value);
  if (!value.startsWith('claude-')) return '';
  const parts = value.slice(7).split('-');
  const tier = tiers.includes(parts[0]) ? parts.shift() : parts.pop();
  if (!tier || !tiers.includes(tier) || !parts.every((p: string) => /^\d{1,2}$/.test(p))) return '';
  return (upperFirst(tier) + ' ' + parts.join('.')).trim();
}

function friendly(name: string): string {
  const low = name.toLowerCase();
  const claude = claudeName(low);
  if (claude) return claude;
  if (low.startsWith('gpt-')) {
    const parts = low.slice(4).split('-');
    if (parts.every((p: string) => !!p)) return 'GPT-' + parts.map((p: string, i: number) => i ? upperFirst(p) : p).join(' ');
  }
  if (/\s/.test(name)) return name.split(/\s+/).map((w: string) => /^[a-z0-9.]+$/.test(w) ? word(w) : w).join(' ');
  if (name !== low) return name;
  return name.split(/[-_:]+/).filter((p: string) => !!p).map(word).join(' ');
}

export function modelDisplayName(id: string): string {
  return friendly(core(cleanModelRef(id)));
}

const geminiTiers: string[] = ['flash', 'pro', 'ultra', 'nano', 'lite', 'thinking', 'exp', 'preview', 'experimental'];
const compactQualifier = /^(.*?)\s*[(（\[]([^()（）\[\]]*)[)）\]]\s*$/;
const compactSize = /^(\d+(?:\.\d+)?)\s*([km])(?:\s*(?:context|ctx|tokens?|上下文|コンテキスト))?$/i;

function isVerToken(value: string): boolean {
  return /^\d[\d.]*$/.test(value);
}

function isAlphaWord(value: string): boolean {
  return /^[a-z]+$/i.test(value);
}

function compactCore(words: string[]): string {
  if (!words.length) return '';
  if (words.length === 1) {
    return words[0].toLowerCase().startsWith('minimax-') && words[0].length > 8 ? words[0].slice(8) : words[0];
  }
  const first = words[0].toLowerCase();
  const rest = words.slice(1);
  if (first === 'claude' && tiers.includes(rest[0].toLowerCase())) return rest.join(' ');
  if (first === 'gemini') {
    if (rest.length >= 2 && rest[0].toLowerCase() === 'pro' && rest[1].toLowerCase() === 'orchestrator') return rest.slice(1).join(' ');
    if (rest[0].toLowerCase() === 'orchestrator') return rest.join(' ');
    if (rest.length >= 2 && isVerToken(rest[0])) {
      if (rest.length === 2 && isAlphaWord(rest[1]) && !geminiTiers.includes(rest[1].toLowerCase())) return rest[1];
      return rest.join(' ');
    }
  }
  if (first === 'doubao' && rest[0].toLowerCase() === 'seed') {
    return (rest.length >= 3 && rest[rest.length - 1].toLowerCase() === 'thinking' ? rest.slice(0, -1) : rest).join(' ');
  }
  if (first === 'deepseek') return 'DS ' + rest.join(' ');
  if (first === 'kimi') {
    return (rest.length >= 2 && rest[rest.length - 1].toLowerCase() === 'thinking' ? rest.slice(0, -1) : rest).join(' ');
  }
  if (first === 'minimax') {
    return (rest.length >= 2 && rest[rest.length - 1].toLowerCase() === 'highspeed' ? rest.slice(0, -1) : rest).join(' ');
  }
  if (first === 'qwen' && rest.length >= 2 && rest.some(isAlphaWord)) return rest.join(' ');
  if (first.startsWith('gpt-') && words[0].length > 4 && rest.some(isAlphaWord)) {
    return words[0].slice(4) + ' ' + rest.join(' ');
  }
  return words.join(' ');
}

/** Deterministic, display-only shortened model name for narrow mobile pills when the full name overflows. */
export function modelCompactDisplayName(id: string): string {
  const cleaned = cleanModelRef(id);
  if (!cleaned || (cleaned.startsWith('<') && cleaned.endsWith('>'))) return '';
  let size = modelContextSize(cleaned);
  const base = cleaned.replace(windowSuffix, '').trim();
  let name = /\s/.test(base)
    ? base.split(/\s+/).map((w: string) => /^[a-z0-9.]+$/.test(w) ? word(w) : w).join(' ')
    : modelDisplayName(base);
  if (!name) return '';
  const q = compactQualifier.exec(name);
  if (q && q[1].trim()) {
    const qSize = compactSize.exec(q[2].trim());
    if (!size && qSize) size = qSize[1] + qSize[2].toUpperCase();
    name = q[1].trim();
  }
  const words = name.split(/\s+/).filter((p: string) => !!p);
  if (!size && words.length > 1 && /^\d+(?:\.\d+)?[km]$/i.test(words[words.length - 1])) {
    size = words.pop()!.toUpperCase();
  }
  const short = compactCore(words);
  return size && short ? short + ' ' + size : short;
}

function tierOrRoute(short: string, long: string): boolean {
  return (tiers.includes(short) && claudeName(long).toLowerCase().startsWith(short)) ||
    (short.includes('-') && long.endsWith('-' + short));
}

function modelKey(value: string): string {
  return value.toLowerCase().split(/[\s_-]+/).filter((p: string) => !!p).join('-');
}

export function sameModelId(a: string, b: string): boolean {
  const left = core(cleanModelRef(a)), right = core(cleanModelRef(b));
  const x = modelKey(left), y = modelKey(right);
  if (!x || !y) return false;
  if (x === y || tierOrRoute(x, y) || tierOrRoute(y, x)) return true;
  const label = modelKey(friendly(left));
  return !!label && label === modelKey(friendly(right));
}

// A catalog can provide a human title of its own. Keep it, except for a size qualifier.
export function catalogModelName(id: string, name: string): string {
  const label = cleanModelRef(name);
  if (!label || label.toLowerCase() === id.toLowerCase() ||
    label.toLowerCase() === id.slice(id.lastIndexOf('/') + 1).toLowerCase()) return modelDisplayName(id);
  return label.replace(/\s*[(（\[]\s*\d+(?:\.\d+)?\s*[km]\s*(?:context|ctx|tokens?|上下文|コンテキスト)?\s*[)）\]]$/i, '') || modelDisplayName(id);
}

export function explicitEffort(value: string): string {
  const effort = value.trim();
  return effort.toLowerCase() === 'auto' ? '' : effort;
}

export function modelRowDescription(description: string, id: string, efforts: readonly string[], t: (key: string) => string): string {
  const caption = description.split(/\s*·\s*/).filter((part: string) => !/^from gateway\.?$/i.test(part.trim()))
    .join(' · ').trim();
  const size = modelContextSize(id);
  const window = size && !caption.toUpperCase().includes(size) ? t('rm_context').replace('{value}', size) : '';
  if (caption || window) return [caption, window].filter((v: string) => !!v).join(' · ');
  const choices = efforts.filter((key: string) => !!explicitEffort(key)).map((key: string) =>
    ['low', 'medium', 'high', 'xhigh', 'max'].includes(key) ? t(key) : key);
  if (!choices.length) return t('rm_desc_no_efforts');
  if (choices.length === 1) return t('rm_desc_effort').replace('{level}', choices[0]);
  return t('rm_desc_efforts').replace('{from}', choices[0]).replace('{to}', choices[choices.length - 1]);
}

export function contextAmount(tokens: number): string {
  if (tokens < 1000) return String(tokens);
  const unit = tokens >= 1000000 ? 1000000 : 1000;
  return String(Math.round(tokens * 10 / unit) / 10) + (unit === 1000000 ? 'M' : 'K');
}

export function contextMeter(tokens: number, window: number, t: (key: string) => string): string {
  if (!Number.isFinite(tokens) || tokens <= 0) return '';
  const label = t(window > 0 ? 'rm_meter_share' : 'rm_meter').replace('{tokens}', contextAmount(tokens));
  return window > 0 ? label.replace('{percent}', String(Math.min(100, Math.round(tokens * 100 / window)))) : label;
}

/** Keeps a gateway's reported model owner distinct from the model ID and connection name (#34895). */
export function formatModelSourceDetail(
  ownedBy: string | undefined,
  detail: string,
  formatOwner: (owner: string) => string
): string {
  const clean = (ownedBy || '').trim();
  const trimmedDetail = (detail || '').trim();
  if (!clean) return trimmedDetail;
  const label = formatOwner(clean).trim();
  if (!label) return trimmedDetail;
  return trimmedDetail ? label + ' · ' + trimmedDetail : label;
}

export interface SearchableModelCatalogEntry {
  readonly id: string;
  readonly name: string;
  readonly resolved?: string;
  readonly aliases?: readonly string[];
  readonly description?: string;
  readonly ownedBy?: string;
}

/** Case-insensitive multi-word AND match across model fields, reported owner, and provider name (#34895). */
export function matchesModelCatalogQuery(
  entry: SearchableModelCatalogEntry,
  providerName: string,
  query: string
): boolean {
  const cleanQuery = (query || '').trim().toLowerCase();
  if (!cleanQuery) return true;
  const words = cleanQuery.split(/\s+/).filter((w: string) => !!w);
  if (words.length === 0) return true;
  const parts: string[] = [
    entry.name || '',
    entry.id || '',
    entry.resolved || '',
    entry.description || '',
    entry.ownedBy || '',
    providerName || ''
  ];
  if (entry.aliases) {
    for (let i = 0; i < entry.aliases.length; i += 1) {
      parts.push(entry.aliases[i]);
    }
  }
  const haystack = parts.join(' ').toLowerCase();
  for (let i = 0; i < words.length; i += 1) {
    if (!haystack.includes(words[i])) return false;
  }
  return true;
}

export interface SessionModelFacts {
  picked: string;
  launcher: string;
  answered: string;
  effort: string;
  window: string;
}

export function sessionModelFacts(session: Record<string, Object>, info: Record<string, Object>,
  t: (key: string) => string): SessionModelFacts {
  const raw = session['model_pick'];
  const pick = raw && typeof raw === 'object' && !Array.isArray(raw) ? raw as Record<string, Object> : undefined;
  const requested = pick && (typeof pick['launcher'] === 'string' || typeof pick['model'] === 'string') ? pick['model'] || '' : session['requested_model'];
  const id = typeof requested === 'string' ? requested : '';
  const name = modelDisplayName(id);
  const picked = name ? (id === name ? name : name + ' · ' + id) : requested === '' ? t('rm_default_row') : '';
  const value = (key: string): string => {
    if (typeof info[key] === 'string' && info[key]) return info[key] as string;
    return typeof session[key] === 'string' ? session[key] as string : '';
  };
  const channel = typeof pick?.['channel'] === 'string' ? pick['channel'] as string : value('channel');
  const launcher = [value('launcher'), channel].filter((word: string) => !!word).join(' · ');
  const effort = explicitEffort(value('effort'));
  const size = info['context_window'] || session['context_window'];
  return { picked, launcher, answered: value('model'),
    effort: ['low','medium','high','xhigh','max'].includes(effort) ? t(effort) : effort,
    window: typeof size === 'number' && Number.isFinite(size) && size > 0 ? contextAmount(size) : '' };
}
