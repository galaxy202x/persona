// Project Hub 0.7.0 bridge layer: passes string-keyed maps strictly and does not cache external state.
function bridge() {
  if (!window.persona) throw new Error('请从 Persona 打开项目工作台，或使用原生回退页面。');
  return window.persona;
}

function stringParams(params = {}) {
  const out = {};
  for (const [k, v] of Object.entries(params || {})) {
    if (v === undefined || v === null) continue;
    out[k] = typeof v === 'boolean' ? (v ? 'true' : 'false') : String(v);
  }
  return out;
}

export async function query(name, params = {}) {
  const p = bridge();
  const base = stringParams(params);
  if (new TextEncoder().encode(JSON.stringify(base)).length >= 65536) {
    throw new Error('查询参数超过 64 KiB，请精简后重试。');
  }
  async function request(args) {
    const result = await (p.data?.query ? p.data.query(name, args) : p.ui.query(name, args));
    return result?.data ?? result;
  }
  for (let attempt = 0; attempt < 3; attempt++) {
    let page = await request(base);
    if (typeof page?.chunk !== 'string') return page;
    const {version} = page;
    const seen = new Set();
    const chunks = [page.chunk];
    let changed = false;
    while (page.next) {
      if (seen.has(page.next)) throw new Error('分页游标重复，请刷新。');
      seen.add(page.next);
      page = await request({...base, cursor: page.next, version});
      if (typeof page?.chunk !== 'string' || page.version !== version) {
        changed = true;
        break;
      }
      chunks.push(page.chunk);
    }
    if (!changed) return JSON.parse(chunks.join(''));
  }
  throw new Error('数据持续更新，请稍后刷新。');
}

export async function invoke(name, params = {}) {
  const p = bridge();
  const clean = stringParams(params);
  if (new TextEncoder().encode(JSON.stringify(clean)).length >= 16384) {
    throw new Error('请求参数超过 16 KiB，请精简内容后提交。');
  }
  return p.actions?.invoke ? p.actions.invoke(name, clean) : p.ui.action(name, clean);
}

export async function copy(value) {
  const p = bridge();
  if (p.clipboard?.copy) return p.clipboard.copy(value);
  if (navigator.clipboard?.writeText) return navigator.clipboard.writeText(value);
  throw new Error('当前设备无法复制，请长按内容手动复制。');
}

let themeOverride = null;

export function getScheme() {
  return document.documentElement.dataset.scheme || 'dark';
}

export function setThemeOverride(scheme) {
  themeOverride = scheme === 'light' ? 'light' : 'dark';
  document.documentElement.dataset.scheme = themeOverride;
  return themeOverride;
}

export function toggleTheme() {
  return setThemeOverride(getScheme() === 'dark' ? 'light' : 'dark');
}

export function subscribe(refresh) {
  const p = window.persona;
  const root = document.documentElement;
  const applyTheme = t => {
    if (!themeOverride) {
      const isDark = typeof t?.dark === 'boolean' ? t.dark : true;
      root.dataset.scheme = isDark ? 'dark' : 'light';
    }
    for (const [k, v] of Object.entries(t?.vars ?? t?.tokens ?? {})) {
      if (k.startsWith('--p-') && typeof v === 'string') root.style.setProperty(k, v);
    }
  };
  applyTheme(p?.theme);
  p?.theme?.subscribe?.(applyTheme);
  p?.events?.subscribe?.('ui.invalidate', refresh);
}
