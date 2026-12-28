import {query, invoke, subscribe, copy, getScheme, toggleTheme} from './bridge.js';
import {svg, AGENT_STATES, ROLE_META, edgeStrength, edgeNoun, mountAgentCanvas} from './dag.js';

const app = document.getElementById('app');
const sheet = document.getElementById('sheet');
const cmdk = document.getElementById('cmdk');
const notice = document.getElementById('notice');

const STATUS_LABELS = {active: '进行中', paused: '已暂停', archived: '已归档'};
const RECORD_COLUMNS = {
  decisions: '拍板决策',
  metrics: '指标口径',
  facts: '事实与避坑',
  pinned: '常驻必读'
};
const POLICY_RULES = {
  yellow: '黄灯 · 安全自动 / 变更待确认',
  green: '绿灯 · 自治优先',
  red: '红灯 · 人工拍板'
};
const TARGET_STATUS = {
  improving: {label: '改进中', tone: 'blue'},
  on_track: {label: '正常', tone: 'cyan'},
  at_risk: {label: '有风险', tone: 'amber'},
  achieved: {label: '已达标', tone: 'green'}
};
const FAIL_RUN_STATES = new Set(['异常', '失败', '已拦截', '超时待核实']);

const EXPLAINER_PIPELINE_TPL = JSON.stringify({
  kind: 'pipeline',
  summary: '梳理请求从入口到落盘的处理主链与关键取舍',
  steps: [
    {
      title: '读取与校验输入',
      goal: '拦截非法参数，确保后续逻辑只处理可信结构',
      files: ['internal/desk/bundle.go'],
      detail: '按白名单校验查询名、动作名和字符串字典大小，拒绝超限与未声明动作。',
      tradeoff: '宁可提前返回清晰报错，也不在深层逻辑静默兜底。'
    },
    {
      title: '聚合摘要与拍板清单',
      goal: '把高频信息压缩到首屏可一眼扫清的密度',
      files: ['internal/desk/digest.go', 'internal/desk/charter.go'],
      detail: '从活跃会话、交互卡和原则文档提取成果、待拍板四分组与就绪度。',
      tradeoff: '默认只返回近 20 条会话，历史记录按需再加载。'
    },
    {
      title: '受控写回与复验',
      goal: '保护高危边界与历史数据兼容性',
      files: ['internal/desk/projects.go', 'bundle_test.go'],
      detail: '高危权限卡只在原生界面确认；所有状态更新保留旧版字段向后兼容。',
      tradeoff: '牺牲一点点一键便捷性，换取清晰可控的安全边界。'
    }
  ]
}, null, 2);

const EXPLAINER_TRADEOFFS_TPL = JSON.stringify({
  kind: 'tradeoffs',
  summary: '对比两种方案在维护成本、可读性与性能上的取舍',
  options: [
    {
      name: '方案 A：首屏聚焦成果与拍板（推荐）',
      recommended: true,
      summary: '打开项目默认展示成果汇总、待拍板四分组和可测目标，拓扑退居次级视图。',
      pros: ['一眼看到需要人介入的重点', '手机与桌面体验一致', '无额外布局写入请求'],
      cons: ['查看完整历史拓扑需多点一次切换']
    },
    {
      name: '方案 B：默认铺开全量拓扑画布',
      recommended: false,
      summary: '所有会话与连线在进入项目时全部平铺展示。',
      pros: ['全局连接关系直观'],
      cons: ['信息噪音大，手机端阅读困难', '容易把注意力消耗在过程而非结果上']
    }
  ]
}, null, 2);

const GLYPHS = {
  logo: 'M4 5h6v6H4zM14 5h6v6h-6zM4 14h6v5H4zM14 14h6v5h-6z',
  refresh: 'M20 10A8 8 0 1 0 20 15M20 4v6h-6',
  project: 'M3 5h7l2 2h9v12H3zM3 10h18',
  overview: 'M4 4h7v7H4zM13 4h7v4h-7zM13 10h7v10h-7zM4 13h7v7H4z',
  ask: 'M12 3 22 12 12 21 2 12ZM12 8v5M12 16v.1',
  agent: 'M13 2 4 14h7l-1 8 9-12h-7Z',
  search: 'M17 10a7 7 0 1 1-14 0 7 7 0 1 1 14 0M15 15l6 6',
  plus: 'M12 5v14M5 12h14',
  close: 'M5 5l14 14M19 5 5 19',
  arrow: 'M4 12h16M14 6l6 6-6 6',
  back: 'M20 12H4M10 6l-6 6 6 6',
  note: 'M5 3h10l4 4v14H5zM9 10h6M9 14h6M9 18h4',
  kb: 'M3 5q5-2 9 1 4-3 9-1v14q-5-2-9 1-4-3-9-1zM12 6v14',
  clock: 'M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0M12 7v5l3 2',
  arrowUp: 'M6 18 18 6M7 6h11v11',
  sun: 'M12 4v2M12 18v2M4 12h2M18 12h2M6.3 6.3l1.4 1.4M16.3 16.3l1.4 1.4M17.7 6.3l-1.4 1.4M7.7 16.3l-1.4 1.4M12 8a4 4 0 1 0 0 8 4 4 0 1 0 0-8Z',
  moon: 'M20 14.5A8 8 0 1 1 9.5 4a6.5 6.5 0 0 0 10.5 10.5Z',
  layout: 'M3 3h7v7H3zM14 3h7v5h-7zM14 12h7v9h-7zM3 14h7v7H3z',
  fit: 'M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5',
  target: 'M12 2v4M12 18v4M2 12h4M18 12h4M12 8a4 4 0 1 0 0 8 4 4 0 1 0 0-8Z',
  play: 'M6 4l14 8-14 8Z',
  pause: 'M7 5h3v14H7zM14 5h3v14h-3z',
  send: 'M22 2 11 13M22 2l-7 20-4-9-9-4Z',
  sliders: 'M4 6h16M4 12h16M4 18h16M8 4v4M16 10v4M11 16v4',
  shield: 'M12 3 5 6v6c0 5 3.5 8 7 9 3.5-1 7-4 7-9V6l-7-3Zm-2 9 2 2 4-4',
  check: 'M5 13l4 4L19 7',
  book: 'M4 5a2 2 0 0 1 2-2h12v18H6a2 2 0 0 1-2-2V5Zm4 3h8M8 12h8M8 16h5',
  layers: 'M12 3 2 8l10 5 10-5-10-5Zm0 10L2 8m10 5 10-5M2 13l10 5 10-5M2 18l10 5 10-5',
  list: 'M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01',
  copy: 'M9 9h10v10H9zM5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1',
  prev: 'M15 6l-6 6 6 6',
  next: 'M9 6l6 6-6 6',
  chart: 'M4 19h16M7 16V9M12 16V5M17 16v-4'
};

function icon(name, size = 15) {
  const node = svg('svg', {viewBox: '0 0 24 24', width: size, height: size, 'aria-hidden': 'true', class: 'icon'});
  node.append(svg('path', {d: GLYPHS[name] || GLYPHS.overview}));
  return node;
}

function add(node, ...content) {
  node.append(...content.flat().filter(x => x != null && x !== false));
  return node;
}

function el(tag, cls, ...content) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  return add(n, ...content);
}
const div = (cls, ...v) => el('div', cls, ...v);
const row = (...v) => div('row', ...v);
const bar = (...v) => div('bar', ...v);
const hint = (...v) => el('small', 'dim', ...v);
const pill = (text, tone = '') => el('span', `pill ${tone}`.trim(), text);
function lockIcon(size = 12) {
  const node = svg('svg', {viewBox: '0 0 24 24', width: size, height: size, 'aria-hidden': 'true', class: 'icon lock-icon'});
  node.append(
    svg('rect', {x: 4, y: 11, width: 16, height: 10, rx: 2}),
    svg('path', {d: 'M7 11V7a5 5 0 0 1 10 0v4'})
  );
  return node;
}
const lockPill = (text, tone = 'red') => el('span', `pill ${tone} lock-pill`.trim(), lockIcon(12), el('span', '', text));
const arr = v => (Array.isArray(v) ? v : []);
const joinLines = items => arr(items).join('\n');

function fmtDate(s) {
  if (!s || String(s).startsWith('0001')) return '';
  const d = new Date(s);
  if (Number.isNaN(d.getTime())) return String(s);
  return d.toLocaleString('zh-CN', {month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit'});
}

function splitAgentKey(key) {
  const s = String(key || '');
  const idx = s.indexOf('/');
  if (idx <= 0 || idx >= s.length - 1 || s.startsWith('plan/')) return ['', ''];
  return [s.slice(0, idx), s.slice(idx + 1)];
}

function btn(label, handler, cls = '', glyph = '', title = '') {
  const b = el('button', `btn ${cls}`.trim(), glyph && icon(glyph, 14), label);
  b.type = 'button';
  if (title) {
    b.title = title;
    if (!label) b.setAttribute('aria-label', title);
  }
  b.onclick = handler;
  return b;
}

function iconBtn(label, glyph, handler, cls = 'ghost') {
  return btn('', handler, `icon-only ${cls}`, glyph, label);
}

function appendInline(parent, text) {
  const parts = String(text || '').split(/(`[^`]+`|\*\*[^*]+\*\*)/g);
  for (const [i, part] of parts.entries()) {
    if (!part) continue;
    if (i % 2 === 0) parent.append(part);
    else if (part.startsWith('`')) parent.append(el('code', '', part.slice(1, -1)));
    else parent.append(el('strong', '', part.slice(2, -2)));
  }
}

function markdown(text) {
  const body = div('markdown');
  const lines = String(text || '').replace(/\r\n/g, '\n').split('\n');
  let inCode = false;
  let codeBuf = [];
  let listEl = null;

  const flushList = () => { listEl = null; };
  const flushCode = () => {
    body.append(el('pre', 'md-pre', el('code', '', codeBuf.join('\n'))));
    codeBuf = [];
  };

  for (const raw of lines) {
    if (raw.trim().startsWith('```')) {
      flushList();
      if (inCode) { flushCode(); inCode = false; }
      else inCode = true;
      continue;
    }
    if (inCode) {
      codeBuf.push(raw);
      continue;
    }
    const line = raw.trimEnd();
    if (!line.trim()) {
      flushList();
      continue;
    }
    if (/^---+$/.test(line.trim())) {
      flushList();
      body.append(el('hr', 'md-hr'));
      continue;
    }
    const hm = line.match(/^(#{1,5})\s+(.*)$/);
    if (hm) {
      flushList();
      const tag = hm[1].length <= 2 ? 'h3' : 'h4';
      const h = el(tag);
      appendInline(h, hm[2]);
      body.append(h);
      continue;
    }
    if (line.startsWith('> ')) {
      flushList();
      const bq = el('blockquote', 'md-quote');
      appendInline(bq, line.slice(2));
      body.append(bq);
      continue;
    }
    const lm = line.match(/^\s*[-*]\s+(.*)$/);
    if (lm) {
      if (!listEl) {
        listEl = el('ul', 'md-list');
        body.append(listEl);
      }
      const li = el('li');
      appendInline(li, lm[1]);
      listEl.append(li);
      continue;
    }
    flushList();
    const p = el('p');
    appendInline(p, line);
    body.append(p);
  }
  if (inCode && codeBuf.length) flushCode();
  return body;
}

// ================= Global View State & Local Telemetry =================
const VALID_SUBVIEWS = new Set(['topology', 'overview', 'charter', 'routines', 'knowledge']);
const VALID_TOPOLOGY_MODES = new Set(['canvas', 'list']);
const VALID_CANVAS_FILTERS = new Set(['', 'active', 'needs_you', 'error', 'waiting']);

let project = '';
let data = null;
let catalogCache = {machines: [], launchers: [], leaders: [], sessions: [], interactions: [], degraded: []};
// View preferences: in-memory frontend state persisted to backend usage.json (zero browser storage).
let uiPrefs = {last_subview: 'topology', topology_mode: 'canvas', canvas_filter: '', canvas_zoom: 0};
let uiPrefsHydrated = false;
let prefsTimer = null;
let pendingPrefsPatch = {};

let subview = 'topology'; // topology (default landing view) | overview | charter | routines | knowledge
let topologyMode = 'canvas'; // canvas (default) | list (lightweight list toggle)
let selected = ''; // Node key currently expanded in the right-hand inspector
let leaderDrawerProject = ''; // Project ID currently open in the embedded right-hand leader chat drawer
let leaderDrawerMeta = null; // Optional initial hints (project name / leader title / path)
const leaderConvCache = new Map(); // projectId -> leader_conversation query result
let showInferredEdges = true; // Top-of-canvas quick toggle: show inferred relations
let pendingGlobalLayoutInfo = null; // Pending callback metadata after triggering global evolution auto-layout
let selectedCharterKind = '';
let canvasFilter = ''; // '' | active | needs_you | error | waiting
let includeHistory = false;
let viewScopeAll = false;
let recordCol = '';
let showObsoleteRecords = false;
let homeSearch = '';
let homeFilter = '';
let pendingFocusDecisions = false;
let canvasCtrl = null;
let viewport = {x: 0, y: 0, scale: 1, initialized: false};
const localLayouts = new Map(); // Local view-state coordinates kept in current page memory only
const explainerStates = new Map(); // recordId -> {step: number, playing: boolean, timer: any}
let activeExplainerId = '';

// Local-only sanitized telemetry state: visibility-based dwell tracking, throttled batch flushing, silent fallback on failure.
let activeTelemetryView = '';
let viewVisibleSince = 0;
let viewDwellAccum = 0;
let viewInteracted = false;
let sessionStartTracked = false;
let usageQueue = [];
let usageFlushTimer = null;
let usageFlushing = false;

let loadingSeq = 0;
let busy = false;
let dirty = false;
let hiddenRefresh = false;
let refreshTimer = null;
let toastTimer = null;

function hydrateUIPrefs(prefs) {
  if (uiPrefsHydrated || !prefs || typeof prefs !== 'object') return;
  uiPrefsHydrated = true;
  if (VALID_SUBVIEWS.has(prefs.last_subview)) {
    uiPrefs.last_subview = prefs.last_subview;
    subview = prefs.last_subview;
  }
  if (VALID_TOPOLOGY_MODES.has(prefs.topology_mode)) {
    uiPrefs.topology_mode = prefs.topology_mode;
    topologyMode = prefs.topology_mode;
  }
  if (VALID_CANVAS_FILTERS.has(prefs.canvas_filter)) {
    uiPrefs.canvas_filter = prefs.canvas_filter;
    canvasFilter = prefs.canvas_filter;
  }
  const z = Number(prefs.canvas_zoom || 0);
  if (Number.isFinite(z) && z >= 0.25 && z <= 2.0) {
    uiPrefs.canvas_zoom = Math.round(z * 100) / 100;
  }
}

function persistUIPrefs(patch, delay = 260) {
  if (!patch || typeof patch !== 'object') return;
  if ('last_subview' in patch && VALID_SUBVIEWS.has(patch.last_subview)) {
    uiPrefs.last_subview = patch.last_subview;
    pendingPrefsPatch.last_subview = patch.last_subview;
  }
  if ('topology_mode' in patch && VALID_TOPOLOGY_MODES.has(patch.topology_mode)) {
    uiPrefs.topology_mode = patch.topology_mode;
    pendingPrefsPatch.topology_mode = patch.topology_mode;
  }
  if ('canvas_filter' in patch && VALID_CANVAS_FILTERS.has(patch.canvas_filter)) {
    uiPrefs.canvas_filter = patch.canvas_filter;
    pendingPrefsPatch.canvas_filter = patch.canvas_filter;
  }
  if ('canvas_zoom' in patch) {
    const z = Number(patch.canvas_zoom);
    if (Number.isFinite(z) && z >= 0) {
      const clean = z === 0 ? 0 : Math.round(Math.max(0.25, Math.min(2.0, z)) * 100) / 100;
      uiPrefs.canvas_zoom = clean;
      pendingPrefsPatch.canvas_zoom = String(clean);
    }
  }
  clearTimeout(prefsTimer);
  prefsTimer = setTimeout(() => {
    const payload = pendingPrefsPatch;
    pendingPrefsPatch = {};
    if (!Object.keys(payload).length) return;
    invoke('save_ui_prefs', payload).catch(() => {});
  }, delay);
}

function pauseViewDwell() {
  if (viewVisibleSince > 0) {
    viewDwellAccum += Math.max(0, Date.now() - viewVisibleSince);
    viewVisibleSince = 0;
  }
}

function resumeViewDwell() {
  if (!document.hidden && activeTelemetryView && viewVisibleSince === 0) {
    viewVisibleSince = Date.now();
  }
}

function enqueueUsageEvent(ev) {
  if (!ev || !ev.kind || !ev.target) return;
  // Coalesce identical click/interaction events to reduce reporting frequency during rapid input.
  if (ev.kind !== 'view_enter' && ev.kind !== 'view_leave') {
    const prev = usageQueue.find(x => x.kind === ev.kind && x.target === ev.target && (x.count || 1) < 100);
    if (prev) {
      prev.count = (prev.count || 1) + 1;
      scheduleUsageFlush();
      return;
    }
  }
  if (usageQueue.length >= 64) usageQueue.shift();
  usageQueue.push(ev);
  scheduleUsageFlush();
}

function scheduleUsageFlush() {
  if (usageQueue.length >= 12) {
    flushUsage();
    return;
  }
  if (usageFlushTimer) return;
  usageFlushTimer = setTimeout(() => {
    usageFlushTimer = null;
    flushUsage();
  }, 1800);
}

async function flushUsage() {
  if (usageFlushing || !usageQueue.length) return;
  clearTimeout(usageFlushTimer);
  usageFlushTimer = null;
  const batch = usageQueue.splice(0, 32);
  usageFlushing = true;
  try {
    await invoke('track_usage', {events: JSON.stringify(batch)});
  } catch (_) {
    // Degrade silently when telemetry reporting fails so user interactions are never disrupted.
  } finally {
    usageFlushing = false;
    if (usageQueue.length) scheduleUsageFlush();
  }
}

function enterTelemetryView(nextView) {
  if (!nextView || nextView === activeTelemetryView) return;
  if (activeTelemetryView) {
    pauseViewDwell();
    const dwell = Math.min(1800000, Math.max(0, Math.round(viewDwellAccum)));
    enqueueUsageEvent({
      kind: 'view_leave',
      target: activeTelemetryView,
      dwell_ms: dwell,
      bounced: !viewInteracted
    });
  }
  activeTelemetryView = nextView;
  viewDwellAccum = 0;
  viewInteracted = false;
  viewVisibleSince = document.hidden ? 0 : Date.now();
  const isStart = !sessionStartTracked;
  sessionStartTracked = true;
  enqueueUsageEvent({
    kind: 'view_enter',
    target: nextView,
    session_start: isStart
  });
}

function trackUsage(kind, target) {
  if (!kind || !target) return;
  if (kind !== 'view_enter' && kind !== 'view_leave') viewInteracted = true;
  enqueueUsageEvent({kind, target});
}

document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    pauseViewDwell();
    if (activeTelemetryView && viewDwellAccum > 0) {
      const dwell = Math.min(1800000, Math.max(0, Math.round(viewDwellAccum)));
      viewDwellAccum = 0;
      enqueueUsageEvent({kind: 'view_leave', target: activeTelemetryView, dwell_ms: dwell, bounced: false});
    }
    flushUsage();
  } else {
    resumeViewDwell();
  }
});

function stopAllExplainerTimers() {
  for (const st of explainerStates.values()) {
    if (st.timer) {
      clearInterval(st.timer);
      st.timer = null;
    }
    st.playing = false;
  }
}

function toast(text) {
  clearTimeout(toastTimer);
  const host = sheet.open ? sheet : cmdk.open ? cmdk : document.body;
  host.append(notice);
  notice.textContent = text;
  toastTimer = setTimeout(() => { notice.textContent = ''; }, 4200);
}

const failure = e => toast(e?.message || '操作未完成，请核对后重试。');

function copier(label, text) {
  const b = el('button', 'link-btn', icon('copy', 12), label);
  b.type = 'button';
  b.onclick = e => {
    e.stopPropagation();
    copy(text).then(() => toast('已复制到剪贴板'), failure);
  };
  return b;
}

// Sandbox root fallback guard: never allow native scheme link navigation to trigger iframe pagehide -> crash.
document.addEventListener('click', e => {
  const link = e.target?.closest?.('a[href^="persona:"]');
  if (!link) return;
  e.preventDefault();
  e.stopPropagation();
  toast('沙箱模式不支持直接协议跳转，请使用内嵌抽屉或复制原生直达地址。');
}, true);

function leaderDirectUrl(leaderOrCard) {
  if (!leaderOrCard) return '';
  if (leaderOrCard.direct_path) return String(leaderOrCard.direct_path);
  if (leaderOrCard.leader_direct_path) return String(leaderOrCard.leader_direct_path);
  const convId = leaderOrCard.session || leaderOrCard.leader_session || leaderOrCard.id || leaderOrCard.leader || '';
  return convId ? `/persona/${encodeURIComponent(String(convId))}` : '';
}

function sessionDirectUrl(machine, session) {
  if (!machine || !session) return '';
  return `/sessions/${encodeURIComponent(String(machine))}/${encodeURIComponent(String(session))}`;
}

function todoDirectUrl(todoId) {
  if (!todoId) return '';
  return `/todos/${encodeURIComponent(String(todoId))}`;
}

function openNativeGuideModal({title, subtitle = '', path = '', guide = '', tone = '', extraBlocks = []}) {
  const blocks = [];
  if (subtitle) blocks.push(el('p', 'dim', subtitle));
  if (guide) blocks.push(div(`info-banner${tone ? ' ' + tone : ''}`, guide));
  if (path) {
    blocks.push(div('native-path-box',
      el('span', 'dim', '原生直达地址'),
      el('code', 'native-path-code', path),
      copier('复制原生直达地址', path)
    ));
  }
  blocks.push(...extraBlocks.filter(Boolean));
  modal(title, blocks);
}

function openLeaderChatDrawer(projId, meta = null) {
  const pid = String(projId || project || '').trim();
  if (!pid) return;
  selected = '';
  leaderDrawerProject = pid;
  leaderDrawerMeta = meta || null;
  if (sheet.open) sheet.close();
  if (project) renderWorkspace();
  else renderHome();
}

function closeLeaderChatDrawer() {
  if (!leaderDrawerProject) return;
  leaderDrawerProject = '';
  leaderDrawerMeta = null;
  if (project) renderWorkspace();
  else renderHome();
}

function leaderChatBtn(label, projId, meta = null, cls = 'btn sm primary') {
  const b = el('button', cls, icon('send', 13), el('span', '', label));
  b.type = 'button';
  b.dataset.openLeaderChat = String(projId || project || '');
  b.onclick = e => {
    e.stopPropagation();
    trackUsage('action_click', 'leader_open_chat');
    openLeaderChatDrawer(projId || project, meta);
  };
  return b;
}

function openSessionSafe(machine, session, labelTitle = '') {
  const key = machine && session ? `${machine}/${session}` : '';
  if (project && key && getTeam().agents.some(a => a.key === key)) {
    leaderDrawerProject = '';
    selected = key;
    trackUsage('action_click', 'session_inspect');
    renderWorkspace();
    return;
  }
  const nativePath = sessionDirectUrl(machine, session);
  openNativeGuideModal({
    title: labelTitle || `执行会话 · ${session}`,
    subtitle: `${machine} / ${session}`,
    path: nativePath,
    guide: '可在 Persona 左侧边栏会话列表打开，或复制下方直达地址后前往查看完整执行现场。'
  });
}

function sessionSafeBtn(label, machine, session, cls = 'link-btn', titleHint = '') {
  const b = el('button', cls, el('span', '', label), icon('arrowUp', 13));
  b.type = 'button';
  b.dataset.nativeSession = `${machine}/${session}`;
  b.dataset.nativePath = sessionDirectUrl(machine, session);
  b.onclick = e => {
    e.stopPropagation();
    openSessionSafe(machine, session, titleHint);
  };
  return b;
}

function todoSafeBtn(label, todoId, badgeObj = null, cls = 'link-btn') {
  const b = el('button', cls, el('span', '', label), icon('arrowUp', 13));
  b.type = 'button';
  b.dataset.nativeTodo = String(todoId || '');
  b.dataset.nativePath = todoDirectUrl(todoId);
  b.onclick = e => {
    e.stopPropagation();
    openTodoModal(badgeObj || {id: todoId, title: `原生待办 ${todoId}`});
  };
  return b;
}

function nativeConfirmBtn(label, kind, ...parts) {
  const isTodo = kind === 'task' || kind === 'todo';
  const nativePath = isTodo ? todoDirectUrl(parts[0]) : sessionDirectUrl(parts[0], parts[1]);
  const b = el('button', 'link-btn safe-native-confirm', lockIcon(12), el('span', '', label));
  b.type = 'button';
  b.dataset.nativeConfirm = kind;
  b.dataset.nativePath = nativePath;
  b.onclick = e => {
    e.stopPropagation();
    openNativeGuideModal({
      title: isTodo ? '在 Persona 原生待办中核实' : '前往 Persona 原生界面亲自确认',
      subtitle: isTodo ? `待办标识：${parts[0] || ''}` : `执行会话：${parts[0] || ''} / ${parts[1] || ''}`,
      path: nativePath,
      guide: isTodo
        ? '该事项需在 Persona 原生待办界面核实处理。请复制直达地址，或在左侧待办列表中打开；也可点顶栏切换至标准视图直达。'
        : '涉及系统权限或高风险操作，工作台沙箱绝不代批也不直接跳转。请复制下方原生直达地址，或在 Persona 左侧边栏对应会话中亲自确认。'
    });
  };
  return b;
}

// Embedded right-hand leader chat drawer: displays leader title, status, latest progress, and multi-turn conversation history, supporting direct messaging and copying the /persona/<id> direct path.
function renderLeaderChatDrawer(projId) {
  const cached = leaderConvCache.get(projId) || null;
  const fallbackLeader = (projId === project ? data?.leader_status : null) || leaderDrawerMeta || {};
  const initLeader = cached?.leader || fallbackLeader;
  const initDirectPath = cached?.direct_path || leaderDirectUrl(initLeader);

  const drawer = el('aside', 'inspector leader-chat-drawer');
  drawer.dataset.leaderDrawer = projId;

  const statusPill = pill(
    initLeader?.ended ? '已结束' : (initLeader?.session_state === 'working' ? '处理中' : (initLeader?.bound === false ? '未绑定' : '在线')),
    initLeader?.ended ? 'red' : 'violet'
  );
  const titleEl = el('h2', 'insp-title', initLeader?.title || initLeader?.leader_title || '方向主管对话');
  const subEl = hint(cached?.project?.name || leaderDrawerMeta?.project_name || (projId === project ? data?.profile?.name : projId) || '');
  const bodyHost = div('leader-drawer-stream', hint('正在拉取主管近期对话记录…'));
  const progHost = div('stack');
  const pathHost = div('leader-drawer-path');

  let currentDirectPath = initDirectPath;
  let currentCanNudge = initLeader?.can_nudge !== false && !initLeader?.ended;

  const renderPathBar = (directPath, openHint) => {
    currentDirectPath = directPath || '';
    if (!currentDirectPath) {
      pathHost.replaceChildren(hint(openHint || '可在 Persona 左侧边栏打开主管对话，或点击顶栏切换至标准视图直达。'));
      return;
    }
    pathHost.replaceChildren(
      bar(
        row(el('span', 'dim', '直达地址'), el('code', 'native-path-code', currentDirectPath)),
        copier('复制对话直达地址', currentDirectPath)
      ),
      hint(openHint || '可在 Persona 左侧边栏打开主管对话，或点顶栏切换标准视图直达。')
    );
  };

  const renderConversationData = conv => {
    const ld = conv?.leader || {};
    const isEnded = !!ld.ended;
    const isWorking = ld.session_state === 'working';
    titleEl.textContent = ld.title || initLeader?.title || '方向主管对话';
    subEl.textContent = [conv?.project?.name || '', ld.machine && ld.session ? `${ld.machine} / ${ld.session}` : ''].filter(Boolean).join(' · ');
    statusPill.textContent = isEnded ? '已结束' : (isWorking ? '处理中' : (ld.bound ? '已连接' : '未绑定'));
    statusPill.className = `pill ${isEnded ? 'red' : isWorking ? 'green' : 'violet'}`;
    currentCanNudge = !!ld.can_nudge && !isEnded;
    sendBtn.disabled = !currentCanNudge;
    msgInput.disabled = !currentCanNudge;

    renderPathBar(conv?.direct_path || leaderDirectUrl(ld), conv?.open_hint);

    const prog = ld.progress;
    if (prog && (prog.reached || prog.doing || prog.needs_you)) {
      const pRows = [];
      if (prog.reached) pRows.push(div('progress-row', el('span', 'progress-key', '已达成'), el('p', 'progress-val', prog.reached)));
      if (prog.doing) pRows.push(div('progress-row', el('span', 'progress-key', '进行中'), el('p', 'progress-val', prog.doing)));
      if (prog.needs_you) pRows.push(div('progress-row needs-you', el('span', 'progress-key', '需要你'), el('p', 'progress-val', prog.needs_you)));
      progHost.replaceChildren(div('progress-box compact', ...pRows));
    } else {
      progHost.replaceChildren();
    }

    const msgs = arr(conv?.messages);
    const items = [];
    if (conv?.degraded_note) items.push(div('info-banner', conv.degraded_note));
    if (msgs.length) {
      for (const m of msgs) {
        const isUser = m.role === 'user';
        items.push(div(`chat-bubble ${isUser ? 'role-user' : 'role-assistant'}`,
          bar(
            el('span', 'chat-role', isUser ? '我' : (ld.title || '方向主管')),
            m.at ? hint(fmtDate(m.at)) : null
          ),
          markdown(m.text || '')
        ));
      }
    } else if (!conv?.degraded_note) {
      items.push(el('p', 'dim empty-inline', ld.bound ? '暂无最近多轮对话记录，可直接在下方给主管发消息交代目标。' : '当前项目尚未绑定方向主管。'));
    }
    bodyHost.replaceChildren(...items);
    bodyHost.scrollTop = bodyHost.scrollHeight;
  };

  let fetchSeq = 0;
  const fetchConv = async () => {
    const seq = ++fetchSeq;
    try {
      const conv = await query('leader_conversation', {project: projId, turns: '10'});
      if (seq !== fetchSeq || !drawer.isConnected) return;
      leaderConvCache.set(projId, conv);
      renderConversationData(conv);
    } catch (e) {
      if (seq !== fetchSeq || !drawer.isConnected) return;
      bodyHost.replaceChildren(div('info-banner', e?.message || '读取主管对话失败，可直接发消息或复制直达地址打开。'));
    }
  };

  const msgInput = el('textarea', 'leader-chat-input');
  msgInput.rows = 2;
  msgInput.placeholder = '直接给主管发消息（Enter 发送，Shift+Enter 换行）…';
  let sending = false;
  const doSend = async () => {
    if (sending) return;
    const text = msgInput.value.trim();
    if (!text) return toast('请先输入要发送给主管的消息');
    sending = true;
    sendBtn.disabled = true;
    try {
      trackUsage('action_click', 'leader_drawer_send');
      await invoke('nudge_leader', {project: projId, prompt: text, reason: '工作台主管抽屉对话'});
      msgInput.value = '';
      toast('已发送消息给方向主管');
      await fetchConv();
    } catch (e) {
      failure(e);
    } finally {
      sending = false;
      sendBtn.disabled = !currentCanNudge;
    }
  };
  const sendBtn = btn('发送', doSend, 'sm primary', 'send');
  msgInput.onkeydown = e => {
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      doSend();
    }
  };

  drawer.append(
    div('inspector-head',
      div('stack',
        row(pill('方向主管', 'violet'), statusPill),
        titleEl,
        subEl
      ),
      row(
        iconBtn('刷新对话', 'refresh', () => fetchConv()),
        iconBtn('关闭抽屉', 'close', closeLeaderChatDrawer)
      )
    ),
    div('inspector-body leader-drawer-body',
      pathHost,
      progHost,
      bodyHost
    ),
    div('leader-drawer-composer',
      msgInput,
      row(hint('消息将直接送达该项目绑定的主管会话'), sendBtn)
    )
  );

  renderPathBar(initDirectPath, '');
  if (cached) renderConversationData(cached);
  requestAnimationFrame(() => { if (drawer.isConnected) fetchConv(); });
  return drawer;
}

function getCatalog() {
  const c = data?.catalog || catalogCache || {};
  return {
    machines: arr(c.machines),
    launchers: arr(c.launchers),
    leaders: arr(c.leaders),
    sessions: arr(c.sessions),
    interactions: arr(c.interactions),
    degraded: arr(c.degraded)
  };
}

function getTeam() {
  const t = data?.team || {};
  const coordKey = t.coordinator_key || '';
  // Defensive filter: project leaders never enter canvas task nodes or edges (retained only in the coordinator field for the top summary bar).
  const rawAgents = arr(t.agents);
  const coordFromAgents = rawAgents.find(a => a && (a.role === 'coordinator' || (coordKey && a.key === coordKey))) || null;
  const agents = rawAgents.filter(a => a && a.role !== 'coordinator' && (!coordKey || a.key !== coordKey));
  const agentKeys = new Set(agents.map(a => a.key));
  const edges = arr(t.edges).filter(e =>
    e && e.from && e.to && e.from !== e.to &&
    e.from !== coordKey && e.to !== coordKey &&
    agentKeys.has(e.from) && agentKeys.has(e.to)
  );
  return {
    archived_count: Number(t.archived_count || 0),
    has_more: !!t.has_more,
    coordinator_key: coordKey,
    coordinator: t.coordinator || coordFromAgents,
    agents,
    edges,
    metrics: t.metrics || {}
  };
}

function getDigest() {
  const d = data?.digest || {};
  const dec = d.decisions || {};
  return {
    outcomes: arr(d.outcomes),
    active_threads: arr(d.active_threads),
    decisions: {
      high_risk_permissions: arr(dec.high_risk_permissions),
      urgent_blockers: arr(dec.urgent_blockers),
      ready_to_accept: arr(dec.ready_to_accept),
      proposals: arr(dec.proposals)
    },
    metrics: d.metrics || {}
  };
}

function getCharter() {
  const c = data?.charter || {};
  return {
    north_star: c.north_star || '',
    ready_count: Number(c.ready_count || 0),
    total_count: Number(c.total_count || 0),
    docs: arr(c.docs)
  };
}

function getTargets() { return arr(data?.targets); }
function getPresets() { return arr(data?.routine_presets); }
function getJobs() { return arr(data?.jobs); }
function getRuns() { return arr(data?.runs); }
function getRecords() { return arr(data?.records); }
function getPending() { return arr(data?.pending); }
function getHistory() { return arr(data?.history); }

async function ensureCatalog() {
  const cur = getCatalog();
  if (cur.machines.length || cur.launchers.length || cur.leaders.length) {
    catalogCache = cur;
    return cur;
  }
  try {
    const cat = await query('catalog');
    if (cat) catalogCache = cat;
  } catch (_) {}
  return getCatalog();
}

// ================= Shared Modal & Form Components =================
function modal(title, bodyNodes, footNodes = []) {
  delete sheet.dataset.modal;
  const head = div('modal-head',
    el('h2', '', title),
    iconBtn('关闭', 'close', () => sheet.close())
  );
  head.firstChild.id = 'dialog-title';
  const body = div('modal-body', ...bodyNodes);
  const parts = [head, body];
  if (footNodes.length) parts.push(div('modal-foot', ...footNodes));
  sheet.replaceChildren(...parts);
  if (!sheet.open) sheet.showModal();
  const focusable = sheet.querySelector('input:not([type=hidden]), select, textarea');
  if (focusable) focusable.focus();
}

function formModal(title, fields, submitLabel, onSubmit) {
  delete sheet.dataset.modal;
  const form = el('form', 'modal-form');
  form.append(div('modal-body', ...fields));
  const submitBtn = el('button', 'btn primary', submitLabel);
  submitBtn.type = 'submit';
  const cancelBtn = btn('取消', () => sheet.close(), 'ghost');
  form.append(div('modal-foot', cancelBtn, submitBtn));
  form.onsubmit = e => {
    e.preventDefault();
    onSubmit(Object.fromEntries(new FormData(form)));
  };
  const head = div('modal-head', el('h2', '', title), iconBtn('关闭', 'close', () => sheet.close()));
  head.firstChild.id = 'dialog-title';
  sheet.replaceChildren(head, form);
  if (!sheet.open) sheet.showModal();
  const focusable = form.querySelector('input:not([type=hidden]), select, textarea');
  if (focusable) focusable.focus();
}

function field(label, name, value = '', type = 'text', placeholder = '', extraLabel = null) {
  let ctl;
  if (type === 'multi') {
    ctl = el('textarea');
    ctl.rows = 3;
    ctl.value = value ?? '';
  } else if (typeof type === 'object' && type !== null) {
    ctl = el('select');
    for (const [k, v] of Object.entries(type)) ctl.append(new Option(v, k));
    ctl.value = value ?? '';
  } else {
    ctl = el('input');
    ctl.type = type;
    ctl.value = value ?? '';
  }
  ctl.name = name;
  if (placeholder) ctl.placeholder = placeholder;
  return el('label', 'field', div('field-label', el('span', '', label), extraLabel), ctl);
}

function checkRow(text, checked) {
  const c = el('input');
  c.type = 'checkbox';
  c.checked = !!checked;
  return el('label', 'check-row', c, el('span', '', text));
}

function machineLauncherPicker(opts = {}) {
  const {
    machine = '', launcher = '', catalog = getCatalog(),
    defaultMachineLabel = '自动选择在线机器'
  } = opts;
  const machines = arr(catalog.machines);
  const allLaunchers = arr(catalog.launchers);
  const isCustomM = machine && machine !== 'auto' && !machines.some(m => m.id === machine);
  const mSel = el('select');
  mSel.name = 'machine';
  mSel.append(new Option(defaultMachineLabel, ''));
  for (const m of machines) {
    const dot = m.online ? '●' : '○';
    const load = m.online ? ` · ${m.active_sessions || 0} 个运行中` : ' · 离线';
    mSel.append(new Option(`${dot} ${m.name || m.id}${load}`, m.id));
  }
  mSel.append(new Option('手动输入机器 ID…', '__custom__'));
  mSel.value = isCustomM ? '__custom__' : (machine === 'auto' ? '' : machine);

  const mCustom = el('input');
  mCustom.name = '_machine_custom';
  mCustom.placeholder = '输入机器 ID';
  mCustom.value = isCustomM ? machine : '';
  mCustom.hidden = !isCustomM;

  const lSel = el('select');
  lSel.name = 'launcher';
  const lCustom = el('input');
  lCustom.name = '_launcher_custom';
  lCustom.placeholder = '输入启动器名称';

  const populateLaunchers = curLauncher => {
    const mid = mSel.value === '__custom__' ? mCustom.value.trim() : mSel.value;
    const mObj = machines.find(m => m.id === mid);
    const list = arr(mObj?.launchers).length ? mObj.launchers : allLaunchers;
    lSel.replaceChildren();
    lSel.append(new Option(mObj?.default_launcher ? `默认 (${mObj.default_launcher})` : '沿用默认启动器', ''));
    for (const l of list) {
      const label = l.display_name && l.display_name !== l.name ? `${l.display_name} (${l.name})` : l.name;
      lSel.append(new Option(l.model ? `${label} · ${l.model}` : label, l.name));
    }
    lSel.append(new Option('手动输入启动器…', '__custom__'));
    const customL = curLauncher && !list.some(l => l.name === curLauncher);
    lSel.value = customL ? '__custom__' : (curLauncher || '');
    lCustom.value = customL ? curLauncher : '';
    lCustom.hidden = !customL;
  };
  populateLaunchers(launcher);

  mSel.onchange = () => {
    mCustom.hidden = mSel.value !== '__custom__';
    populateLaunchers(lSel.value === '__custom__' ? lCustom.value : lSel.value);
  };
  lSel.onchange = () => { lCustom.hidden = lSel.value !== '__custom__'; };

  return div('pair',
    el('label', 'field', div('field-label', el('span', '', '执行机器')), mSel, mCustom),
    el('label', 'field', div('field-label', el('span', '', '启动器 / 模型')), lSel, lCustom)
  );
}

function resolveMachineLauncher(formData) {
  const out = {...formData};
  if (out.machine === '__custom__') out.machine = (out._machine_custom || '').trim();
  if (out.launcher === '__custom__') out.launcher = (out._launcher_custom || '').trim();
  delete out._machine_custom;
  delete out._launcher_custom;
  return out;
}

function leaderPicker(currentLeader, catalog = getCatalog(), linkedKB = []) {
  const leaders = arr(catalog.leaders);
  const sel = el('select');
  sel.name = 'leader';
  sel.append(new Option('暂不绑定方向主管', ''));
  for (const l of leaders) {
    if (l.project && arr(linkedKB).length && !linkedKB.includes(l.project)) continue;
    sel.append(new Option(`${l.title || l.id}${l.project ? ' · ' + l.project : ''}`, l.id));
  }
  if (currentLeader && !leaders.some(l => l.id === currentLeader)) {
    sel.append(new Option(`当前已绑定 · ${currentLeader}`, currentLeader));
  }
  sel.value = currentLeader || '';
  return el('label', 'field', div('field-label', el('span', '', '原生方向主管')), sel);
}

// ================= Data Loading & Action Dispatch =================
function invalidate() {
  if (busy) { dirty = true; return; }
  if (sheet.open || cmdk.open || document.activeElement?.matches?.('input,textarea,select')) {
    hiddenRefresh = true;
    return;
  }
  clearTimeout(refreshTimer);
  refreshTimer = setTimeout(() => load(true), 240);
}

async function mutate(name, params, afterDone = null) {
  busy = true;
  app.classList.add('busy');
  try {
    const res = await invoke(name, params);
    if (sheet.open) sheet.close();
    if (cmdk.open) cmdk.close();
    if (res?.toast) toast(res.toast);
    afterDone?.(res?.data?.id ?? res?.id ?? '');
    return res;
  } catch (e) {
    failure(e);
    return null;
  } finally {
    busy = false;
    dirty = false;
    app.classList.remove('busy');
    await load(true);
  }
}

const act = (name, params = {}, afterDone = null) => mutate(name, {project, ...params}, afterDone);

function destroyCanvas() {
  if (canvasCtrl) {
    canvasCtrl.destroy();
    canvasCtrl = null;
  }
}

function switchView(nextView, opts = {}) {
  if (!VALID_SUBVIEWS.has(nextView)) return;
  const {persist = true, focusDecisions = false} = opts;
  subview = nextView;
  if (persist) persistUIPrefs({last_subview: nextView});
  if (nextView === 'topology') viewport.initialized = false;
  renderWorkspace();
  if (focusDecisions) {
    requestAnimationFrame(() => {
      const pane = document.getElementById('decisions-pane');
      if (pane) pane.scrollIntoView({behavior: 'smooth', block: 'start'});
    });
  }
}

function resetProject(id = '', opts = {}) {
  const prevProject = project;
  const normalized = typeof opts === 'boolean'
    ? (opts ? {view: 'overview', focusDecisions: true, persistView: false} : {})
    : (opts || {});
  destroyCanvas();
  stopAllExplainerTimers();
  project = id;
  selected = '';
  leaderDrawerProject = '';
  leaderDrawerMeta = null;
  selectedCharterKind = '';
  includeHistory = false;
  viewScopeAll = false;
  recordCol = '';
  pendingFocusDecisions = !!normalized.focusDecisions;
  if (normalized.view && VALID_SUBVIEWS.has(normalized.view)) {
    subview = normalized.view;
    if (normalized.persistView) persistUIPrefs({last_subview: normalized.view});
  } else if (!VALID_SUBVIEWS.has(subview)) {
    subview = VALID_SUBVIEWS.has(uiPrefs.last_subview) ? uiPrefs.last_subview : 'topology';
  }
  viewport = {x: 0, y: 0, scale: uiPrefs.canvas_zoom > 0 ? uiPrefs.canvas_zoom : 1, initialized: false};
  if (prevProject !== id) {
    trackUsage('project_switch', id ? (prevProject ? 'project' : 'workspace') : 'home');
  }
}

function visit(id = '', opts = {}) {
  resetProject(id, opts);
  load(false);
}

async function load(preserveView = false) {
  const seq = ++loadingSeq;
  hiddenRefresh = false;
  app.setAttribute('aria-busy', 'true');
  try {
    const qParams = {project};
    if (includeHistory) qParams.include_history = 'true';
    if (viewScopeAll) qParams.view_scope = 'all';
    const next = project ? await query('workspace', qParams) : await query('home');
    if (seq !== loadingSeq) return;
    data = next || {};
    if (next?.ui_prefs) hydrateUIPrefs(next.ui_prefs);
    if (next?.catalog) catalogCache = next.catalog;
    if (project) {
      if (!VALID_SUBVIEWS.has(subview)) {
        subview = VALID_SUBVIEWS.has(uiPrefs.last_subview) ? uiPrefs.last_subview : 'topology';
      }
      const team = getTeam();
      if (selected && !team.agents.some(a => a.key === selected)) selected = '';
      renderWorkspace();
      if (pendingFocusDecisions) {
        pendingFocusDecisions = false;
        requestAnimationFrame(() => {
          const pane = document.getElementById('decisions-pane');
          if (pane) pane.scrollIntoView({behavior: 'smooth', block: 'start'});
        });
      }
    } else {
      renderHome();
    }
  } catch (e) {
    if (seq !== loadingSeq) return;
    app.replaceChildren(div('home-shell', div('panel-card',
      el('h2', '', '工作台暂时无法加载'),
      el('p', 'dim', e?.message || '请核对连接状态与授权后重试。'),
      row(btn('重新加载', () => load(false), 'primary', 'refresh'), project && btn('返回项目列表', () => visit('')))
    )));
  } finally {
    if (seq === loadingSeq) {
      app.setAttribute('aria-busy', 'false');
      if (dirty) { dirty = false; invalidate(); }
    }
  }
}

// ================= Home Page (renderHome) =================
function kpiCard(label, val, tone, glyph, sub = null) {
  return div('kpi-card',
    div('kpi-label', icon(glyph, 14), el('span', '', label)),
    div('kpi-val-row',
      div(`kpi-val ${tone}`.trim(), String(val)),
      sub
    )
  );
}

function renderHome() {
  destroyCanvas();
  stopAllExplainerTimers();
  enterTelemetryView('home');
  const all = arr(data?.projects);
  const themeBtn = iconBtn('切换深浅主题', getScheme() === 'dark' ? 'sun' : 'moon', () => {
    trackUsage('action_click', 'theme_toggle');
    toggleTheme();
    renderHome();
  });
  const cmdBtn = el('button', 'cmdk-trigger', icon('search', 14), el('span', 'cmdk-text', '命令面板'), el('kbd', '', '⌘K'));
  cmdBtn.type = 'button';
  cmdBtn.onclick = openCmdK;

  const ms = data?.minutes_sync || {};
  const pendingBodyCnt = Number(ms.pending_body_count || 0);
  const autoSyncOn = ms.auto_enabled !== false;
  const syncBtnLabel = pendingBodyCnt > 0 ? `同步会议 (待正文 ${pendingBodyCnt})` : '同步会议';
  const syncBtnTitle = autoSyncOn
    ? (ms.last_auto_at ? `自动同步运行中 · 上次自动补扫 ${fmtDate(ms.last_auto_at)}` : '自动同步运行中（每 5 分钟轻量增量补扫 + 实时事件触发）')
    : '当前未开启自动同步，点击手动增量补扫近 7 天会议';

  const header = div('home-header',
    div('brand-lockup',
      div('brand-mark', icon('logo', 17)),
      el('h1', '', '项目工作台'),
      el('span', 'brand-ver', 'v0.9.0')
    ),
    row(
      cmdBtn,
      iconBtn('刷新', 'refresh', () => load(false)),
      btn(syncBtnLabel, () => { trackUsage('action_click', 'scan_minutes'); mutate('scan_minutes', {}); }, '', 'clock', syncBtnTitle),
      themeBtn,
      btn('新建项目', () => { trackUsage('modal_open', 'project_create'); openProfileForm(); }, 'primary', 'plus')
    )
  );

  const failingTotal = Number(data?.routines_failing_total || 0);
  const kpis = div('kpi-strip',
    kpiCard('近期成果', data?.recent_outcomes_total ?? 0, (data?.recent_outcomes_total || 0) > 0 ? 'green' : '', 'check'),
    kpiCard('等你拍板', data?.needs_decision_total ?? 0, (data?.needs_decision_total || 0) > 0 ? 'amber' : '', 'ask'),
    kpiCard('推进中', data?.active_team_total ?? 0, (data?.active_team_total || 0) > 0 ? 'blue' : '', 'agent'),
    kpiCard(
      '例行维护',
      data?.routines_enabled_total ?? 0,
      failingTotal > 0 ? 'red' : '',
      'clock',
      failingTotal > 0 ? pill(`失败 ${failingTotal}`, 'red') : null
    )
  );

  const urgent = arr(data?.urgent_reviews);
  const urgentSection = urgent.length ? div('urgent-section',
    div('section-head',
      row(el('span', 'dot amber pulse'), el('span', '', `跨项目等你拍板 (${urgent.length})`)),
      hint('点击直达对应项目的拍板区')
    ),
    div('urgent-strip', ...urgent.map(u => {
      const isNative = !!u.native_only;
      const chip = el('button', `urgent-chip${isNative ? ' red' : ''}`,
        pill(u.project_name || u.project, isNative ? 'red' : 'amber'),
        isNative && lockPill('仅原生确认', 'red'),
        el('span', 'urgent-chip-title', u.title || u.text || '待处理事项')
      );
      chip.type = 'button';
      chip.onclick = () => {
        trackUsage('action_click', 'nav_decisions_shortcut');
        visit(u.project, {view: 'overview', focusDecisions: true, persistView: false});
      };
      return chip;
    }))
  ) : null;

  const searchInput = el('input');
  searchInput.type = 'search';
  searchInput.placeholder = '搜索项目名称、目标或机器…';
  searchInput.value = homeSearch;

  const gridHost = div('stack');
  const buildFilterTabs = () => {
    const opts = {'': '全部', ...STATUS_LABELS};
    return div('seg-tabs', Object.entries(opts).map(([k, label]) => {
      const b = el('button', k === homeFilter ? 'on' : '', label);
      b.type = 'button';
      b.onclick = () => {
        homeFilter = k;
        controls.lastChild.replaceWith(buildFilterTabs());
        drawCards();
      };
      return b;
    }));
  };
  const controls = div('home-controls', div('search-box', icon('search', 14), searchInput), buildFilterTabs());

  const drawCards = () => {
    const q = homeSearch.trim().toLowerCase();
    const visible = all.filter(p =>
      (!homeFilter || p.status === homeFilter) &&
      `${p.name || ''} ${p.goal || ''} ${p.machine || ''} ${p.leader_reached || ''}`.toLowerCase().includes(q)
    );
    if (!visible.length) {
      gridHost.replaceChildren(div('panel-card empty-card',
        el('h3', '', all.length ? '没有匹配的项目' : '还没有建立项目'),
        el('p', 'dim', all.length ? '可以调整搜索关键词或切换状态筛选。' : '新建项目并填写工作目录后，工作台会自动汇总成果、待拍板事项、项目原则与例行维护。'),
        !all.length && row(btn('新建第一个项目', () => openProfileForm(), 'primary', 'plus'))
      ));
      return;
    }
    const pinned = visible.filter(p => p.pinned);
    const regular = visible.filter(p => !p.pinned);
    const sections = [];
    if (pinned.length) {
      sections.push(
        div('section-head', row(el('span', 'dot accent'), el('span', '', `置顶项目 (${pinned.length})`))),
        div('project-grid', ...pinned.map(renderProjectCard))
      );
    }
    if (regular.length) {
      sections.push(
        div('section-head', row(el('span', 'dot blue'), el('span', '', pinned.length ? `其他项目 (${regular.length})` : `全部项目 (${regular.length})`))),
        div('project-grid', ...regular.map(renderProjectCard))
      );
    }
    gridHost.replaceChildren(...sections);
  };
  searchInput.oninput = () => { homeSearch = searchInput.value; drawCards(); };

  const shell = div('home-shell', header, kpis);
  if (data?.warning) shell.append(div('info-banner', data.warning));
  if (urgentSection) shell.append(urgentSection);
  shell.append(controls, gridHost);
  if (leaderDrawerProject) {
    const scrim = el('button', 'scrim home-drawer-scrim');
    scrim.type = 'button';
    scrim.setAttribute('aria-label', '关闭主管对话抽屉');
    scrim.onclick = closeLeaderChatDrawer;
    const drawer = renderLeaderChatDrawer(leaderDrawerProject);
    drawer.classList.add('floating-drawer');
    app.replaceChildren(shell, scrim, drawer);
  } else {
    app.replaceChildren(shell);
  }
  drawCards();
}

function renderProjectCard(p) {
  const card = div(`project-card${p.pinned ? ' pinned' : ''}`);
  card.dataset.projectId = p.id;
  card.tabIndex = 0;
  card.setAttribute('role', 'button');
  card.onclick = e => {
    if (e.target.closest('button, a')) return;
    visit(p.id);
  };
  card.onkeydown = e => {
    if ((e.key === 'Enter' || e.key === ' ') && !e.target.closest('button, a')) {
      e.preventDefault();
      visit(p.id);
    }
  };

  const pinBtn = el('button', `pin-btn${p.pinned ? ' pinned' : ''}`, p.pinned ? '★' : '☆');
  pinBtn.type = 'button';
  pinBtn.title = p.pinned ? '取消置顶' : '置顶项目';
  pinBtn.setAttribute('aria-label', pinBtn.title);
  pinBtn.onclick = e => {
    e.stopPropagation();
    trackUsage('action_click', 'project_pin');
    mutate('pin_project', {project: p.id, pinned: String(!p.pinned)});
  };

  const topoBtn = btn('拓扑', e => {
    e.stopPropagation();
    visit(p.id, {view: 'topology', persistView: true});
  }, 'sm', 'layout', '直达项目拓扑首屏');
  topoBtn.dataset.openTopology = p.id;

  const hasLeaderLink = !!(p.leader_bound && (p.leader_session || p.leader));
  const leaderLink = hasLeaderLink
    ? leaderChatBtn('进入主管对话', p.id, {
        project_name: p.name,
        title: p.leader_title || '方向主管',
        machine: p.leader_machine,
        session: p.leader_session,
        id: p.leader,
        direct_path: p.leader_direct_path,
        bound: true
      }, 'btn sm primary leader-direct-btn')
    : null;

  const statusTone = p.status === 'active' ? 'green' : p.status === 'paused' ? 'amber' : '';
  const charterReady = Number(p.charter_ready || 0);
  const charterTotal = Number(p.charter_total || 0);
  const targetsAchieved = Number(p.targets_achieved || 0);
  const targetsTotal = Number(p.targets_total || 0);
  const routinesEnabled = Number(p.routines_enabled || 0);
  const routinesFailing = Number(p.routines_failing || 0);

  const needsDecCount = Number(p.needs_decision || 0);
  let decisionBadge;
  if (needsDecCount > 0) {
    decisionBadge = el('button', 'pill amber pill-btn', `等你拍板 ${needsDecCount}`);
    decisionBadge.type = 'button';
    decisionBadge.title = '直达该项目拍板区';
    decisionBadge.onclick = e => {
      e.stopPropagation();
      trackUsage('action_click', 'nav_decisions_shortcut');
      visit(p.id, {view: 'overview', focusDecisions: true, persistView: false});
    };
  } else {
    decisionBadge = pill('等你拍板 0', '');
  }

  add(card,
    bar(
      row(el('span', `dot ${statusTone}`), el('h2', '', p.name || p.id)),
      row(
        p.status && p.status !== 'active' && pill(STATUS_LABELS[p.status] || p.status),
        topoBtn,
        leaderLink,
        pinBtn
      )
    ),
    el('p', 'project-goal', p.goal || '暂未设置项目目标，进入后可在项目设置中补充。'),
    p.leader_reached ? div('leader-reached-line',
      el('span', 'reached-tag', '主管达成'),
      el('span', 'reached-text', p.leader_reached)
    ) : null,
    div('card-tags',
      pill(`近期成果 ${p.recent_outcomes ?? 0}`, (p.recent_outcomes || 0) > 0 ? 'green' : ''),
      decisionBadge,
      pill(`推进中 ${p.active_agents ?? 0}`, (p.active_agents || 0) > 0 ? 'blue' : ''),
      pill(`原则自验 ${charterReady}/${charterTotal}`, charterTotal > 0 && charterReady === charterTotal ? 'green' : ''),
      pill(`指标 ${targetsAchieved}/${targetsTotal}`, targetsTotal > 0 && targetsAchieved === targetsTotal ? 'green' : ''),
      pill(
        routinesFailing > 0 ? `例行维护 ${routinesEnabled} · 失败 ${routinesFailing}` : `例行维护 ${routinesEnabled}`,
        routinesFailing > 0 ? 'red' : ''
      )
    )
  );
  return card;
}

// ================= Project Shell (5 Primary Views, Default Landing: Topology Canvas) =================
function renderWorkspace() {
  destroyCanvas();
  if (subview !== 'knowledge') stopAllExplainerTimers();
  if (!VALID_SUBVIEWS.has(subview)) subview = 'topology';
  enterTelemetryView(subview);

  const p = data?.profile || {id: project, name: project};
  const digest = getDigest();
  const charter = getCharter();
  const team = getTeam();
  const jobs = getJobs();
  const runs = getRuns();
  const activeRecordsCount = getRecords().filter(r => r.status === 'active').length;
  const highRiskCount = digest.decisions.high_risk_permissions.length;
  const needCount = Number(digest.metrics.needs_decision ?? (
    highRiskCount +
    digest.decisions.urgent_blockers.length +
    digest.decisions.ready_to_accept.length +
    digest.decisions.proposals.length
  ));

  const latestByJob = new Map();
  for (const r of runs) latestByJob.set(r.job, r);
  const failingJobs = jobs.filter(j => FAIL_RUN_STATES.has(latestByJob.get(j.id)?.state)).length;

  const switcher = el('select', 'project-switcher');
  switcher.setAttribute('aria-label', '切换项目');
  const projList = arr(data?.projects).length ? arr(data.projects) : [{id: p.id, name: p.name, status: p.status}];
  for (const item of projList) switcher.append(new Option(item.name || item.id, item.id));
  switcher.value = p.id || project;
  switcher.onchange = () => { if (switcher.value && switcher.value !== project) visit(switcher.value); };

  const tabItems = [
    ['topology', '拓扑画布', team.agents.length > 0 ? String(team.agents.length) : '', ''],
    ['overview', '概览与拍板', needCount > 0 ? String(needCount) : '', highRiskCount > 0 ? 'red' : needCount > 0 ? 'amber' : ''],
    ['charter', '原则与自验', charter.total_count > 0 ? `${charter.ready_count}/${charter.total_count}` : '', charter.total_count > 0 && charter.ready_count === charter.total_count ? 'green' : ''],
    ['routines', '例行维护', jobs.length > 0 ? String(jobs.length) : '', failingJobs > 0 ? 'red' : ''],
    ['knowledge', '沉淀与讲解', activeRecordsCount > 0 ? String(activeRecordsCount) : '', '']
  ];

  const viewTabs = div('seg-tabs nav-tabs', tabItems.map(([key, label, badge, tone]) => {
    const b = el('button', subview === key ? 'on' : '',
      el('span', '', label),
      badge ? el('span', `tab-badge ${tone}`.trim(), badge) : null
    );
    b.type = 'button';
    b.dataset.view = key;
    b.onclick = () => switchView(key, {persist: true});
    return b;
  }));

  const cmdBtn = el('button', 'cmdk-trigger', icon('search', 13), el('span', 'cmdk-text', '命令'), el('kbd', '', '⌘K'));
  cmdBtn.type = 'button';
  cmdBtn.onclick = openCmdK;

  const topbar = el('header', 'topbar',
    div('topbar-left', iconBtn('返回项目列表', 'back', () => visit('')), switcher),
    div('topbar-mid', viewTabs),
    div('topbar-right',
      cmdBtn,
      iconBtn('项目设置', 'sliders', () => { trackUsage('modal_open', 'project_settings'); openProfileForm(p); }),
      iconBtn('切换深浅主题', getScheme() === 'dark' ? 'sun' : 'moon', () => {
        trackUsage('action_click', 'theme_toggle');
        toggleTheme();
        renderWorkspace();
      }),
      iconBtn('刷新', 'refresh', () => load(true))
    )
  );

  const chosenAgent = !leaderDrawerProject ? (team.agents.find(a => a.key === selected) || null) : null;
  const hasRightPane = !!(leaderDrawerProject || chosenAgent);
  const stageWrap = div(`stage-wrap${hasRightPane ? ' has-inspector' : ''}`);
  if (subview === 'topology') stageWrap.append(renderTopologySubview());
  else if (subview === 'overview') stageWrap.append(renderOverviewSubview());
  else if (subview === 'charter') stageWrap.append(renderCharterSubview());
  else if (subview === 'routines') stageWrap.append(renderRoutinesSubview());
  else stageWrap.append(renderKnowledgeSubview());

  if (leaderDrawerProject) {
    const scrim = el('button', 'scrim');
    scrim.type = 'button';
    scrim.setAttribute('aria-label', '关闭主管对话抽屉');
    scrim.onclick = closeLeaderChatDrawer;
    stageWrap.append(scrim, renderLeaderChatDrawer(leaderDrawerProject));
  } else if (chosenAgent) {
    const scrim = el('button', 'scrim');
    scrim.type = 'button';
    scrim.setAttribute('aria-label', '关闭详情');
    scrim.onclick = () => { selected = ''; renderWorkspace(); };
    const inspectorEl = (chosenAgent.read_only || chosenAgent.role === 'todo_wait')
      ? renderTodoWaitInspector(chosenAgent, team)
      : renderAgentInspector(chosenAgent, team);
    stageWrap.append(scrim, inspectorEl);
  }

  app.replaceChildren(div('shell', topbar, stageWrap));
}

// ================= View 1: Topology Canvas (Default Landing) =================
function renderLeaderControlBar(team, digest) {
  const ld = data?.leader_status || {};
  const highRiskCount = digest.decisions.high_risk_permissions.length;
  const needCount = Number(digest.metrics.needs_decision ?? (
    highRiskCount +
    digest.decisions.urgent_blockers.length +
    digest.decisions.ready_to_accept.length +
    digest.decisions.proposals.length
  ));
  const activeCount = team.agents.filter(a => a.state === 'working').length;
  const waitingDepCount = team.agents.filter(a => a.state === 'waiting_dep' || a.role === 'todo_wait').length;

  const isOnline = !!(ld.bound && !ld.ended);
  const stateLabel = !ld.bound
    ? '未启用'
    : ld.ended
      ? '已结束'
      : (AGENT_STATES[ld.session_state]?.label || ld.session_state || '已连接');
  const prog = ld.progress || {};
  let summaryText = '';
  let summaryTone = '';
  if (prog.needs_you) {
    summaryText = `需要你：${prog.needs_you}`;
    summaryTone = 'amber';
  } else if (prog.doing) {
    summaryText = `进行中：${prog.doing}`;
  } else if (prog.reached) {
    summaryText = `已达成：${prog.reached}`;
  } else if (ld.bound) {
    summaryText = '主管已连接，负责总控目标推进；画布仅展示任务间真实因果与状态关系。';
  } else {
    summaryText = '未绑定方向主管；可一键启用以持续推进目标，画布仅展示任务间真实因果关联。';
  }

  const decisionsBtn = el(
    'button',
    `btn sm decisions-shortcut${highRiskCount > 0 ? ' danger' : needCount > 0 ? ' warn-cta' : ' ghost'}`,
    icon('ask', 13),
    el('span', '', needCount > 0 ? `等你拍板 ${needCount}` : '零待拍板')
  );
  decisionsBtn.type = 'button';
  decisionsBtn.dataset.shortcut = 'decisions';
  decisionsBtn.title = '一键直达概览与拍板区';
  decisionsBtn.onclick = () => {
    trackUsage('action_click', 'nav_decisions_shortcut');
    switchView('overview', {persist: true, focusDecisions: true});
  };

  const actions = [decisionsBtn];
  if (ld.bound) {
    if (ld.session || ld.id) {
      actions.push(leaderChatBtn('主管对话', project, ld, 'btn sm primary'));
    }
    if (ld.can_nudge) {
      actions.push(btn('唤醒同步', () => { trackUsage('modal_open', 'leader_nudge'); openNudgeLeaderModal(); }, 'sm', 'send'));
    }
    actions.push(btn('同步进度', () => { trackUsage('action_click', 'leader_sync_progress'); act('sync_leader_progress', {}); }, 'sm ghost', 'refresh'));
  } else {
    actions.push(btn('启用主管', () => { trackUsage('modal_open', 'leader_settings'); openSpawnLeaderModal(); }, 'sm primary', 'agent'));
  }

  const barEl = div('leader-control-bar',
    div('lcb-main',
      row(
        el('span', `dot ${isOnline ? 'green pulse' : ''}`),
        pill('方向主管', isOnline ? 'violet' : ''),
        el('strong', 'lcb-title', ld.bound ? (ld.title || '方向主管') : '项目总控'),
        pill(stateLabel, isOnline ? 'green' : ''),
        pill(`推进中 ${activeCount}`, activeCount > 0 ? 'blue' : ''),
        waitingDepCount > 0 && pill(`待解锁 ${waitingDepCount}`, 'amber')
      ),
      el('p', `lcb-summary${summaryTone ? ' ' + summaryTone : ''}`, summaryText)
    ),
    div('lcb-actions', ...actions)
  );
  barEl.dataset.leaderBar = 'true';
  return barEl;
}

function renderTopologySubview() {
  const team = getTeam();
  const digest = getDigest();
  const allAgents = team.agents;

  const filtered = allAgents.filter(a => {
    if (canvasFilter === 'active') return a.state === 'working';
    if (canvasFilter === 'needs_you') return a.state === 'needs_you' || a.state === 'unread' || (a.pending_interactions || 0) > 0;
    if (canvasFilter === 'waiting') return a.state === 'waiting_dep' || a.role === 'todo_wait' || a.planned || !!a.wait;
    if (canvasFilter === 'error') return a.state === 'error' || a.state === 'halted' || arr(a.anomalies).length > 0;
    return true;
  });

  const filterChip = (k, label) => {
    const b = el('button', `track-chip${canvasFilter === k ? ' on' : ''}`, label);
    b.type = 'button';
    b.dataset.canvasFilter = k || 'all';
    b.onclick = () => {
      canvasFilter = k;
      viewport.initialized = false;
      persistUIPrefs({canvas_filter: k});
      trackUsage('canvas_interact', 'canvas_filter');
      renderWorkspace();
    };
    return b;
  };

  const modeTabs = div('seg-tabs compact-seg',
    [
      ['canvas', '画布', 'layout'],
      ['list', '列表', 'list']
    ].map(([k, label, g]) => {
      const b = el('button', topologyMode === k ? 'on' : '', icon(g, 12), el('span', '', label));
      b.type = 'button';
      b.dataset.topologyMode = k;
      b.onclick = () => {
        if (topologyMode === k) return;
        topologyMode = k;
        viewport.initialized = false;
        persistUIPrefs({topology_mode: k});
        renderWorkspace();
      };
      return b;
    })
  );

  const waitCnt = allAgents.filter(a => a.state === 'waiting_dep' || a.role === 'todo_wait' || a.planned || !!a.wait).length;
  const toolbar = div('sessions-toolbar topology-toolbar',
    row(
      modeTabs,
      div('filter-row',
        filterChip('', `全部 (${allAgents.length})`),
        filterChip('active', `推进中 (${allAgents.filter(a => a.state === 'working').length})`),
        filterChip('needs_you', `待处理 (${allAgents.filter(a => a.state === 'needs_you' || a.state === 'unread').length})`),
        waitCnt > 0 && filterChip('waiting', `待解锁 (${waitCnt})`),
        filterChip('error', `异常 (${allAgents.filter(a => a.state === 'error' || arr(a.anomalies).length > 0).length})`)
      )
    ),
    row(
      team.has_more && btn(`加载历史 (+${team.archived_count})`, () => {
        trackUsage('action_click', 'session_load_history');
        includeHistory = true;
        load(true);
      }, 'sm ghost', 'clock'),
      btn('收录会话', () => { trackUsage('modal_open', 'session_pin'); openPinSessionModal(); }, 'sm', 'plus'),
      btn('启动新会话', () => { trackUsage('modal_open', 'session_launch'); openLaunchAgentModal(); }, 'sm primary', 'agent')
    )
  );

  if (topologyMode === 'list') {
    const listCard = div('panel-card session-list-card',
      ...(filtered.length ? filtered.map(a => {
        const st = AGENT_STATES[a.state] || AGENT_STATES.idle;
        const role = ROLE_META[a.role] || ROLE_META.worker;
        const isTodoWait = !!(a.read_only || a.role === 'todo_wait');
        const isSel = a.key === selected;
        const item = div(`session-row${isSel ? ' chosen' : ''}${isTodoWait ? ' todo-wait-row' : ''}`);
        item.dataset.sessionKey = a.key;
        item.tabIndex = 0;
        item.onclick = e => {
          if (e.target.closest('button, a')) return;
          selected = a.key;
          trackUsage('action_click', 'session_inspect');
          renderWorkspace();
        };
        item.onkeydown = e => {
          if ((e.key === 'Enter' || e.key === ' ') && !e.target.closest('button, a')) {
            e.preventDefault();
            selected = a.key;
            trackUsage('action_click', 'session_inspect');
            renderWorkspace();
          }
        };
        item.append(
          div('session-row-main',
            row(
              el('span', `dot ${st.tone}${st.pulse ? ' pulse' : ''}`),
              el('strong', 'item-title', a.title || a.session || a.key),
              pill(st.label, st.tone === 'gray' ? '' : st.tone),
              pill(role.label, a.role === 'reviewer' ? 'violet' : isTodoWait ? 'amber' : ''),
              a.accepted && pill('已收口', 'green'),
              a.wait && pill(a.wait.expired ? '等待已到期' : '等待中', a.wait.expired ? 'amber' : 'cyan'),
              a.todo_badge && todoSafeBtn(`待办 ${a.todo_badge.id}`, a.todo_badge.id, a.todo_badge)
            ),
            hint(isTodoWait
              ? (arr(a.blocked_by).length ? `等待前置：${a.blocked_by.join('、')}` : '前置已满足 · 待启动执行')
              : [a.machine_name || a.machine, a.launcher || a.model, a.cwd, fmtDate(a.updated_at)].filter(Boolean).join(' · ')
            ),
            a.last_reply && el('p', 'item-summary', a.last_reply)
          ),
          row(
            btn('详情', () => { leaderDrawerProject = ''; selected = a.key; trackUsage('action_click', 'session_inspect'); renderWorkspace(); }, 'sm'),
            a.machine && a.session && !a.planned && !isTodoWait && sessionSafeBtn('查看会话', a.machine, a.session, 'link-btn', a.title)
          )
        );
        return item;
      }) : [el('p', 'dim empty-inline', allAgents.length ? '当前筛选下没有匹配的任务会话。' : '当前项目暂无任务会话，配置工作目录后自动收录，也可手动收录或启动新会话。')])
    );
    return div('subview-scroll', renderLeaderControlBar(team, digest), toolbar, listCard);
  }

  const stage = div('canvas-stage');
  const canvasHost = div('canvas-viewport');
  const zoomReadout = el('span', 'zoom-readout', `${Math.round(viewport.scale * 100)}%`);

  const inferredCount = team.edges.filter(e => edgeStrength(e) === 'inferred').length;
  const causalCount = team.edges.length - inferredCount;

  const runGlobalOrganize = async () => {
    trackUsage('canvas_interact', 'canvas_auto_layout');
    localLayouts.delete(project);
    const hasUnlinked = allAgents.some(a =>
      !a.read_only && !a.planned && !team.edges.some(e => e.to === a.key)
    );
    let inferredNew = 0;
    if (hasUnlinked && allAgents.length >= 2) {
      try {
        const res = await invoke('infer_relations', {project});
        const parsed = res?.data?.result || (res?.data?.id ? JSON.parse(res.data.id) : null);
        inferredNew = Number(parsed?.inferred || 0);
      } catch (_) {
        // Degrade silently if incremental relation inference fails and proceed with global evolution layout.
      }
    }
    if (team.has_more || !viewScopeAll || inferredNew > 0) {
      viewScopeAll = true;
      includeHistory = true;
      viewport.initialized = false;
      pendingGlobalLayoutInfo = {inferredNew};
      await load(true);
      return;
    }
    const count = canvasCtrl?.autoLayout() ?? filtered.length;
    toast(`已按全局演进脉络整理 ${count} 个节点`);
  };

  const organizeBtn = btn('整理排版', runGlobalOrganize, 'sm primary', 'layout', '按全局演进脉络（拓扑深度+独立主线）重新排布全项目节点');
  organizeBtn.dataset.action = 'organize-evolution';

  const inferredToggle = el('button', `inferred-toggle${showInferredEdges ? ' on' : ''}`,
    el('span', 'legend-line inferred dashed'),
    el('span', '', showInferredEdges ? `显示推断关联 (${inferredCount})` : `已隐藏推断 (${inferredCount})`)
  );
  inferredToggle.type = 'button';
  inferredToggle.dataset.toggleInferred = 'true';
  inferredToggle.setAttribute('aria-pressed', String(showInferredEdges));
  inferredToggle.title = '一键切换是否展示虚线语义推断关联（关闭则只看确凿强因果主干）';
  inferredToggle.onclick = () => {
    showInferredEdges = !showInferredEdges;
    trackUsage('canvas_interact', 'toggle_inferred_edges');
    renderWorkspace();
  };

  const topStrengthLegend = div('hud-group strength-legend-bar',
    el('span', 'legend-item', el('span', 'legend-line causal solid'), el('span', '', `确凿因果 (${causalCount})`)),
    inferredToggle
  );

  const hudTop = div('canvas-hud-top',
    div('hud-group',
      organizeBtn,
      btn('查看全部', () => { trackUsage('canvas_interact', 'canvas_fit_all'); canvasCtrl?.fitAll(true); }, 'sm ghost', 'fit'),
      btn('聚焦活跃', () => { trackUsage('canvas_interact', 'canvas_focus_latest'); canvasCtrl?.focusLatest(true); }, 'sm ghost', 'target')
    ),
    topStrengthLegend
  );

  const legendItem = (cls, label) => el('span', 'legend-item', el('span', `legend-line ${cls}`), el('span', '', label));
  const legend = div('canvas-legend',
    legendItem('blue solid', '前置依赖/解锁'),
    legendItem('orange solid', '缺陷返工'),
    legendItem('teal solid', '交接/续跑'),
    legendItem('indigo solid', '拆解/落地'),
    legendItem('violet solid', '互查复核'),
    legendItem('inferred dashed', '语义推断')
  );
  legend.setAttribute('aria-label', '全局演进连线图例');

  const hudBottom = div('canvas-hud-bottom',
    div('hud-group',
      btn('−', () => canvasCtrl?.zoomBy(0.85), 'sm ghost', '', '缩小'),
      zoomReadout,
      btn('+', () => canvasCtrl?.zoomBy(1.18), 'sm ghost', '', '放大')
    ),
    legend
  );

  if (!filtered.length) {
    canvasHost.append(div('canvas-empty',
      div('stack',
        el('p', 'dim', allAgents.length ? '当前筛选下没有可展示的任务节点。' : '当前项目还没有任务会话，配置工作目录后会自动收录，也可手动收录或启动新会话。'),
        allAgents.length && canvasFilter
          ? row(btn('显示全部节点', () => { canvasFilter = ''; persistUIPrefs({canvas_filter: ''}); renderWorkspace(); }, 'sm'))
          : null
      )
    ));
  } else {
    requestAnimationFrame(() => {
      if (!canvasHost.isConnected) return;
      const projLayout = localLayouts.get(project) || data?.layout || {};
      canvasCtrl = mountAgentCanvas(canvasHost, {
        agents: filtered,
        edges: team.edges,
        showInferred: showInferredEdges,
        layout: projLayout,
        selected,
        viewport,
        preferredScale: uiPrefs.canvas_zoom || 0,
        onSelect: key => {
          leaderDrawerProject = '';
          selected = key;
          if (key) trackUsage('canvas_interact', 'canvas_select_node');
          renderWorkspace();
        },
        onLocalLayout: pts => {
          const merged = {...(localLayouts.get(project) || {}), ...pts};
          localLayouts.set(project, merged);
        },
        onNodeDragEnd: () => trackUsage('canvas_interact', 'canvas_drag_node'),
        onQuickSend: a => { trackUsage('modal_open', 'session_send'); openQuickSendAgentModal(a); },
        onQuickAccept: a => { trackUsage('action_click', 'session_accept'); act('accept_agent', {agent: a.key}); },
        onQuickHalt: a => { trackUsage('action_click', 'session_halt'); act('halt_agent', {agent: a.key}); },
        onOpenTodo: badge => openTodoModal(badge),
        onZoomChange: s => { zoomReadout.textContent = `${Math.round(s * 100)}%`; },
        onZoomUser: s => {
          persistUIPrefs({canvas_zoom: s}, 650);
          trackUsage('canvas_interact', 'canvas_zoom');
        }
      });
      if (pendingGlobalLayoutInfo) {
        const info = pendingGlobalLayoutInfo;
        pendingGlobalLayoutInfo = null;
        const count = canvasCtrl.autoLayout();
        const extra = info.inferredNew > 0 ? `，自动归纳 ${info.inferredNew} 条语义关系` : '';
        toast(`已按全局演进脉络整理 ${count} 个节点${extra}`);
      }
    });
  }
  stage.append(hudTop, canvasHost, hudBottom);
  return div('sessions-canvas-shell', renderLeaderControlBar(team, digest), toolbar, stage);
}

// ================= Read-Only Pending Todo Node Inspector =================
function renderTodoWaitInspector(a, team) {
  const st = AGENT_STATES[a.state] || AGENT_STATES.planned;
  const role = ROLE_META[a.role] || ROLE_META.todo_wait;
  const incoming = team.edges.filter(e => e.to === a.key);
  const outgoing = team.edges.filter(e => e.from === a.key);
  const byKey = new Map(team.agents.map(x => [x.key, x]));

  const renderRelList = (title, list, pick) => {
    if (!list.length) return null;
    return div('insp-section',
      div('insp-label', `${title} (${list.length})`),
      ...list.map(e => {
        const peerKey = pick(e);
        const peer = byKey.get(peerKey);
        const str = edgeStrength(e);
        const noun = edgeNoun(e);
        return div('entry',
          bar(
            el('strong', '', peer?.title || peerKey),
            row(
              pill(str === 'causal' ? '确凿因果' : '语义推断', str === 'causal' ? 'blue' : ''),
              pill(noun, str === 'causal' ? (e.relation === 'rework' ? 'amber' : 'green') : '')
            )
          ),
          e.basis && hint(e.basis),
          row(btn('定位节点', () => { leaderDrawerProject = ''; selected = peerKey; renderWorkspace(); canvasCtrl?.focusNode(peerKey); }, 'sm ghost'))
        );
      })
    );
  };

  return el('aside', 'inspector',
    div('inspector-head',
      div('stack',
        row(pill(st.label, st.tone === 'gray' ? '' : st.tone), pill(role.label, 'amber'), pill('只读待办节点')),
        el('h2', 'insp-title', a.title || a.key),
        hint(a.todo_badge ? `原生待办 · ${a.todo_badge.id} · ${a.todo_badge.state || '等待中'}` : '待启动因果任务')
      ),
      iconBtn('关闭详情', 'close', () => { selected = ''; renderWorkspace(); })
    ),
    div('inspector-body',
      div('info-banner', arr(a.blocked_by).length
        ? `当前正等待前置完成：${a.blocked_by.join('、')}。上游实证完成后该待办将自动解锁。`
        : '前置条件已满足，该待办处于待启动状态，可复制原生直达地址或前往 Persona 原生待办启动执行。'),
      a.todo_badge ? row(todoSafeBtn('查看原生待办指引', a.todo_badge.id, a.todo_badge), copier('复制待办地址', todoDirectUrl(a.todo_badge.id))) : null,
      renderRelList('上游演进关系', incoming, e => e.from),
      renderRelList('下游关联任务', outgoing, e => e.to)
    )
  );
}

// ================= View 2: Overview & Decisions =================
function renderOverviewSubview() {
  const ld = data?.leader_status || {};
  const digest = getDigest();
  const targets = getTargets();
  const team = getTeam();

  // 1. Leader progress card
  const leaderActions = [];
  if (ld.bound) {
    if (ld.session || ld.id) {
      leaderActions.push(leaderChatBtn('进入主管对话', project, ld, 'btn sm primary'));
    }
    if (ld.can_nudge) {
      leaderActions.push(btn('唤醒同步', () => { trackUsage('modal_open', 'leader_nudge'); openNudgeLeaderModal(); }, 'sm', 'send'));
    }
    leaderActions.push(btn('同步方向卡', () => { trackUsage('action_click', 'leader_sync_progress'); act('sync_leader_progress', {}); }, 'sm ghost', 'refresh'));
    leaderActions.push(btn('主管设置', () => { trackUsage('modal_open', 'leader_settings'); openLeaderModal(); }, 'sm ghost', 'sliders'));
  } else {
    leaderActions.push(btn('启用方向主管', () => { trackUsage('modal_open', 'leader_settings'); openSpawnLeaderModal(); }, 'sm primary', 'agent'));
    leaderActions.push(btn('绑定已有主管', () => { trackUsage('modal_open', 'leader_settings'); openLeaderModal(); }, 'sm', 'sliders'));
  }

  const prog = ld.progress;
  let progBody;
  if (prog) {
    const rows = [];
    if (prog.reached) rows.push(div('progress-row', el('span', 'progress-key', '已达成'), el('p', 'progress-val', prog.reached)));
    if (prog.doing) rows.push(div('progress-row', el('span', 'progress-key', '进行中'), el('p', 'progress-val', prog.doing)));
    if (prog.needs_you) rows.push(div('progress-row needs-you', el('span', 'progress-key', '需要你'), el('p', 'progress-val', prog.needs_you)));
    const links = arr(prog.links).filter(Boolean);
    if (links.length) {
      rows.push(div('progress-row',
        el('span', 'progress-key', '证据'),
        div('safe-links', ...links.map(lk => div('safe-link-chip', el('code', '', lk), copier('复制', lk))))
      ));
    }
    progBody = rows.length
      ? div('progress-box', ...rows, prog.at ? hint(`更新于 ${fmtDate(prog.at)}`) : null)
      : hint('主管已连接，尚未上报进展细节。');
  } else {
    progBody = hint(ld.bound ? '主管尚未上报阶段进展，可直接进入主管对话交代目标，或点击「唤醒同步」。' : '启用原生方向主管后，可以直接在对话中交付大目标，并在这里持续查看阶段进展。');
  }

  const leaderCard = div('panel-card leader-card',
    bar(
      row(
        el('span', `dot ${ld.bound && !ld.ended ? 'green pulse' : ''}`),
        el('h2', 'panel-title', ld.bound ? (ld.title || '方向主管') : '方向主管'),
        pill(ld.bound ? (ld.ended ? '已结束' : (ld.session_state || '已连接')) : '未启用', ld.bound && !ld.ended ? 'violet' : '')
      ),
      row(...leaderActions)
    ),
    progBody
  );

  // 2. Recent accomplishments summary
  const outcomes = digest.outcomes;
  const outcomesCard = div('panel-card',
    bar(
      row(icon('check', 15), el('h2', 'panel-title', '近期成果'), pill(String(outcomes.length), outcomes.length ? 'green' : '')),
      btn('查看拓扑与会话', () => switchView('topology', {persist: true}), 'sm ghost', 'layout')
    ),
    ...(outcomes.length ? outcomes.map(o => {
      const [m, s] = splitAgentKey(o.agent);
      const item = div('outcome-item',
        bar(
          row(
            pill(o.accepted ? '已收口' : '待验收', o.accepted ? 'green' : 'blue'),
            el('strong', 'item-title', o.title || '阶段成果')
          ),
          row(
            o.at && hint(fmtDate(o.at)),
            o.todo_badge && todoSafeBtn(`待办 ${o.todo_badge.id}`, o.todo_badge.id, o.todo_badge),
            o.agent && team.agents.some(a => a.key === o.agent) && btn('详情', () => { leaderDrawerProject = ''; selected = o.agent; renderWorkspace(); }, 'sm ghost'),
            m && s && sessionSafeBtn('查看会话', m, s, 'link-btn', o.title)
          )
        ),
        o.summary && el('p', 'item-summary', o.summary)
      );
      return item;
    }) : [el('p', 'dim empty-inline', '近期暂无完工或收口成果，交代目标并推进后会自动汇总在此。')])
  );

  // 3. Measurable optimization targets
  const achievedCnt = targets.filter(t => t.status === 'achieved').length;
  const targetsCard = div('panel-card',
    bar(
      row(icon('target', 15), el('h2', 'panel-title', '可测优化目标'), pill(`${achievedCnt}/${targets.length}`, targets.length > 0 && achievedCnt === targets.length ? 'green' : '')),
      btn('新增目标', () => { trackUsage('modal_open', 'target_save'); openTargetForm(); }, 'sm primary', 'plus')
    ),
    ...(targets.length ? targets.map(t => {
      const st = TARGET_STATUS[t.status] || TARGET_STATUS.improving;
      const unit = t.unit ? ` ${t.unit}` : '';
      return div('target-item',
        bar(
          row(el('strong', 'item-title', t.name), pill(st.label, st.tone)),
          row(
            btn('编辑', () => openTargetForm(t), 'sm ghost'),
            btn('删除', () => act('delete_target', {target_id: t.id}), 'sm danger')
          )
        ),
        div('target-metrics',
          div('metric-step', el('span', 'metric-k', '基线'), el('span', 'metric-v mono', `${t.baseline || '—'}${t.baseline ? unit : ''}`)),
          el('span', 'metric-arrow', '→'),
          div('metric-step current', el('span', 'metric-k', '当前'), el('span', 'metric-v mono', `${t.current || '—'}${t.current ? unit : ''}`)),
          el('span', 'metric-arrow', '→'),
          div('metric-step goal', el('span', 'metric-k', '目标'), el('span', 'metric-v mono', `${t.target}${unit}`))
        ),
        t.command ? div('target-cmd',
          el('span', 'dim', '度量命令：'),
          el('code', '', t.command),
          copier('复制', t.command)
        ) : null,
        t.updated_at ? hint(`更新于 ${fmtDate(t.updated_at)}`) : null
      );
    }) : [el('p', 'dim empty-inline', '为性能、构建耗时或质量设置可测指标（例如“首屏加载 < 500 ms”），便于持续优化与验证。')])
  );

  // 4. In progress
  const threads = digest.active_threads;
  const activeCard = div('panel-card',
    bar(
      row(icon('agent', 15), el('h2', 'panel-title', '正在推进'), pill(String(threads.length), threads.length ? 'blue' : '')),
      btn('启动新会话', () => { trackUsage('modal_open', 'session_launch'); openLaunchAgentModal(); }, 'sm', 'plus')
    ),
    ...(threads.length ? threads.map(th => {
      const [m, s] = splitAgentKey(th.agent);
      return div('thread-item',
        row(el('span', 'dot green pulse'), el('strong', 'item-title', th.title || th.agent)),
        row(
          th.updated_at && hint(fmtDate(th.updated_at)),
          th.agent && team.agents.some(a => a.key === th.agent) && btn('检查', () => { leaderDrawerProject = ''; selected = th.agent; renderWorkspace(); }, 'sm ghost'),
          m && s && sessionSafeBtn('查看会话', m, s, 'link-btn', th.title)
        )
      );
    }) : [el('p', 'dim empty-inline', '当前没有正在推进中的活跃会话。')])
  );

  // Right column: Needs Your Decision (strictly grouped into 4 sections)
  const decisionsPane = renderDecisionsPane(digest, team);
  return div('subview-scroll',
    div('overview-grid',
      div('overview-main', leaderCard, outcomesCard, targetsCard, activeCard),
      decisionsPane
    )
  );
}

function renderDecisionsPane(digest, team) {
  const {high_risk_permissions, urgent_blockers, ready_to_accept, proposals} = digest.decisions;
  const total = high_risk_permissions.length + urgent_blockers.length + ready_to_accept.length + proposals.length;
  const pane = div('overview-decisions');
  pane.id = 'decisions-pane';

  const head = bar(
    row(icon('ask', 15), el('h2', 'panel-title', '等你拍板'), pill(String(total), total > 0 ? 'amber' : 'green')),
    total > 0 ? hint('按风险与类型分组') : null
  );

  if (total === 0) {
    pane.append(div('panel-card all-clear-card',
      head,
      div('all-clear-body',
        div('all-clear-icon', icon('check', 18)),
        el('strong', '', '当前没有需要你拍板的事项'),
        el('p', 'dim', '没有高危权限确认、异常阻塞、待验收成果或待确认建议。')
      )
    ));
    return pane;
  }

  const groups = [];

  // 1. Security & permission confirmations (never render approve/allow buttons; show native safe confirmation guidance only)
  if (high_risk_permissions.length) {
    groups.push(div('decision-group',
      div('decision-group-head', row(el('span', 'dot red pulse'), el('h3', '', `安全与权限确认 (${high_risk_permissions.length})`))),
      ...high_risk_permissions.map(d => {
        const [am, as] = splitAgentKey(d.agent);
        const m = d.machine || am;
        const s = d.session || as;
        const card = div('decision-card high-risk');
        card.dataset.group = 'high_risk_permissions';
        add(card,
          bar(el('strong', 'item-title', d.title || '高危权限确认'), lockPill('仅原生确认', 'red')),
          d.summary && el('p', 'item-summary', d.summary),
          el('p', 'security-note', '涉及系统权限或高风险操作，工作台不提供代批准按钮，请在 Persona 原生界面亲自核对并确认。'),
          m && s ? div('decision-actions',
            nativeConfirmBtn('前往原生安全确认', 'session', m, s),
            copier('复制会话地址', sessionDirectUrl(m, s))
          ) : null
        );
        return card;
      })
    ));
  }

  // 2. Blockers & failures
  if (urgent_blockers.length) {
    groups.push(div('decision-group',
      div('decision-group-head', row(el('span', 'dot amber pulse'), el('h3', '', `阻塞与异常 (${urgent_blockers.length})`))),
      ...urgent_blockers.map(d => {
        const [am, as] = splitAgentKey(d.agent);
        const m = d.machine || am;
        const s = d.session || as;
        const card = div(`decision-card${d.native_only ? ' high-risk' : ' warn'}`);
        card.dataset.group = 'urgent_blockers';
        add(card,
          bar(
            el('strong', 'item-title', d.title || '需要处理'),
            d.native_only ? lockPill('原生处理', 'red') : pill(d.kind === 'question' ? '待回复问答' : '异常阻塞', 'amber')
          ),
          d.summary && el('p', 'item-summary', d.summary)
        );
        if (d.native_only) {
          add(card,
            el('p', 'security-note', '此事项需在 Persona 原生界面查看并处理。'),
            div('decision-actions',
              d.node
                ? [nativeConfirmBtn('前往原生待办', 'task', d.node), copier('复制待办地址', todoDirectUrl(d.node))]
                : (m && s ? [nativeConfirmBtn('前往原生安全确认', 'session', m, s), copier('复制会话地址', sessionDirectUrl(m, s))] : null)
            )
          );
        } else if (d.kind === 'question') {
          const inp = el('input');
          inp.placeholder = '输入你的回复并提交…';
          const submit = () => {
            const v = inp.value.trim();
            if (!v) return toast('请先输入回复内容');
            act('resolve_interaction', {interaction: d.id, feedback: v});
          };
          inp.onkeydown = e => { if (e.key === 'Enter') { e.preventDefault(); submit(); } };
          card.append(div('inline-send', inp, btn('提交回复', submit, 'sm primary')));
        } else if (d.agent) {
          card.append(div('decision-actions',
            btn('停止会话', () => act('halt_agent', {agent: d.agent}), 'sm danger'),
            team.agents.some(a => a.key === d.agent) && btn('查看详情', () => { leaderDrawerProject = ''; selected = d.agent; renderWorkspace(); }, 'sm ghost'),
            m && s && sessionSafeBtn('查看会话', m, s, 'link-btn', d.title)
          ));
        } else {
          card.append(div('decision-actions',
            d.node && todoSafeBtn('查看原生待办', d.node, {id: d.node, title: d.title}),
            btn('忽略', () => act('dismiss', {proposal: d.id}), 'sm ghost')
          ));
        }
        return card;
      })
    ));
  }

  // 3. Completed, pending acceptance
  if (ready_to_accept.length) {
    const outcomeByAgent = new Map(digest.outcomes.filter(o => o.agent).map(o => [o.agent, o.summary]));
    const agentByKey = new Map(team.agents.map(a => [a.key, a]));
    groups.push(div('decision-group',
      div('decision-group-head', row(el('span', 'dot blue'), el('h3', '', `完工待验收 (${ready_to_accept.length})`))),
      ...ready_to_accept.map(d => {
        const key = d.agent || d.id;
        const ag = agentByKey.get(key);
        const summaryText = d.summary || outcomeByAgent.get(key) || ag?.last_reply || '会话已完成本轮工作，等待你确认收口。';
        const card = div('decision-card ready');
        card.dataset.group = 'ready_to_accept';
        card.append(
          bar(el('strong', 'item-title', d.title || ag?.title || key), pill('待验收', 'blue')),
          el('p', 'item-summary', summaryText),
          div('decision-actions',
            btn('确认收口', () => act('accept_agent', {agent: key}), 'sm success', 'check'),
            btn('写意见打回', () => openRejectAgentModal(ag || {key, title: d.title || key}), 'sm danger'),
            ag && btn('查看证据', () => { selected = key; renderWorkspace(); }, 'sm ghost')
          )
        );
        return card;
      })
    ));
  }

  // 4. Suggested proposals pending confirmation
  if (proposals.length) {
    const pendingById = new Map(getPending().map(q => [q.id, q]));
    groups.push(div('decision-group',
      div('decision-group-head', row(el('span', 'dot violet'), el('h3', '', `待确认建议 (${proposals.length})`))),
      ...proposals.map(d => {
        const full = pendingById.get(d.id);
        const isDraft = d.kind === 'draft';
        const card = div('decision-card');
        card.dataset.group = 'proposals';
        add(card,
          bar(el('strong', 'item-title', d.title || '项目建议'), pill(isDraft ? '回复草稿' : '建议', 'violet')),
          d.summary && el('p', 'item-summary', d.summary),
          div('decision-actions',
            btn(isDraft ? '确认草稿' : '采纳', () => act('approve', {proposal: d.id}), 'sm primary'),
            isDraft && (full?.text || d.summary) && btn('复制文案', () => copy(full?.text || d.summary).then(() => toast('已复制，未对外发送'), failure), 'sm'),
            btn('忽略', () => act('dismiss', {proposal: d.id}), 'sm ghost')
          )
        );
        return card;
      })
    ));
  }

  pane.append(div('panel-card decisions-card', head, div('stack', ...groups)));
  return pane;
}

// ================= View 2: Charter & Verification (Principles 4 & 8) =================
function renderCharterSubview() {
  const charter = getCharter();
  const docs = charter.docs;
  if (!docs.some(d => d.kind === selectedCharterKind)) {
    selectedCharterKind = docs[0]?.kind || '';
  }
  const activeDoc = docs.find(d => d.kind === selectedCharterKind) || docs[0] || null;
  const hasRemoteDir = arr(data?.profile?.dirs).some(d => String(d).includes(':') && !String(d).startsWith('/'));

  const docStatus = doc => {
    if (doc.readable) return {label: '已就绪', tone: 'green'};
    if (doc.exists) return {label: '不可读', tone: 'amber'};
    return hasRemoteDir ? {label: '远程目录 / 缺失', tone: ''} : {label: '缺失', tone: 'amber'};
  };

  const headCard = div('panel-card charter-head',
    bar(
      row(
        icon('book', 16),
        el('h2', 'panel-title', '原则与自验'),
        pill(`就绪 ${charter.ready_count}/${charter.total_count}`, charter.total_count > 0 && charter.ready_count === charter.total_count ? 'green' : 'amber')
      ),
      row(
        btn('编辑文档路径', () => { trackUsage('modal_open', 'charter_edit_paths'); openCharterModal(); }, 'sm', 'sliders'),
        btn('执行端到端自验', () => { trackUsage('action_click', 'charter_run_verify'); act('run_verify', {}); }, 'sm primary', 'play')
      )
    ),
    div('charter-meta',
      el('span', 'dim', '北极星文档：'),
      el('code', '', charter.north_star || '未配置（可在「编辑文档路径」中指定项目内相对路径）')
    )
  );

  const navList = div('charter-nav', ...docs.map(doc => {
    const st = docStatus(doc);
    const b = el('button', `charter-tab${activeDoc && doc.kind === activeDoc.kind ? ' on' : ''}`,
      bar(el('strong', '', doc.title || doc.kind), pill(st.label, st.tone)),
      el('span', 'mono dim charter-path', doc.path || '—')
    );
    b.type = 'button';
    b.dataset.charterKind = doc.kind;
    b.onclick = () => { selectedCharterKind = doc.kind; renderWorkspace(); };
    return b;
  }));

  let reader;
  if (activeDoc) {
    const st = docStatus(activeDoc);
    reader = div('panel-card charter-reader',
      bar(
        row(el('h3', '', activeDoc.title || activeDoc.kind), pill(st.label, st.tone)),
        row(
          activeDoc.updated_at && hint(`修改于 ${fmtDate(activeDoc.updated_at)}`),
          activeDoc.path && copier('复制路径', activeDoc.path)
        )
      ),
      div('charter-path-bar', el('code', '', activeDoc.path || '—')),
      activeDoc.readable && activeDoc.body
        ? markdown(activeDoc.body)
        : div('empty-doc',
            hint(`本地暂不可读（${activeDoc.path || '未配置'}）· 仅读取项目根内 .md/.txt，远程目录仍可在对应机器正常使用。`)
          )
    );
  } else {
    reader = div('panel-card', hint('暂无可展示的原则文档。'));
  }

  return div('subview-scroll', headCard, div('charter-layout', navList, reader));
}

// ================= View 3: Routines (Principle 5) =================
function renderRoutinesSubview() {
  const presets = getPresets();
  const jobs = getJobs();
  const runs = getRuns();
  const latestRunByJob = new Map();
  for (const r of runs) latestRunByJob.set(r.job, r);

  const presetSection = div('panel-card',
    bar(
      row(icon('layers', 15), el('h2', 'panel-title', '常用维护模板'), pill(`${presets.length} 个`)),
      btn('自定义任务', () => { trackUsage('modal_open', 'routine_save'); openJobForm(); }, 'sm', 'plus')
    ),
    div('preset-grid', ...presets.map(pre => {
      const card = el('button', 'preset-card',
        bar(el('strong', '', pre.title), pill(pre.kind === 'summary' ? '汇总' : 'Agent', pre.kind === 'summary' ? 'blue' : 'violet')),
        el('p', 'dim', pre.task),
        bar(el('span', 'mono dim', pre.rule), el('span', 'preset-cta', '+ 创建'))
      );
      card.type = 'button';
      card.dataset.presetId = pre.id;
      card.onclick = () => { trackUsage('modal_open', 'routine_save'); openJobForm(null, pre); };
      return card;
    }))
  );

  const jobsCard = div('panel-card',
    bar(
      row(icon('clock', 15), el('h2', 'panel-title', '当前例行任务'), pill(String(jobs.length))),
      hint('启用中的任务按周期自动触发')
    ),
    ...(jobs.length ? jobs.map(j => {
      const last = latestRunByJob.get(j.id);
      const isFailing = last && FAIL_RUN_STATES.has(last.state);
      return div('entry',
        bar(
          row(
            el('span', `dot ${j.enabled ? (isFailing ? 'red pulse' : 'green') : ''}`),
            el('strong', '', j.title),
            j.preset && pill(j.preset),
            pill(j.kind === 'summary' ? '汇总' : 'Agent', j.kind === 'summary' ? 'blue' : 'violet'),
            isFailing && pill(`上次${last.state}`, 'red')
          ),
          row(
            btn('立即运行', () => { trackUsage('action_click', 'routine_run'); act('run_job', {job: j.id}); }, 'sm primary', 'play'),
            btn(j.enabled ? '暂停' : '启用', () => act('toggle_job', {job: j.id}), 'sm'),
            btn('编辑', () => openJobForm(j), 'sm ghost'),
            btn('删除', () => act('delete_job', {job: j.id}), 'sm danger')
          )
        ),
        hint(`周期 ${j.rule} · 下次 ${fmtDate(j.next) || '—'}${j.machine ? ' · ' + j.machine : ''}${j.launcher ? ' / ' + j.launcher : ''}`),
        j.task && j.task !== j.title && el('p', 'dim', j.task)
      );
    }) : [el('p', 'dim empty-inline', '尚未配置例行维护任务，可从上方一键选用模板。')])
  );

  const runsCard = div('panel-card',
    bar(el('h2', 'panel-title', '近期运行历史'), pill(`${runs.length} 条`)),
    ...(runs.length ? [...runs].reverse().map(r => {
      const tone = FAIL_RUN_STATES.has(r.state) ? 'red' : (r.state === '运行中' || r.state === '完成' ? 'green' : 'blue');
      return div('entry',
        bar(
          row(el('strong', '', r.title || r.job), pill(r.state, tone)),
          row(
            hint(`${fmtDate(r.started)}${r.millis ? ' · ' + Math.round(r.millis / 1000) + 's' : ''}`),
            r.machine && r.session && sessionSafeBtn('查看会话', r.machine, r.session, 'link-btn', r.title)
          )
        ),
        r.text && markdown(r.text)
      );
    }) : [el('p', 'dim empty-inline', '暂无运行记录。')])
  );

  return div('subview-scroll', presetSection, jobsCard, runsCard);
}

// ================= View 4: Knowledge & Explainers (Principle 11 + 4-Column Archive) =================
function parseExplainer(raw) {
  const txt = String(raw || '').trim();
  if (txt.startsWith('{')) {
    try {
      const obj = JSON.parse(txt);
      if (obj && typeof obj === 'object') {
        if (Array.isArray(obj.steps) && obj.steps.length) {
          return {
            mode: 'pipeline',
            summary: String(obj.summary || ''),
            steps: obj.steps.map((s, idx) => ({
              title: String(s?.title || `步骤 ${idx + 1}`),
              goal: String(s?.goal || ''),
              files: arr(s?.files).map(String).filter(Boolean),
              detail: String(s?.detail || ''),
              tradeoff: String(s?.tradeoff || '')
            }))
          };
        }
        if (Array.isArray(obj.options) && obj.options.length) {
          return {
            mode: 'tradeoffs',
            summary: String(obj.summary || ''),
            options: obj.options.map((o, idx) => ({
              name: String(o?.name || o?.title || `方案 ${idx + 1}`),
              recommended: !!o?.recommended,
              summary: String(o?.summary || o?.detail || ''),
              pros: arr(o?.pros).map(String).filter(Boolean),
              cons: arr(o?.cons).map(String).filter(Boolean)
            }))
          };
        }
      }
    } catch (_) {}
  }

  // Automatically fall back to splitting Markdown `## ` headings into interactive steps
  const lines = txt.replace(/\r\n/g, '\n').split('\n');
  const preamble = [];
  const sections = [];
  let current = null;
  for (const line of lines) {
    const m = line.match(/^##\s+(.+)$/);
    if (m) {
      current = {title: m[1].trim(), lines: []};
      sections.push(current);
    } else if (current) {
      current.lines.push(line);
    } else {
      preamble.push(line);
    }
  }
  if (sections.length) {
    return {
      mode: 'pipeline',
      summary: preamble.join('\n').trim(),
      steps: sections.map(sec => {
        let goal = '';
        let tradeoff = '';
        const files = [];
        const detailLines = [];
        for (const l of sec.lines) {
          const gm = l.match(/^(?:[-*]\s*)?(?:阶段目标|目标)[：:]\s*(.+)$/);
          const fm = l.match(/^(?:[-*]\s*)?(?:涉及文件|文件)[：:]\s*(.+)$/);
          const tm = l.match(/^(?:[-*]\s*)?(?:关键取舍|取舍)[：:]\s*(.+)$/);
          if (gm && !goal) goal = gm[1].trim();
          else if (fm) files.push(...fm[1].split(/[,，、\s]+/).map(x => x.replace(/`/g, '').trim()).filter(Boolean));
          else if (tm && !tradeoff) tradeoff = tm[1].trim();
          else detailLines.push(l);
        }
        return {
          title: sec.title,
          goal,
          files,
          detail: detailLines.join('\n').trim(),
          tradeoff
        };
      })
    };
  }
  return {
    mode: 'pipeline',
    summary: '',
    steps: [{title: '说明正文', goal: '', files: [], detail: txt, tradeoff: ''}]
  };
}

function renderPipelineSvg(steps, activeIdx, onPick) {
  const n = steps.length;
  const nodeW = 184;
  const nodeH = 44;
  const gap = 36;
  const padX = 16;
  const width = Math.max(360, padX * 2 + n * nodeW + Math.max(0, n - 1) * gap);
  const height = 74;
  const s = svg('svg', {
    class: 'explainer-svg',
    viewBox: `0 0 ${width} ${height}`,
    role: 'img',
    'aria-label': `分步流程示意，共 ${n} 步`
  });

  for (let i = 0; i < n; i++) {
    const x = padX + i * (nodeW + gap);
    const y = 15;
    if (i < n - 1) {
      const x1 = x + nodeW;
      const x2 = x + nodeW + gap;
      const midY = y + nodeH / 2;
      s.append(svg('line', {
        x1, y1: midY, x2: x2 - 6, y2: midY,
        class: `exp-conn${i < activeIdx ? ' done' : ''}`
      }));
      s.append(svg('polygon', {
        points: `${x2 - 7},${midY - 4} ${x2},${midY} ${x2 - 7},${midY + 4}`,
        class: `exp-arrow${i < activeIdx ? ' done' : ''}`
      }));
    }
    const g = svg('g', {
      class: `exp-node${i === activeIdx ? ' active' : i < activeIdx ? ' done' : ''}`,
      tabindex: '0',
      role: 'button',
      'aria-label': `第 ${i + 1} 步：${steps[i].title}`
    });
    g.append(
      svg('rect', {x, y, width: nodeW, height: nodeH, rx: 8, class: 'exp-rect'}),
      svg('circle', {cx: x + 18, cy: y + nodeH / 2, r: 10, class: 'exp-badge'}),
      svg('text', {x: x + 18, y: y + nodeH / 2 + 3.5, 'text-anchor': 'middle', class: 'exp-num'}, String(i + 1)),
      svg('text', {x: x + 36, y: y + nodeH / 2 + 4, class: 'exp-label'}, steps[i].title.length > 9 ? steps[i].title.slice(0, 8) + '…' : steps[i].title)
    );
    g.onclick = () => onPick(i);
    g.onkeydown = e => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onPick(i); } };
    s.append(g);
  }
  return div('explainer-svg-wrap', s);
}

function renderExplainerCard(rec) {
  const parsed = parseExplainer(rec.content);
  const total = parsed.mode === 'tradeoffs' ? parsed.options.length : parsed.steps.length;
  let st = explainerStates.get(rec.id);
  if (!st) {
    st = {step: 0, playing: false, timer: null};
    explainerStates.set(rec.id, st);
  }
  if (st.step >= total) st.step = Math.max(0, total - 1);

  const card = div('explainer-card');
  card.dataset.explainerId = rec.id;
  card.tabIndex = 0;

  const bodyHost = div('explainer-body');

  const stopPlay = () => {
    if (st.timer) { clearInterval(st.timer); st.timer = null; }
    st.playing = false;
  };

  const go = idx => {
    activeExplainerId = rec.id;
    st.step = ((idx % total) + total) % total;
    drawStep();
  };

  const togglePlay = () => {
    activeExplainerId = rec.id;
    if (st.playing) {
      stopPlay();
    } else {
      st.playing = true;
      st.timer = setInterval(() => {
        if (!card.isConnected) { stopPlay(); return; }
        st.step = (st.step + 1) % total;
        drawStep();
      }, 3500);
    }
    drawStep();
  };

  const drawStep = () => {
    const idx = st.step;
    const progressBar = div('step-progress', ...(parsed.mode === 'tradeoffs' ? parsed.options : parsed.steps).map((item, i) => {
      const label = parsed.mode === 'tradeoffs' ? item.name : item.title;
      const b = el('button', `step-pill${i === idx ? ' active' : i < idx ? ' done' : ''}`,
        el('span', 'step-idx', String(i + 1)),
        el('span', 'step-name', label)
      );
      b.type = 'button';
      b.dataset.stepIndex = String(i);
      b.onclick = () => { stopPlay(); go(i); };
      return b;
    }));

    const controls = bar(
      row(
        btn('上一步', () => { stopPlay(); go(idx - 1); }, 'sm', 'prev'),
        el('span', 'step-counter mono', `${idx + 1} / ${total}`),
        btn('下一步', () => { stopPlay(); go(idx + 1); }, 'sm primary', 'next'),
        total > 1 && btn(st.playing ? '暂停播放' : '自动播放', togglePlay, st.playing ? 'sm on' : 'sm ghost', st.playing ? 'pause' : 'play')
      ),
      hint('支持键盘 ← / → 切换步骤')
    );

    if (parsed.mode === 'tradeoffs') {
      const opt = parsed.options[idx];
      const detail = div('step-detail-card',
        bar(
          el('h4', 'step-detail-title', opt.name),
          opt.recommended ? pill('推荐方案', 'green') : pill(`方案 ${idx + 1}`)
        ),
        opt.summary && el('p', 'step-goal-text', opt.summary),
        div('pair',
          div('tradeoff-col',
            el('div', 'step-sec-label', '优势'),
            opt.pros.length ? el('ul', 'md-list', ...opt.pros.map(x => el('li', '', x))) : hint('无')
          ),
          div('tradeoff-col',
            el('div', 'step-sec-label', '代价 / 风险'),
            opt.cons.length ? el('ul', 'md-list', ...opt.cons.map(x => el('li', '', x))) : hint('无')
          )
        )
      );
      bodyHost.replaceChildren(progressBar, controls, detail);
      return;
    }

    const step = parsed.steps[idx];
    const svgFlow = renderPipelineSvg(parsed.steps, idx, i => { stopPlay(); go(i); });
    const detailCard = div('step-detail-card',
      div('step-detail-head',
        pill(`第 ${idx + 1} 步`, 'blue'),
        el('h4', 'step-detail-title', step.title)
      ),
      step.goal ? div('step-sec',
        el('div', 'step-sec-label', '阶段目标'),
        el('p', 'step-goal-text', step.goal)
      ) : null,
      step.files.length ? div('step-sec',
        el('div', 'step-sec-label', '涉及文件'),
        div('file-chips', ...step.files.map(f => el('code', 'file-chip', f)))
      ) : null,
      step.detail ? div('step-sec',
        el('div', 'step-sec-label', '处理逻辑'),
        markdown(step.detail)
      ) : null,
      step.tradeoff ? div('step-sec tradeoff-box',
        el('div', 'step-sec-label', '关键取舍'),
        el('p', '', step.tradeoff)
      ) : null
    );
    bodyHost.replaceChildren(svgFlow, progressBar, controls, detailCard);
  };

  card.onfocus = () => { activeExplainerId = rec.id; };
  card.onkeydown = e => {
    if (e.key === 'ArrowRight') { e.preventDefault(); stopPlay(); go(st.step + 1); }
    else if (e.key === 'ArrowLeft') { e.preventDefault(); stopPlay(); go(st.step - 1); }
  };

  add(card,
    bar(
      row(el('h3', '', rec.title), pill(parsed.mode === 'tradeoffs' ? '方案取舍' : `分步讲解 · ${total} 步`, 'violet')),
      row(
        hint(fmtDate(rec.recorded_at)),
        btn('替代新版', () => openExplainerForm(rec), 'sm ghost')
      )
    ),
    parsed.summary && el('p', 'dim', parsed.summary),
    bodyHost
  );
  drawStep();
  return card;
}

function renderKnowledgeSubview() {
  const p = data?.profile || {};
  const s = data?.settings || {};
  const allRecords = getRecords();
  const explainers = allRecords.filter(r => r.column === 'explainers' && r.status === 'active').reverse();
  if (explainers.length && !explainers.some(r => r.id === activeExplainerId)) {
    activeExplainerId = explainers[0].id;
  }

  const explainerSection = div('panel-card',
    bar(
      row(icon('layers', 15), el('h2', 'panel-title', '交互式讲解视图'), pill(String(explainers.length), explainers.length ? 'violet' : '')),
      btn('新建讲解视图', () => { trackUsage('modal_open', 'knowledge_add_explainer'); openExplainerForm(); }, 'sm primary', 'plus')
    ),
    ...(explainers.length
      ? explainers.map(renderExplainerCard)
      : [el('p', 'dim empty-inline', '用分步交互视图或方案对比卡片讲清复杂流水线与架构取舍，支持结构化 JSON 或按 ## 标题自动拆分 Markdown。')])
  );

  const summaryCard = div('panel-card',
    bar(
      row(icon('note', 15), el('h2', 'panel-title', '项目总结与知识库反写'), pill(POLICY_RULES[s.policy] || s.policy || '黄灯', 'blue')),
      row(
        hint(fmtDate(data?.summary_at) || '尚未生成'),
        btn('刷新总结', () => { trackUsage('action_click', 'knowledge_refresh_summary'); act('refresh_summary', {}); }, 'sm', 'refresh'),
        btn('知识库反写', () => { trackUsage('modal_open', 'knowledge_writeback'); openWritebackModal(); }, 'sm', 'kb')
      )
    ),
    el('p', '', `项目目标：${p.goal || '未设置'}`),
    s.redlines && el('p', 'dim', `安全红线：${s.redlines}`),
    data?.summary ? markdown(data.summary) : hint('点击「刷新总结」结合项目当前状态与有效沉淀更新摘要。')
  );

  const colTabs = div('seg-tabs', Object.entries({'': '全部栏目', ...RECORD_COLUMNS}).map(([k, label]) => {
    const b = el('button', recordCol === k ? 'on' : '', label);
    b.type = 'button';
    b.onclick = () => { recordCol = k; renderWorkspace(); };
    return b;
  }));

  const obsoleteToggle = checkRow('显示已替代历史', showObsoleteRecords);
  obsoleteToggle.firstChild.onchange = e => { showObsoleteRecords = e.target.checked; renderWorkspace(); };

  const grid = div('records-grid');
  for (const [k, label] of Object.entries(RECORD_COLUMNS)) {
    if (recordCol && k !== recordCol) continue;
    const list = allRecords
      .filter(r => r.column === k && (showObsoleteRecords || r.status === 'active'))
      .reverse();
    grid.append(div('panel-card',
      bar(row(el('h3', '', label), pill(String(list.length))), btn('新增', () => openRecordForm(null, '', k), 'sm', 'plus')),
      ...(list.length ? list.map(renderRecordItem) : [hint('暂无条目')])
    ));
  }

  const stageRecords = allRecords.filter(r => r.column === 'stage' && r.status === 'active').reverse();
  const stageCard = stageRecords.length ? div('panel-card',
    bar(row(el('h3', '', '阶段材料'), pill(String(stageRecords.length), 'blue')), hint('可一键升格为常驻必读')),
    ...stageRecords.map(renderRecordItem)
  ) : null;

  const ms = data?.minutes_sync || {};
  const autoSyncOn = ms.auto_enabled !== false;
  const pendingBody = arr(ms.pending_body);
  const meetingRecords = allRecords.filter(r => r.status === 'active' && r.source_type === 'meeting').reverse();
  const minutesSyncCard = div('panel-card minutes-sync-card',
    bar(
      row(
        icon('clock', 15),
        el('h2', 'panel-title', '飞书妙记自动同步'),
        pill(autoSyncOn ? '自动同步运行中' : '自动同步未开启', autoSyncOn ? 'green' : 'amber'),
        pendingBody.length > 0 && pill(`待补正文 ${pendingBody.length}`, 'blue')
      ),
      row(
        ms.last_auto_at ? hint(`上次自动补扫 ${fmtDate(ms.last_auto_at)}`) : (ms.last_run_at ? hint(`上次同步 ${fmtDate(ms.last_run_at)}`) : null),
        btn('立即增量同步', () => { trackUsage('action_click', 'scan_minutes'); mutate('scan_minutes', {}); }, 'sm', 'refresh')
      )
    ),
    el('p', 'dim', autoSyncOn
      ? (ms.last_summary || '已开启实时入库感知 + 每 5 分钟轻量增量补扫，每场归属会议自动收敛为 1 条结构化要点卡片，无需频繁手点。')
      : '当前扩展配置中「感知日程与妙记入库自动拆解」已关闭；在扩展设置中打开即可启用每 5 分钟自动补扫与实时入库感知。'),
    meetingRecords.length ? div('stack',
      el('div', 'insp-label', `本项目已沉淀妙记 (${meetingRecords.length})`),
      ...meetingRecords.slice(0, 6).map(r => div('entry',
        bar(el('strong', '', r.title), row(pill(RECORD_COLUMNS[r.column] || r.column, 'blue'), hint(fmtDate(r.recorded_at)))),
        markdown(r.content)
      ))
    ) : null,
    pendingBody.length ? div('stack',
      el('div', 'insp-label', `等待飞书生成正文 (${pendingBody.length})`),
      ...pendingBody.slice(0, 8).map(pm => div('entry pending-minute-row',
        bar(
          el('strong', '', pm.title || pm.id),
          pill(pm.status_note || '等飞书生成正文，生成后自动补齐', 'amber')
        ),
        hint([pm.at && fmtDate(pm.at), pm.id].filter(Boolean).join(' · '))
      ))
    ) : null
  );

  return div('subview-scroll',
    minutesSyncCard,
    explainerSection,
    summaryCard,
    bar(row(colTabs, obsoleteToggle), btn('新增沉淀', () => { trackUsage('modal_open', 'knowledge_add_record'); openRecordForm(); }, 'sm primary', 'plus')),
    grid,
    stageCard
  );
}

function renderRecordItem(r) {
  const old = r.status !== 'active';
  const badge = old ? pill('已替代') : r.node ? pill('阶段材料', 'blue') : r.inject_to_agent ? pill('默认注入', 'violet') : pill('参考');
  const box = div(`entry${old ? ' obsolete' : ''}`,
    bar(el('strong', '', r.title), badge),
    markdown(r.content),
    hint(`${fmtDate(r.recorded_at)}${r.source_ref ? ' · ' + r.source_ref : ''}`)
  );
  if (!old) {
    box.append(row(
      r.column === 'stage'
        ? btn('升格为常驻', () => act('promote_record', {record: r.id}), 'sm primary')
        : btn(r.inject_to_agent ? '取消自动注入' : '默认注入新会话', () => act('toggle_inject', {record: r.id}), 'sm ghost'),
      r.column !== 'stage' && btn('替代新版', () => openRecordForm(r), 'sm ghost')
    ));
  }
  return box;
}

// ================= Local Usage Statistics Panel (Accessible via Cmd+K & Project Settings) =================
function fmtDwell(ms) {
  const sec = Math.max(0, Math.round(Number(ms || 0) / 1000));
  if (sec < 60) return `${sec}s`;
  const min = Math.floor(sec / 60);
  const rem = sec % 60;
  if (min < 60) return rem ? `${min}m ${rem}s` : `${min}m`;
  const hr = Math.floor(min / 60);
  const rmin = min % 60;
  return rmin ? `${hr}h ${rmin}m` : `${hr}h`;
}

async function openUsageStatsModal() {
  trackUsage('modal_open', 'usage_stats_open');
  await flushUsage();
  const host = div('stack', hint('正在读取本地使用统计…'));
  let activeRange = '7d';

  const renderBody = stats => {
    const win = activeRange === '30d' ? (stats?.last_30d || {}) : (stats?.last_7d || {});
    const views = arr(win.views);
    const topFeatures = arr(win.top_features);
    const unused = arr(win.unused_features);

    const rangeTabs = div('seg-tabs',
      [
        ['7d', '近 7 天'],
        ['30d', '近 30 天']
      ].map(([k, label]) => {
        const b = el('button', activeRange === k ? 'on' : '', label);
        b.type = 'button';
        b.dataset.usageRange = k;
        b.onclick = () => { activeRange = k; renderBody(stats); };
        return b;
      })
    );

    const kpis = div('usage-kpi-grid',
      div('usage-kpi', el('span', 'dim', '打开会话'), el('strong', 'mono', String(win.sessions ?? 0))),
      div('usage-kpi', el('span', 'dim', '有效交互'), el('strong', 'mono', String(win.total_events ?? 0))),
      div('usage-kpi', el('span', 'dim', '有效停留'), el('strong', 'mono', fmtDwell(win.total_dwell_ms))),
      div('usage-kpi', el('span', 'dim', '零交互跳出'), el('strong', 'mono', `${win.bounce_rate_pct ?? 0}%`))
    );

    const maxDwell = Math.max(1, ...views.map(v => Number(v.dwell_ms || 0)));
    const maxEnters = Math.max(1, ...views.map(v => Number(v.enters || 0)));
    const viewRows = views.map(v => {
      const pct = v.dwell_ms > 0
        ? Math.max(4, Math.round((v.dwell_ms / maxDwell) * 100))
        : (v.enters > 0 ? Math.max(4, Math.round((v.enters / maxEnters) * 40)) : 0);
      const fill = div('usage-bar-fill');
      fill.style.width = `${pct}%`;
      return div('usage-row',
        bar(
          row(el('strong', '', v.label || v.view), hint(`${v.enters || 0} 次访问`)),
          row(
            el('span', 'mono', fmtDwell(v.dwell_ms)),
            (v.bounces || 0) > 0 && hint(`跳出 ${v.bounce_rate_pct || 0}%`)
          )
        ),
        div('usage-bar-track', fill)
      );
    });

    const maxClick = Math.max(1, ...topFeatures.map(f => Number(f.count || 0)));
    const topRows = topFeatures.slice(0, 10).map(f => {
      const fill = div('usage-bar-fill blue');
      fill.style.width = `${Math.max(6, Math.round((f.count / maxClick) * 100))}%`;
      return div('usage-row',
        bar(
          row(el('strong', '', f.label || f.id), pill(f.category || '')),
          el('span', 'mono', `${f.count} 次`)
        ),
        div('usage-bar-track', fill)
      );
    });

    const unusedSection = el('details', '',
      el('summary', '', `连续 0 使用冷门功能（${unused.length} 项 · 供后续减法裁剪参考）`),
      unused.length
        ? div('usage-cold-grid', ...unused.map(u => el('span', 'pill', `${u.label || u.id}`)))
        : hint('当前周期内所有已注册功能均有使用。')
    );

    const clearBtn = btn('清空本地统计', async () => {
      try {
        const res = await invoke('clear_usage_stats', {});
        if (res?.toast) toast(res.toast);
        const fresh = await query('usage_stats');
        renderBody(fresh);
      } catch (e) {
        failure(e);
      }
    }, 'sm danger');
    clearBtn.dataset.action = 'clear-usage-stats';

    host.replaceChildren(
      bar(
        rangeTabs,
        row(hint(`活跃 ${win.active_days || 0} 天 · 切换项目 ${win.project_switches || 0} 次 · ⌘K ${win.cmdk_uses || 0} 次`))
      ),
      kpis,
      div('usage-section',
        el('div', 'insp-label', '视图曝光与有效停留分布'),
        ...(viewRows.length ? viewRows : [hint('暂无视图访问记录。')])
      ),
      div('usage-section',
        el('div', 'insp-label', '高频功能 Top 榜'),
        ...(topRows.length ? topRows : [hint('暂无功能点击记录，日常使用后会自动统计。')])
      ),
      unusedSection,
      bar(
        hint(`纯本地存放在插件数据目录 usage.json，仅记录白名单枚举标识与停留时长，零正文、零外传，自动保留 ${stats?.retention_days || 30} 天。`),
        clearBtn
      )
    );
  };

  modal('本地功能使用统计', [host]);
  sheet.dataset.modal = 'usage-stats';
  try {
    const stats = await query('usage_stats');
    renderBody(stats);
  } catch (e) {
    host.replaceChildren(el('p', 'dim', e?.message || '暂时无法读取本地统计数据。'));
  }
}

// ================= Right-Hand Session Detail Inspector =================
function renderAgentInspector(a, team) {
  const st = AGENT_STATES[a.state] || AGENT_STATES.idle;
  const role = ROLE_META[a.role] || ROLE_META.worker;

  const anomalyBox = arr(a.anomalies).length ? div('insp-section',
    div('insp-label', '异常提醒'),
    ...arr(a.anomalies).map(an => div(`anomaly-banner ${an.severity || 'warn'}`,
      el('strong', '', an.message || an.code)
    )),
    !a.planned && btn('停止会话', () => act('halt_agent', {agent: a.key}), 'danger sm')
  ) : null;

  const renderInteractions = list => {
    const items = arr(list);
    if (!items.length) return null;
    return div('insp-section',
      div('insp-label', `待确认交互 (${items.length})`),
      ...items.map(it => {
        const isHigh = !!(it.high_risk || String(it.kind || '').toLowerCase() === 'permission');
        const box = div(`inter-card${isHigh ? ' high-risk' : ''}`,
          bar(isHigh ? lockPill('安全权限确认', 'red') : pill('问答确认', 'amber'), it.tool_name && el('span', 'mono dim', it.tool_name)),
          el('p', '', it.summary || arr(it.questions).join('；') || '等待你的确认')
        );
        if (isHigh) {
          add(box,
            el('p', 'security-note', '高危权限审批仅支持在 Persona 原生界面确认，不提供代批准按钮。'),
            a.machine && a.session ? row(
              nativeConfirmBtn('前往原生安全确认', 'session', a.machine, a.session),
              copier('复制会话地址', sessionDirectUrl(a.machine, a.session))
            ) : null
          );
        } else {
          const inp = el('input');
          inp.placeholder = '输入回复内容…';
          const submit = () => {
            const v = inp.value.trim();
            if (!v) return toast('请先输入回复内容');
            act('resolve_interaction', {interaction: it.id, feedback: v});
          };
          inp.onkeydown = e => { if (e.key === 'Enter') { e.preventDefault(); submit(); } };
          box.append(div('inline-send', inp, btn('提交回复', submit, 'sm primary')));
        }
        return box;
      })
    );
  };

  const interHost = div('stack');
  const initialInter = renderInteractions(a.interactions);
  if (initialInter) interHost.append(initialInter);

  const evidenceBox = div('evidence-box', hint('正在读取最近回复…'));
  if (a.planned) {
    evidenceBox.replaceChildren(el('p', 'dim', a.prompt || '待启动会话。'));
  } else {
    query('agent_evidence', {project, agent: a.key}).then(ev => {
      if (!evidenceBox.isConnected) return;
      const parts = [];
      if (ev?.review_summary) parts.push(div('info-banner', `复核结论：${ev.review_summary}`));
      if (ev?.reply) parts.push(markdown(ev.reply));
      else parts.push(hint(a.last_reply || '暂无可读取的最近回复，可打开原生会话查看完整上下文。'));
      evidenceBox.replaceChildren(...parts);
      if (arr(ev?.interactions).length) {
        const fresh = renderInteractions(ev.interactions);
        if (fresh) interHost.replaceChildren(fresh);
      }
    }).catch(() => {
      if (evidenceBox.isConnected) evidenceBox.replaceChildren(hint(a.last_reply || '暂时无法读取最近回复。'));
    });
  }

  const acceptNote = el('input');
  acceptNote.placeholder = '可选：收口备注或打回意见…';

  const sendInput = el('input');
  sendInput.placeholder = '发送追加指令…';
  const doSend = () => {
    const t = sendInput.value.trim();
    if (!t) return toast('请输入指令内容');
    trackUsage('action_click', 'session_send');
    act('send_team_agent', {agent: a.key, text: t});
  };
  sendInput.onkeydown = e => { if (e.key === 'Enter') { e.preventDefault(); doSend(); } };

  const waitSection = div('insp-section',
    div('insp-label', '等待门禁'),
    a.wait ? div('wait-box',
      bar(pill(a.wait.expired ? '已到期' : (a.wait.kind === 'time' ? '定时复核' : '等外部条件'), a.wait.expired ? 'amber' : 'cyan'), hint(fmtDate(a.wait.until))),
      el('p', '', [a.wait.waiting_on, a.wait.note].filter(Boolean).join(' · ') || '等待中'),
      btn('解除等待', () => { trackUsage('action_click', 'session_wait'); act('save_agent_wait', {agent: a.key, clear: 'true'}); }, 'sm ghost')
    ) : row(
      btn('设置等待', () => { trackUsage('modal_open', 'session_wait'); openAgentWaitModal(a); }, 'sm', 'clock'),
      btn('+24h 复核', () => { trackUsage('action_click', 'session_wait'); act('save_agent_wait', {agent: a.key, kind: 'time', until: '24h', waiting_on: '24h 后复核'}); }, 'sm ghost'),
      btn('+72h 观察', () => { trackUsage('action_click', 'session_wait'); act('save_agent_wait', {agent: a.key, kind: 'time', until: '72h', waiting_on: '72h 灰度观察'}); }, 'sm ghost')
    )
  );

  const incomingEdges = team.edges.filter(e => e.to === a.key);
  const outgoingEdges = team.edges.filter(e => e.from === a.key);
  const byKeyMap = new Map(team.agents.map(x => [x.key, x]));
  const renderEdgeMetaList = (title, list, pickPeer) => {
    if (!list.length) return null;
    return div('stack',
      hint(title),
      ...list.map(e => {
        const peerKey = pickPeer(e);
        const peer = byKeyMap.get(peerKey);
        const str = edgeStrength(e);
        const noun = edgeNoun(e);
        return div('entry',
          bar(
            el('strong', '', peer?.title || peerKey),
            row(
              pill(str === 'causal' ? '确凿因果' : '语义推断', str === 'causal' ? 'blue' : ''),
              pill(noun, str === 'causal' ? (e.relation === 'rework' ? 'amber' : 'green') : '')
            )
          ),
          e.basis && hint(e.basis),
          row(btn('定位节点', () => { leaderDrawerProject = ''; selected = peerKey; renderWorkspace(); canvasCtrl?.focusNode(peerKey); }, 'sm ghost'))
        );
      })
    );
  };

  const relationSection = a.machine && a.session && !a.planned ? div('insp-section',
    div('insp-label', '演进关系与依据'),
    renderEdgeMetaList(`上游来源 (${incomingEdges.length})`, incomingEdges, e => e.from),
    renderEdgeMetaList(`下游去向 (${outgoingEdges.length})`, outgoingEdges, e => e.to),
    !incomingEdges.length && !outgoingEdges.length ? hint('当前暂无上下游连线，可点击下方补标关系或点击画布「整理排版」自动归纳。') : null,
    row(btn('补标上游关系', () => openParentModal(a), 'sm'))
  ) : null;

  return el('aside', 'inspector',
    div('inspector-head',
      div('stack',
        row(pill(st.label, st.tone === 'gray' ? '' : st.tone), pill(role.label, a.role === 'coordinator' ? 'violet' : 'blue')),
        el('h2', 'insp-title', a.title || a.session || a.key),
        hint([a.machine_name || a.machine, a.launcher || a.model, a.cwd].filter(Boolean).join(' · '))
      ),
      iconBtn('关闭详情', 'close', () => { selected = ''; renderWorkspace(); })
    ),
    div('inspector-body',
      row(
        a.machine && a.session && !a.planned && copier('复制会话直达地址', sessionDirectUrl(a.machine, a.session)),
        a.todo_badge && todoSafeBtn(`待办 ${a.todo_badge.id}`, a.todo_badge.id, a.todo_badge),
        !a.planned && btn('停止会话', () => act('halt_agent', {agent: a.key}), 'sm danger'),
        a.role !== 'coordinator' && btn('移出列表', () => act('remove_agent_node', {agent: a.key}, () => { selected = ''; }), 'sm ghost')
      ),
      anomalyBox,
      interHost,
      div('insp-section',
        div('insp-label', '交付结论与验收'),
        evidenceBox,
        !a.planned && a.role !== 'coordinator' && div('stack',
          acceptNote,
          row(
            btn('确认收口', () => { trackUsage('action_click', 'session_accept'); act('accept_agent', {agent: a.key, note: acceptNote.value.trim()}); }, 'sm success', 'check'),
            btn('写意见打回', () => {
              const fb = acceptNote.value.trim();
              if (!fb) return toast('请先在输入框填写打回意见');
              trackUsage('action_click', 'session_reject');
              act('reject_agent', {agent: a.key, feedback: fb});
            }, 'sm danger')
          )
        )
      ),
      !a.planned && div('insp-section',
        div('insp-label', '追加指令'),
        div('inline-send', sendInput, btn('发送', doSend, 'sm primary', 'send'))
      ),
      waitSection,
      relationSection
    )
  );
}

// ================= Command Palette (Cmd+K / Ctrl+K) =================
function openCmdK() {
  trackUsage('cmdk_use', 'cmdk_open');
  const input = el('input', 'cmdk-input');
  input.placeholder = '输入命令、切换视图或搜索项目与会话…';
  const list = div('cmdk-list');
  let cursor = 0;
  let items = [];

  const buildItems = q => {
    const kw = q.trim().toLowerCase();
    const out = [];
    if (project && data) {
      out.push(
        {group: '视图', title: '拓扑画布', hint: '1', icon: 'layout', run: () => switchView('topology', {persist: true})},
        {group: '视图', title: '概览与拍板', hint: '2', icon: 'overview', run: () => switchView('overview', {persist: true})},
        {group: '视图', title: '原则与自验', hint: '3', icon: 'book', run: () => switchView('charter', {persist: true})},
        {group: '视图', title: '例行维护', hint: '4', icon: 'clock', run: () => switchView('routines', {persist: true})},
        {group: '视图', title: '沉淀与讲解', hint: '5', icon: 'layers', run: () => switchView('knowledge', {persist: true})},
        {group: '快捷操作', title: '执行端到端自验', hint: 'Verify', icon: 'play', run: () => { trackUsage('action_click', 'charter_run_verify'); act('run_verify', {}); }},
        {group: '快捷操作', title: '新增可测优化目标', hint: 'Target', icon: 'target', run: () => { trackUsage('modal_open', 'target_save'); openTargetForm(); }},
        {group: '快捷操作', title: '新建交互式讲解视图', hint: 'Explainer', icon: 'layers', run: () => { trackUsage('modal_open', 'knowledge_add_explainer'); openExplainerForm(); }},
        {group: '快捷操作', title: '启动新会话', hint: 'Session', icon: 'agent', run: () => { trackUsage('modal_open', 'session_launch'); openLaunchAgentModal(); }},
        {group: '快捷操作', title: '收录已有会话', hint: 'Bind', icon: 'plus', run: () => { trackUsage('modal_open', 'session_pin'); openPinSessionModal(); }},
        {group: '快捷操作', title: '编辑项目设置与原则路径', hint: 'Settings', icon: 'sliders', run: () => { trackUsage('modal_open', 'project_settings'); openProfileForm(data.profile); }},
        {group: '快捷操作', title: '查看本地使用统计', hint: 'Stats', icon: 'chart', run: openUsageStatsModal},
        {group: '快捷操作', title: '知识库受控反写', hint: 'KB', icon: 'kb', run: () => { trackUsage('modal_open', 'knowledge_writeback'); openWritebackModal(); }},
        {group: '快捷操作', title: '切换深色 / 浅色主题', hint: 'Theme', icon: 'sun', run: () => { trackUsage('action_click', 'theme_toggle'); toggleTheme(); renderWorkspace(); }}
      );
      for (const a of getTeam().agents) {
        out.push({
          group: '任务节点',
          title: a.title || a.key,
          hint: AGENT_STATES[a.state]?.label || a.state,
          icon: 'agent',
          run: () => { selected = a.key; renderWorkspace(); }
        });
      }
      for (const p of arr(data.projects)) {
        if (p.id !== project) {
          out.push({group: '切换项目', title: p.name || p.id, hint: STATUS_LABELS[p.status] || '', icon: 'project', run: () => visit(p.id)});
        }
      }
    } else {
      out.push(
        {group: '快捷操作', title: '新建项目', hint: 'New', icon: 'plus', run: () => { trackUsage('modal_open', 'project_create'); openProfileForm(); }},
        {group: '快捷操作', title: '查看本地使用统计', hint: 'Stats', icon: 'chart', run: openUsageStatsModal},
        {group: '快捷操作', title: '同步近期会议', hint: 'Scan', icon: 'clock', run: () => { trackUsage('action_click', 'scan_minutes'); mutate('scan_minutes', {}); }},
        {group: '快捷操作', title: '切换深色 / 浅色主题', hint: 'Theme', icon: 'sun', run: () => { trackUsage('action_click', 'theme_toggle'); toggleTheme(); renderHome(); }}
      );
      for (const p of arr(data?.projects)) {
        out.push({group: '打开项目', title: p.name || p.id, hint: `${p.needs_decision ?? 0} 待拍板`, icon: 'project', run: () => visit(p.id)});
      }
    }
    return kw ? out.filter(x => `${x.title} ${x.hint} ${x.group}`.toLowerCase().includes(kw)) : out.slice(0, 18);
  };

  const draw = () => {
    items = buildItems(input.value);
    if (cursor >= items.length) cursor = Math.max(0, items.length - 1);
    if (!items.length) {
      list.replaceChildren(div('cmdk-empty', '没有匹配的命令'));
      return;
    }
    list.replaceChildren(...items.map((it, idx) => {
      const b = el('button', `cmdk-item${idx === cursor ? ' active' : ''}`,
        row(icon(it.icon, 14), el('span', 'cmdk-item-title', it.title)),
        row(el('span', 'cmdk-group', it.group), it.hint && el('kbd', '', it.hint))
      );
      b.type = 'button';
      b.onmouseenter = () => {
        cursor = idx;
        list.querySelectorAll('.cmdk-item').forEach((n, i) => n.classList.toggle('active', i === idx));
      };
      b.onclick = () => { cmdk.close(); trackUsage('cmdk_use', 'cmdk_execute'); it.run(); };
      return b;
    }));
  };
  input.oninput = () => { cursor = 0; draw(); };
  input.onkeydown = e => {
    if (e.key === 'ArrowDown') { e.preventDefault(); cursor = Math.min(items.length - 1, cursor + 1); draw(); }
    else if (e.key === 'ArrowUp') { e.preventDefault(); cursor = Math.max(0, cursor - 1); draw(); }
    else if (e.key === 'Enter' && items[cursor]) { e.preventDefault(); cmdk.close(); trackUsage('cmdk_use', 'cmdk_execute'); items[cursor].run(); }
  };
  cmdk.replaceChildren(div('cmdk-head', icon('search', 15), input, el('kbd', '', 'ESC')), list);
  if (!cmdk.open) cmdk.showModal();
  input.focus();
  draw();
}

// ================= Forms & Action Modals =================
function openTodoModal(badge) {
  const path = todoDirectUrl(badge.id);
  modal(`关联待办 · ${badge.id}`, [
    el('h3', '', badge.title || badge.id),
    row(pill(badge.state || '进行中', 'blue'), badge.pr_url && copier('复制 PR 链接', badge.pr_url)),
    div('info-banner', '工作台沙箱不支持直接跳转原生待办页；可复制下方直达地址，或在 Persona 左侧待办栏 / 标准视图中打开。'),
    div('native-path-box',
      el('span', 'dim', '原生待办直达地址'),
      el('code', 'native-path-code', path),
      copier('复制原生直达地址', path)
    )
  ]);
}

function openTargetForm(old = null) {
  const statusMap = {improving: '改进中', on_track: '正常', at_risk: '有风险', achieved: '已达标'};
  formModal(old ? `编辑优化目标 · ${old.name}` : '新增可测优化目标', [
    field('指标名称 *', 'name', old?.name || '', 'text', '例如：首屏加载耗时 / CI P90 耗时'),
    div('pair',
      field('基线值', 'baseline', old?.baseline || '', 'text', '例如：900'),
      field('当前值', 'current', old?.current || '', 'text', '例如：620')
    ),
    div('pair',
      field('目标值 *', 'target', old?.target || '', 'text', '例如：500'),
      field('单位', 'unit', old?.unit || '', 'text', '例如：ms / min / %')
    ),
    field('当前状态', 'status', old?.status || 'improving', statusMap),
    field('度量命令提示（仅记录，不会自动执行）', 'command', old?.command || '', 'text', '例如：go test -bench=. ./...')
  ], old ? '保存修改' : '添加目标', raw => {
    const payload = {...raw};
    if (old?.id) payload.target_id = old.id;
    act('save_target', payload);
  });
}

function openCharterModal() {
  const c = data?.profile?.charter || {};
  formModal('编辑原则与自验文档路径', [
    hint('路径须在项目根目录内，仅支持 .md / .txt；留空可恢复默认路径。'),
    field('北极星文档（可选）', 'north_star', c.north_star || '', 'text', '例如：docs/NORTH_STAR.md'),
    field('产品原则', 'product_doc', c.product_doc || '', 'text', '默认：docs/PRODUCT.md'),
    field('设计原则', 'design_doc', c.design_doc || '', 'text', '默认：docs/DESIGN.md'),
    field('威胁模型', 'security_doc', c.security_doc || '', 'text', '默认：docs/SECURITY.md'),
    field('端到端自验技能', 'verify_skill', c.verify_skill || '', 'text', '默认：.claude/skills/verify/SKILL.md')
  ], '保存路径', raw => {
    act('save_charter', {...raw, revision: data.revision});
  });
}

function openNudgeLeaderModal() {
  formModal('唤醒方向主管同步进展', [
    field('给主管的指示（可选）', 'prompt', '', 'multi', '例如：请汇总近期成果、当前卡点与需要我拍板的事项…'),
    field('唤醒原因', 'reason', '手动同步进展', 'text')
  ], '发送唤醒', raw => act('nudge_leader', raw));
}

function openSpawnLeaderModal() {
  const pinCheck = checkRow('创建后在 Persona 侧边栏置顶（同时置顶工作台项目）', true);
  pinCheck.firstChild.name = 'pin_cb';
  formModal('启用项目方向主管', [
    field('主管名称', 'title', `${data?.profile?.name || '项目'} · 方向主管`),
    field('初始目标与说明（可选）', 'prompt', '', 'multi', '例如：负责推进本项目目标，定期汇报已达成、进行中与需要我拍板的事项。'),
    field('自动监督事件', 'auto_supervise', 'true', {true: '开启', false: '关闭'}),
    pinCheck
  ], '启用方向主管', async raw => {
    const payload = {
      title: raw.title,
      prompt: raw.prompt,
      auto_supervise: raw.auto_supervise,
      pin: pinCheck.firstChild.checked ? 'true' : 'false'
    };
    const res = await act('spawn_leader', payload);
    const detail = res?.data?.result || (() => {
      try { return res?.data?.id ? JSON.parse(res.data.id) : null; } catch (_) { return null; }
    })();
    if (detail && detail.pinned === false && detail.pin_note) {
      toast(detail.pin_note);
    }
  });
}

function openLeaderModal() {
  const ld = data?.leader_status || {};
  const cat = getCatalog();
  const blocks = [];
  if (ld.bound) {
    const directPath = leaderDirectUrl(ld);
    blocks.push(div('leader-card',
      bar(el('strong', '', ld.title || ld.id), pill(ld.ended ? '已结束' : '已绑定', ld.ended ? 'red' : 'violet')),
      hint(`方向 ID：${ld.id || '—'}${ld.machine ? ' · ' + ld.machine : ''}`),
      row(
        btn(ld.auto_supervise ? '自动监督：开' : '自动监督：关', () => act('update_project', {revision: data.revision, leader_auto_supervise: String(!ld.auto_supervise)}), ld.auto_supervise ? 'sm success' : 'sm'),
        (ld.session || ld.id) && leaderChatBtn('进入主管对话', project, ld, 'btn sm primary'),
        directPath && copier('复制对话地址', directPath)
      )
    ));
  }
  const bindForm = el('form', 'stack');
  bindForm.append(
    leaderPicker(data?.settings?.leader, cat, data?.profile?.linked_kb_projects),
    row(btn('保存绑定', () => {
      const fd = Object.fromEntries(new FormData(bindForm));
      act('update_project', {revision: data.revision, leader: fd.leader});
    }, 'sm primary'))
  );
  blocks.push(bindForm);
  modal('方向主管设置', blocks);
}

function openExplainerForm(old = null) {
  const tplArea = field('讲解内容（支持 JSON 分步 / 取舍对比，或按 ## 标题分节的 Markdown）*', 'content', old?.content || EXPLAINER_PIPELINE_TPL, 'multi');
  const ta = tplArea.querySelector('textarea');
  ta.rows = 12;
  const tplBar = row(
    hint('快速套用模板：'),
    btn('分步流程 JSON', () => { ta.value = EXPLAINER_PIPELINE_TPL; }, 'sm ghost'),
    btn('方案取舍 JSON', () => { ta.value = EXPLAINER_TRADEOFFS_TPL; }, 'sm ghost'),
    btn('Markdown 分节', () => {
      ta.value = '一句话概括系统主流程。\n\n## 第一步：接收与校验\n目标：验证输入参数\n文件：`internal/desk/bundle.go`\n说明：按白名单校验查询与动作。\n取舍：提前报错，不静默忽略。\n\n## 第二步：聚合输出\n目标：压缩首屏信息密度\n文件：`internal/desk/digest.go`\n说明：汇总近期成果与待拍板四分组。\n取舍：默认隐藏早期历史，按需展开。';
    }, 'sm ghost')
  );
  formModal(old ? '更新交互式讲解视图' : '新建交互式讲解视图', [
    field('标题 *', 'title', old?.title || '', 'text', '例如：项目工作台 0.7.0 因果拓扑与安全边界'),
    tplBar,
    tplArea,
    field('来源说明（可选）', 'source_ref', old?.source_ref || '', 'text', '例如：docs/DESIGN.md')
  ], old ? '发布新版' : '保存讲解视图', raw => {
    const payload = {column: 'explainers', title: raw.title, content: raw.content, source_ref: raw.source_ref || ''};
    if (old?.id) payload.replace = old.id;
    act('add_record', payload);
  });
}

function openRecordForm(old = null, nodeId = '', defaultCol = recordCol || 'decisions') {
  formModal(old ? '发布新版沉淀' : '新增项目沉淀', [
    field('所属栏目', 'column', old?.column || defaultCol, RECORD_COLUMNS),
    field('标题 *', 'title', old?.title || ''),
    field('正文 *', 'content', old?.content || '', 'multi', '记录拍板决策、指标口径、避坑经验或常驻必读说明…'),
    field('来源引用（可选）', 'source_ref', old?.source_ref || ''),
    field('自动注入到新启动会话', 'inject', old ? String(!!old.inject_to_agent) : 'true', {true: '是', false: '否'})
  ], old ? '发布并替代旧版' : '保存沉淀', raw => {
    const payload = {...raw};
    if (old?.id) payload.replace = old.id;
    if (nodeId) payload.node = nodeId;
    act('add_record', payload);
  });
}

function openJobForm(existing = null, preset = null) {
  const j = existing || {};
  const cat = getCatalog();
  const kindVal = preset?.kind || j.kind || 'agent';
  const presetVal = preset?.id || j.preset || '';
  const titleLabel = j.id ? '编辑例行维护任务' : (preset ? `从模板创建 · ${preset.title}` : '新增例行维护任务');
  formModal(titleLabel, [
    presetVal ? div('info-banner', `已套用预设模板：${preset?.title || presetVal}（${presetVal}）`) : null,
    field('任务名称 *', 'title', preset?.title || j.title || '', 'text', '例如：每周一端到端自验'),
    div('pair',
      field('执行类型', 'kind', kindVal, {agent: 'Agent 例行任务', summary: '项目阶段汇总'}),
      field('执行周期（Cron 或 30m/1h）*', 'rule', preset?.rule || j.rule || '0 9 * * 1')
    ),
    machineLauncherPicker({machine: j.machine || '', launcher: j.launcher || '', catalog: cat}),
    field('任务内容', 'task', preset?.task || j.task || '', 'multi', '仅支持安全维护、只读检查、离线实验或测试类任务'),
    field('提醒关键词（可选）', 'alert', j.alert || '异常,失败,阻塞')
  ], '保存例行任务', raw => {
    const clean = resolveMachineLauncher(raw);
    if (j.id) clean.job = j.id;
    if (presetVal) clean.preset = presetVal;
    act('save_job', clean);
  });
}

function openLaunchAgentModal() {
  const cat = getCatalog();
  formModal('启动新会话', [
    field('会话标题 *', 'title', '', 'text', '例如：优化首屏加载耗时'),
    field('任务说明 / Prompt', 'prompt', '', 'multi', '描述明确的目标和验证标准，由模型自行推进并验证。'),
    machineLauncherPicker({machine: data?.settings?.machine || '', launcher: data?.settings?.launcher || '', catalog: cat}),
    div('pair',
      field('运行模式', 'mode', 'plan', {plan: '规划模式（先出方案）', default: '默认执行模式'}),
      field('工作目录（可选）', 'cwd', '', 'text', '留空则沿用项目目录')
    ),
    field('主题标签（可选）', 'topic', '', 'text', '例如：性能优化')
  ], '启动会话', raw => {
    const clean = resolveMachineLauncher(raw);
    act('launch_team_agent', clean);
  });
}

function parentField(agent = null) {
  const choices = {'': '无展示父节点'};
  for (const a of getTeam().agents) {
    if (a.machine && a.session && !a.planned && a.key !== agent?.key) {
      choices[a.key] = `${a.title || a.session} · ${a.key}`;
    }
  }
  if (agent?.parent_key && !choices[agent.parent_key]) choices[agent.parent_key] = agent.parent_key;
  return field('拓扑展示父节点（仅影响画布层级）', 'parent_key', agent?.parent_key || '', choices);
}

function openParentModal(agent) {
  formModal('补标上游演进关系', [
    parentField(agent),
    div('pair',
      field('关系强弱', 'strength', 'causal', {causal: '确凿因果（实线）', inferred: '语义推断（虚线）'}),
      field('业务短名词', 'label', '', 'text', '如 方案落地/拆解执行/缺陷返工/结论触发')
    ),
    field('一句依据', 'basis', '', 'text', '例如：上次压测失败后针对性返工重做'),
    hint('仅调整拓扑画布的演进关系，不会向会话发送消息。')
  ], '保存关系', raw => {
    const payload = {machine: agent.machine, session: agent.session, parent_key: raw.parent_key};
    if (raw.parent_key) {
      payload.strength = raw.strength || 'causal';
      if (raw.label?.trim()) payload.label = raw.label.trim();
      if (raw.basis?.trim()) payload.basis = raw.basis.trim();
    }
    act('add_agent_node', payload);
  });
}

function openPinSessionModal() {
  const cat = getCatalog();
  const teamKeys = new Set(getTeam().agents.map(a => a.key));
  const candidates = cat.sessions.filter(s => !teamKeys.has(`${s.machine}/${s.session}`));
  const sel = el('select');
  sel.name = '_pick';
  sel.append(new Option(candidates.length ? '从近期会话中选择…' : '暂无未收录会话，可手动填写', ''));
  for (const s of candidates) {
    sel.append(new Option(`${s.state === 'working' ? '●' : '○'} ${s.title || s.session} · ${s.machine_name || s.machine}`, `${s.machine}\u0000${s.session}\u0000${s.title || ''}`));
  }
  const mIn = el('input'); mIn.name = 'machine'; mIn.value = data?.settings?.machine || '';
  const sIn = el('input'); sIn.name = 'session';
  const tIn = el('input'); tIn.name = 'title';
  sel.onchange = () => {
    if (!sel.value) return;
    const [m, sid, tt] = sel.value.split('\u0000');
    mIn.value = m; sIn.value = sid; tIn.value = tt;
  };
  formModal('收录已有会话', [
    el('label', 'field', div('field-label', el('span', '', '近期会话')), sel),
    div('pair', el('label', 'field', el('span', '', '机器 ID *'), mIn), el('label', 'field', el('span', '', '会话 ID *'), sIn)),
    el('label', 'field', el('span', '', '展示标题（可选）'), tIn),
    parentField()
  ], '收录到项目', raw => {
    if (!raw.machine || !raw.session) return toast('请选择会话或填写机器与会话 ID');
    const item = {machine: raw.machine.trim(), session: raw.session.trim()};
    if (raw.title?.trim()) item.title = raw.title.trim();
    if (raw.parent_key) item.parent_key = raw.parent_key;
    act('add_agent_node', item);
  });
}

function openQuickSendAgentModal(a) {
  formModal(`追加指令 · ${a.title}`, [
    hint(`${a.machine_name || a.machine} / ${a.session}`),
    field('指令内容 *', 'text', '', 'multi', '输入要补充的目标、约束或验证要求…')
  ], '发送', raw => act('send_team_agent', {agent: a.key, text: raw.text}));
}

function openRejectAgentModal(a) {
  formModal(`打回返工 · ${a.title}`, [
    field('修改意见 *', 'feedback', '', 'multi', '简明说明需要补齐的验证或修改点…')
  ], '发送打回意见', raw => act('reject_agent', {agent: a.key, feedback: raw.feedback}));
}

function openAgentWaitModal(a) {
  const untilField = field('到期时长或时间（可选）', 'until', '', 'text', '例如：2h / 24h / 72h / 2026-12-27');
  const setPreset = v => { untilField.querySelector('input').value = v; };
  formModal(`设置等待门禁 · ${a.title}`, [
    field('等待类型', 'kind', 'external', {external: '等待外部确认 / 评审', time: '定时复核（如 24h / 72h 观察）'}),
    field('等待对象', 'waiting_on', '', 'text', '例如：PR 评审 / 72h 指标观察'),
    untilField,
    row(btn('+2h', () => setPreset('2h'), 'sm ghost'), btn('+24h', () => setPreset('24h'), 'sm ghost'), btn('+72h', () => setPreset('72h'), 'sm ghost')),
    field('备注', 'note', '', 'multi')
  ], '保存等待', raw => act('save_agent_wait', {agent: a.key, ...raw}));
}

async function openProfileForm(p = null) {
  const cat = await ensureCatalog();
  const edit = !!p;
  const s = edit ? (data?.settings || {}) : {};
  const c = edit ? (p.charter || {}) : {};
  p ||= {};
  const statusMap = p.status === 'archived' ? {archived: '保持归档', active: '恢复为进行中'} : {active: '进行中', paused: '已暂停'};
  const yesNo = {false: '关闭', true: '开启'};
  formModal(edit ? '项目设置' : '新建项目', [
    div('pair', field('项目名称 *', 'name', p.name || ''), field('状态', 'status', p.status || 'active', statusMap)),
    field('项目目标', 'goal', p.goal || '', 'multi', '一句话说明这个项目要达成的核心成果…'),
    field('工作目录（每行一个 机器:绝对路径，用于自动收录会话与读取原则文档）', 'dirs', joinLines(p.dirs), 'multi', '例如：devbox:/workspace/my-project'),
    machineLauncherPicker({machine: s.machine || '', launcher: s.launcher || '', catalog: cat, defaultMachineLabel: '按目录与负载自动选择'}),
    div('pair', leaderPicker(s.leader || '', cat, p.linked_kb_projects), field('推进策略', 'policy', s.policy || 'yellow', POLICY_RULES)),
    div('pair',
      field('首页置顶', 'pinned', String(!!p.pinned), yesNo),
      field('锁定目标与红线', 'locked', String(!!s.locked), yesNo)
    ),
    field('安全红线', 'redlines', s.redlines || '', 'multi'),
    el('details', '',
      el('summary', '', '原则与自验文档路径（项目内相对路径）'),
      div('stack',
        field('北极星文档', 'north_star', c.north_star || '', 'text', '可选，例如 docs/NORTH_STAR.md'),
        field('产品原则', 'product_doc', c.product_doc || '', 'text', '默认 docs/PRODUCT.md'),
        field('设计原则', 'design_doc', c.design_doc || '', 'text', '默认 docs/DESIGN.md'),
        field('威胁模型', 'security_doc', c.security_doc || '', 'text', '默认 docs/SECURITY.md'),
        field('端到端自验技能', 'verify_skill', c.verify_skill || '', 'text', '默认 .claude/skills/verify/SKILL.md')
      )
    ),
    el('details', '',
      el('summary', '', '高级关联（代码仓、知识库项目、项目背景）'),
      div('stack',
        field('代码仓库', 'repos', joinLines(s.repos), 'multi'),
        field('项目背景', 'note', p.note || '', 'multi'),
        field('关联原生知识库项目 ID（每行一个）', 'linked_kb_projects', joinLines(p.linked_kb_projects), 'multi'),
        field('开启自治接活', 'autonomous', String(!!s.autonomous), yesNo)
      )
    ),
    edit && bar(
      btn('本地使用统计', () => openUsageStatsModal(), 'sm ghost', 'chart'),
      p.status !== 'archived' && btn('归档此项目', () => act('archive_project', {}, () => resetProject('')), 'sm danger')
    )
  ], edit ? '保存设置' : '创建项目', raw => {
    const clean = resolveMachineLauncher(raw);
    if (edit) act('update_project', {...clean, revision: data.revision});
    else mutate('create_project', clean, id => resetProject(id));
  });
}

function openWritebackModal() {
  const links = arr(data?.profile?.linked_kb_projects);
  const targets = Object.fromEntries([['', '发布独立简报文档'], ...links.map(id => [id, `反写原生知识库项目 · ${id}`])]);
  const picker = field('同步目标', 'target', links.length === 1 ? links[0] : '', targets);
  const box = div('stack');
  const hist = getHistory();
  let seq = 0;

  const refreshDiff = async () => {
    const n = ++seq;
    const target = picker.querySelector('select').value;
    box.replaceChildren(hint('正在生成差异预览…'));
    try {
      const diff = await query('kb_writeback_preview', {project, target});
      if (n !== seq) return;
      box.replaceChildren(div('info-banner', diff.notice || '核对无误后再确认写入'));
      if (!target && diff.document) {
        box.append(
          el('h3', '', diff.document.title),
          markdown(diff.document.body),
          btn('发布或更新独立简报', () => act('kb_put_doc', {revision: diff.revision}), 'primary', 'kb')
        );
        return;
      }
      const names = {pinned: '锁定事实', goal: '目标', summary: '摘要', dirs: '工作目录', chats: '关联群', people: '干系人', aliases: '别名', log: '追加里程碑'};
      const checks = new Map();
      const applyBtn = btn('确认反写所选字段', () => {
        const fields = [...checks].filter(([, c]) => c.checked).map(([k]) => k).join(',');
        if (fields) act('kb_writeback_apply', {target, revision: diff.revision, fields});
      }, 'primary');
      for (const [k, label] of Object.entries(names)) {
        const locked = arr(diff.protected).includes(k);
        const enabled = !locked && arr(diff.fields).includes(k);
        const c = checkRow(label, enabled && ['pinned', 'goal', 'summary'].includes(k));
        c.firstChild.disabled = !enabled;
        if (enabled) checks.set(k, c.firstChild);
        box.append(div('entry',
          bar(c, !enabled && pill(locked ? '受保护' : '无变更')),
          div('pair',
            div('diff-box', hint('原生当前'), el('p', 'copytext', String(diff.before?.[k] || '（空）'))),
            div('diff-box proposed', hint('拟写入'), el('p', 'copytext', String(diff.after?.[k] || '（空）')))
          )
        ));
      }
      box.append(applyBtn);
    } catch (e) {
      if (n === seq) box.replaceChildren(el('p', 'dim', e?.message || '预览失败'));
    }
  };
  picker.onchange = refreshDiff;

  const historySection = hist.length ? el('details', '',
    el('summary', '', `近期同步记录 (${hist.length})`),
    div('stack', ...hist.slice(0, 8).map(h => div('entry',
      bar(
        row(el('strong', '', h.target || '独立简报'), pill(h.undone ? `已撤回 (${h.mode || ''})` : '已写入', h.undone ? '' : 'green')),
        hint(fmtDate(h.at))
      ),
      hint(`字段：${arr(h.fields).join('、') || '—'}`),
      !h.undone && h.target && row(
        btn('恢复原值', () => act('kb_writeback_undo', {history: h.id, mode: 'restore'}), 'sm danger'),
        btn('解除锁定', () => act('kb_writeback_undo', {history: h.id, mode: 'unlock'}), 'sm ghost')
      )
    )))
  ) : null;

  modal('受控知识库反写', [picker, box, historySection]);
  refreshDiff();
}

// ================= Global Keyboard Shortcuts =================
document.addEventListener('keydown', e => {
  const mod = e.metaKey || e.ctrlKey;
  if (mod && e.key.toLowerCase() === 'k') {
    e.preventDefault();
    if (cmdk.open) cmdk.close(); else openCmdK();
    return;
  }
  if (e.key === 'Escape') {
    if (cmdk.open) { cmdk.close(); return; }
    if (sheet.open) return;
    if (leaderDrawerProject) { closeLeaderChatDrawer(); return; }
    if (selected) { selected = ''; renderWorkspace(); return; }
  }
  const typing = e.target?.matches?.('input, textarea, select, [contenteditable="true"]');
  if (typing || sheet.open || cmdk.open || mod || e.altKey) return;
  if (!project || !data) return;

  const numViews = {1: 'topology', 2: 'overview', 3: 'charter', 4: 'routines', 5: 'knowledge'};
  if (numViews[e.key]) {
    e.preventDefault();
    switchView(numViews[e.key], {persist: true});
    return;
  }

  if (subview === 'knowledge' && (e.key === 'ArrowLeft' || e.key === 'ArrowRight') && !e.target.closest('.explainer-card')) {
    const targetCard = document.querySelector(`.explainer-card[data-explainer-id="${CSS.escape(activeExplainerId)}"]`)
      || document.querySelector('.explainer-card');
    if (targetCard) {
      e.preventDefault();
      targetCard.dispatchEvent(new KeyboardEvent('keydown', {key: e.key, bubbles: false}));
    }
  }
});

document.addEventListener('focusout', e => {
  if (hiddenRefresh && e.target?.matches?.('input,textarea,select')) invalidate();
});

subscribe(invalidate);
load(false);
