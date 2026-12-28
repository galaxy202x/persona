// Project Hub 0.9.0 -- Global Evolution Timeline & Two-Tier Causal Topology Canvas
// Replaces the legacy Latest/Recent/History vertical buckets with layered placement by global evolution depth (X-axis) and independent tracks (Y-axis);
// Visually distinguishes confirmed causal edges (thick solid arrows, semantic colors, short domain labels) from semantic inferred links (thin dashed lines, hollow arrows, muted tones, one-line rationale).
const ns = document.getElementById('ns').namespaceURI;

export function svg(tag, attrs = {}, content) {
  const el = document.createElementNS(ns, tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, String(v));
  if (content != null) el.textContent = content;
  return el;
}

export const AGENT_STATES = {
  working: {tone: 'green', label: '推进中', pulse: true},
  needs_you: {tone: 'amber', label: '待处理', pulse: true},
  unread: {tone: 'blue', label: '刚完工', pulse: false},
  waiting_dep: {tone: 'amber', label: '待解锁', pulse: false},
  queued_slot: {tone: 'violet', label: '排队中', pulse: false},
  idle: {tone: 'gray', label: '空闲', pulse: false},
  offline: {tone: 'gray', label: '离线', pulse: false},
  planned: {tone: 'violet', label: '待启动', pulse: false},
  accepted: {tone: 'green', label: '已收口', pulse: false},
  rejected: {tone: 'amber', label: '返工中', pulse: false},
  halted: {tone: 'red', label: '已停止', pulse: false},
  error: {tone: 'red', label: '异常', pulse: true}
};

export const ROLE_META = {
  coordinator: {label: '方向主管', color: '#8b5cf6'},
  worker: {label: '执行会话', color: '#3b82f6'},
  reviewer: {label: '互查复核', color: '#a855f7'},
  planned: {label: '待启动', color: '#6366f1'},
  todo_wait: {label: '待启动任务', color: '#f59e0b'}
};

const STATE_PRIORITY = {
  needs_you: 0,
  error: 1,
  working: 2,
  unread: 3,
  waiting_dep: 4,
  planned: 5,
  queued_slot: 6,
  rejected: 7,
  accepted: 8,
  idle: 9,
  halted: 10,
  offline: 11
};

const CARD_W = 258;
const CARD_H = 112;
const GAP_X = 128;
const GAP_Y = 34;
const COMP_GAP_Y = 58;
const SECTION_GAP_Y = 74;

export function edgeStrength(edge) {
  const s = String(edge?.strength || edge?.confidence || '').toLowerCase();
  if (s === 'causal' || s === 'inferred') return s;
  const rel = String(edge?.relation || '').toLowerCase();
  if (rel === 'note_ref' || rel === 'context' || rel === 'timeline') return 'inferred';
  if (rel === 'blocks' || rel === 'spawns' || rel === 'rework' || rel === 'handoff' || rel === 'review') return 'causal';
  const kind = String(edge?.kind || '').toLowerCase();
  if (kind === 'depends' || kind === 'part_of' || kind === 'relay' || kind === 'review' || kind === 'review_gate' || kind === 'handoff') {
    return 'causal';
  }
  return 'inferred';
}

export function edgeNoun(edge) {
  return String(edge?.relation_noun || edge?.label || '').trim() || (edgeStrength(edge) === 'causal' ? '拆解执行' : '同题延续');
}

export function edgeVisual(edge) {
  const strength = edgeStrength(edge);
  const relation = String(edge?.relation || '').toLowerCase();
  const kind = String(edge?.kind || '').toLowerCase();
  const status = String(edge?.status || '').toLowerCase();

  if (strength === 'inferred') {
    return {
      strength: 'inferred',
      cls: 'strength-inferred kind-inferred',
      dash: '5 4',
      marker: 'ph-arrow-inferred-hollow',
      tone: 'inferred'
    };
  }

  // Strong causal semantic palette: prerequisite/unlock = blue, rework/retry = orange-red, handoff/continuation = teal, decomposition/spawn = indigo, verification gate = purple (divergence = red)
  if (relation === 'rework') {
    return {strength: 'causal', cls: 'strength-causal causal-rework', dash: 'none', marker: 'ph-arrow-orange', tone: 'orange'};
  }
  if (relation === 'blocks' || kind === 'depends') {
    const blockingCls = status === 'blocking' ? ' status-blocking' : ' status-unlocked';
    return {strength: 'causal', cls: `strength-causal causal-blocks${blockingCls}`, dash: 'none', marker: 'ph-arrow-blue', tone: 'blue'};
  }
  if (relation === 'handoff' || kind === 'handoff' || kind === 'relay') {
    return {strength: 'causal', cls: 'strength-causal causal-handoff', dash: 'none', marker: 'ph-arrow-teal', tone: 'teal'};
  }
  if (relation === 'spawns' || kind === 'part_of' || kind === 'derive') {
    return {strength: 'causal', cls: 'strength-causal causal-spawns', dash: 'none', marker: 'ph-arrow-indigo', tone: 'indigo'};
  }
  if (relation === 'review' || kind === 'review' || kind === 'review_gate') {
    if (status === 'conflict') {
      return {strength: 'causal', cls: 'strength-causal causal-review-conflict', dash: 'none', marker: 'ph-arrow-red', tone: 'red'};
    }
    return {strength: 'causal', cls: 'strength-causal causal-review', dash: 'none', marker: 'ph-arrow-violet', tone: 'violet'};
  }
  return {strength: 'causal', cls: 'strength-causal causal-spawns', dash: 'none', marker: 'ph-arrow-indigo', tone: 'indigo'};
}

function formatRelTime(ts) {
  if (!ts) return '';
  const diff = Math.max(0, Math.round(Date.now() / 1000 - ts));
  if (diff < 90) return '刚刚';
  if (diff < 3600) return `${Math.floor(diff / 60)}分钟前`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}小时前`;
  return `${Math.floor(diff / 86400)}天前`;
}

function formatRemain(sec) {
  if (!Number.isFinite(sec)) return '';
  if (sec <= 0) return '已到期';
  const h = Math.floor(sec / 3600);
  const d = Math.floor(h / 24);
  if (d >= 1) return `剩 ${d}天`;
  if (h >= 1) return `剩 ${h}小时`;
  return `剩 ${Math.max(1, Math.round(sec / 60))}分钟`;
}

function stateRank(a) {
  return STATE_PRIORITY[a.state] ?? 20;
}

function tsAsc(a, b) {
  const ta = Number(a.sort_ts || 0);
  const tb = Number(b.sort_ts || 0);
  if (ta !== tb) return ta - tb;
  return String(a.key || '').localeCompare(String(b.key || ''));
}

// computeGlobalEvolutionLayout -- Global evolution topology layout (no Latest/Recent/History buckets):
// 1. X-axis: longest-path depth in the causal DAG (Layer 0, 1, 2...), keeping every predecessor strictly to the left of its successors; roots are ordered by ascending first-active timestamp.
// 2. Y-axis: splits independent evolution tracks by weakly connected components (longest core chains on top) with 2 barycenter crossing-minimization sweeps per component.
// 3. Unconnected standalone nodes are placed chronologically in a compact Independent Items section below so they do not clutter main evolution tracks.
export function computeGlobalEvolutionLayout(agents, edges) {
  agents = (agents || []).filter(a => a && a.role !== 'coordinator');
  edges = edges || [];

  const byKey = new Map(agents.map(a => [a.key, {
    a,
    up: [],
    down: [],
    undir: new Set(),
    depth: 0,
    rank: 0
  }]));

  for (const e of edges) {
    const src = byKey.get(e.from);
    const dst = byKey.get(e.to);
    if (!src || !dst || src === dst) continue;
    if (!src.down.includes(dst)) src.down.push(dst);
    if (!dst.up.includes(src)) dst.up.push(src);
    src.undir.add(dst);
    dst.undir.add(src);
  }

  const connected = [];
  const independent = [];
  for (const b of byKey.values()) {
    if (b.up.length > 0 || b.down.length > 0) connected.push(b);
    else independent.push(b);
  }

  const positions = {};
  const bands = [];
  const stepX = CARD_W + GAP_X;
  const stepY = CARD_H + GAP_Y;
  const startX = 56;
  let cursorY = 74;

  // 1. Identify weakly connected components (one per independent evolution track)
  const visitedComp = new Set();
  const components = [];
  for (const b of connected) {
    if (visitedComp.has(b)) continue;
    const comp = [];
    const stack = [b];
    visitedComp.add(b);
    while (stack.length) {
      const cur = stack.pop();
      comp.push(cur);
      for (const nb of cur.undir) {
        if (!visitedComp.has(nb)) {
          visitedComp.add(nb);
          stack.push(nb);
        }
      }
    }

    // Compute longest-path depth via topological sort within each component (predecessors strictly left of successors)
    const compSet = new Set(comp);
    const indeg = new Map(comp.map(x => [x, 0]));
    for (const x of comp) {
      x.depth = 0;
      for (const p of x.up) {
        if (compSet.has(p)) indeg.set(x, indeg.get(x) + 1);
      }
    }
    const queue = comp.filter(x => indeg.get(x) === 0).sort((x, y) => tsAsc(x.a, y.a));
    const topo = [];
    const inTopo = new Set();
    while (queue.length) {
      const cur = queue.shift();
      topo.push(cur);
      inTopo.add(cur);
      for (const nxt of cur.down) {
        if (!compSet.has(nxt)) continue;
        nxt.depth = Math.max(nxt.depth, cur.depth + 1);
        const rem = indeg.get(nxt) - 1;
        indeg.set(nxt, rem);
        if (rem === 0) queue.push(nxt);
      }
      queue.sort((x, y) => tsAsc(x.a, y.a));
    }
    // Fallback cycle breaking (the backend prevents cycles, but this guards against dirty external input)
    if (topo.length < comp.length) {
      const leftover = comp.filter(x => !inTopo.has(x)).sort((x, y) => tsAsc(x.a, y.a));
      for (const x of leftover) {
        let maxUp = -1;
        for (const p of x.up) {
          if (inTopo.has(p)) maxUp = Math.max(maxUp, p.depth);
        }
        x.depth = maxUp + 1;
        inTopo.add(x);
        topo.push(x);
      }
    }

    let maxDepth = 0;
    let minTS = Infinity;
    let maxTS = 0;
    let hasActive = false;
    for (const x of comp) {
      if (x.depth > maxDepth) maxDepth = x.depth;
      const t = Number(x.a.sort_ts || 0);
      if (t > 0 && t < minTS) minTS = t;
      if (t > maxTS) maxTS = t;
      if (x.a.state === 'working' || x.a.state === 'needs_you') hasActive = true;
    }

    components.push({
      nodes: comp,
      maxDepth,
      size: comp.length,
      minTS: Number.isFinite(minTS) ? minTS : 0,
      maxTS,
      hasActive
    });
  }

  // Place longer core chains higher; break ties by node count, activity, and earliest start time
  components.sort((a, b) =>
    (b.maxDepth - a.maxDepth) ||
    (b.size - a.size) ||
    (Number(b.hasActive) - Number(a.hasActive)) ||
    (a.minTS - b.minTS)
  );

  let evolutionMaxX = startX + CARD_W;
  let evolutionMinY = cursorY;
  let evolutionMaxY = cursorY;

  for (const comp of components) {
    const layers = Array.from({length: comp.maxDepth + 1}, () => []);
    for (const n of comp.nodes) layers[n.depth].push(n);

    // Initial Layer 0: prioritize deepest downstream subtree (main spine on top), breaking ties by ascending first-active time
    const subtreeLen = new Map();
    const calcSub = node => {
      if (subtreeLen.has(node)) return subtreeLen.get(node);
      let best = 0;
      for (const ch of node.down) best = Math.max(best, 1 + calcSub(ch));
      subtreeLen.set(node, best);
      return best;
    };
    for (const n of comp.nodes) calcSub(n);

    layers[0].sort((x, y) => (calcSub(y) - calcSub(x)) || tsAsc(x.a, y.a));
    layers.forEach(col => col.forEach((n, idx) => { n.rank = idx; }));

    // Two-pass Sugiyama barycenter crossing minimization (left->right, right->left, left->right)
    const sortByBarycenter = (col, neighborsFn) => {
      col.sort((x, y) => {
        const nx = neighborsFn(x);
        const ny = neighborsFn(y);
        const bx = nx.length ? nx.reduce((s, k) => s + k.rank, 0) / nx.length : x.rank;
        const by = ny.length ? ny.reduce((s, k) => s + k.rank, 0) / ny.length : y.rank;
        if (Math.abs(bx - by) > 0.001) return bx - by;
        return (calcSub(y) - calcSub(x)) || tsAsc(x.a, y.a);
      });
      col.forEach((n, idx) => { n.rank = idx; });
    };

    for (let pass = 0; pass < 2; pass++) {
      for (let d = 1; d < layers.length; d++) {
        sortByBarycenter(layers[d], n => n.up);
      }
      for (let d = layers.length - 2; d >= 0; d--) {
        sortByBarycenter(layers[d], n => n.down);
      }
    }
    for (let d = 1; d < layers.length; d++) {
      sortByBarycenter(layers[d], n => n.up);
    }

    let compMaxY = cursorY + CARD_H;
    layers.forEach((col, ci) => {
      const x = Math.round(startX + ci * stepX);
      col.forEach((n, ri) => {
        // Align with parent row index where possible while avoiding overlaps in the same column
        const y = Math.round(cursorY + ri * stepY);
        positions[n.a.key] = {x, y};
        if (x + CARD_W > evolutionMaxX) evolutionMaxX = x + CARD_W;
        if (y + CARD_H > compMaxY) compMaxY = y + CARD_H;
      });
    });

    evolutionMaxY = Math.max(evolutionMaxY, compMaxY);
    cursorY = compMaxY + COMP_GAP_Y;
  }

  // 2. Independent items area: place isolated nodes without edges chronologically below the main evolution tracks
  if (independent.length) {
    independent.sort((x, y) => tsAsc(x.a, y.a) || stateRank(x.a) - stateRank(y.a));
    const indTopY = connected.length ? Math.round(evolutionMaxY + SECTION_GAP_Y) : cursorY;
    const gridCols = independent.length <= 2 ? independent.length : Math.min(4, Math.ceil(Math.sqrt(independent.length * 1.4)));
    const gridStepX = CARD_W + 38;
    let indMaxX = startX + CARD_W;
    let indMaxY = indTopY + CARD_H;

    independent.forEach((b, idx) => {
      const ci = idx % gridCols;
      const ri = Math.floor(idx / gridCols);
      const x = Math.round(startX + ci * gridStepX);
      const y = Math.round(indTopY + ri * stepY);
      positions[b.a.key] = {x, y};
      if (x + CARD_W > indMaxX) indMaxX = x + CARD_W;
      if (y + CARD_H > indMaxY) indMaxY = y + CARD_H;
    });

    bands.push({
      tier: 'independent',
      title: '独立事项区',
      sub: `${independent.length} 个无连线任务 · 按时间排序`,
      x: startX - 20,
      y: Math.max(20, indTopY - 40),
      w: Math.max(CARD_W + 40, indMaxX - startX + 40),
      h: Math.max(CARD_H + 64, indMaxY - indTopY + 62)
    });
  }

  return {
    positions,
    bands,
    mode: 'global_evolution',
    stats: {
      connected: connected.length,
      independent: independent.length,
      chains: components.length,
      bounds: {minX: startX, minY: evolutionMinY, maxX: evolutionMaxX, maxY: evolutionMaxY}
    }
  };
}

// Compatibility export alias: always delegates to the global evolution layout, removing the legacy 3-bucket layout.
export const computeTimelineTopologyLayout = computeGlobalEvolutionLayout;

function edgeGeom(ax, ay, bx, by) {
  if (bx < ax + 24) {
    const spanY = Math.abs(by - ay);
    const midY = spanY > 116 ? (ay + by) / 2 : (ay <= by ? Math.min(ay, by) - 68 : Math.max(ay, by) + 68);
    const midX = (ax + bx) / 2;
    const d = `M${ax},${ay} C${ax + 68},${ay} ${ax + 68},${midY} ${midX},${midY} S${bx - 68},${by} ${bx},${by}`;
    return {d, mx: midX, my: midY};
  }
  const spanX = bx - ax;
  const spanY = Math.abs(by - ay);
  // Long edges spanning multiple layers on roughly the same row: arc smoothly upward to avoid crossing intermediate cards or obscuring labels.
  if (spanX > CARD_W + GAP_X * 0.8 && spanY < CARD_H * 0.85) {
    const arch = Math.min(118, 76 + Math.round((spanX - CARD_W) * 0.06));
    const liftY = Math.min(ay, by) - arch;
    const c1x = ax + spanX * 0.28;
    const c2x = bx - spanX * 0.28;
    const d = `M${ax},${ay} C${c1x},${liftY} ${c2x},${liftY} ${bx},${by}`;
    const mx = 0.125 * ax + 0.375 * c1x + 0.375 * c2x + 0.125 * bx;
    const my = 0.125 * ay + 0.375 * liftY + 0.375 * liftY + 0.125 * by;
    return {d, mx, my};
  }
  const dx = Math.max(46, Math.min(168, spanX * 0.45));
  const c1x = ax + dx, c1y = ay;
  const c2x = bx - dx, c2y = by;
  const d = `M${ax},${ay} C${c1x},${c1y} ${c2x},${c2y} ${bx},${by}`;
  const mx = 0.125 * ax + 0.375 * c1x + 0.375 * c2x + 0.125 * bx;
  const my = 0.125 * ay + 0.375 * c1y + 0.375 * c2y + 0.125 * by;
  return {d, mx, my};
}

function el(tag, cls, ...children) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  n.append(...children.flat().filter(x => x != null && x !== false));
  return n;
}

function microIcon(d) {
  const s = svg('svg', {viewBox: '0 0 24 24', width: 13, height: 13, 'aria-hidden': 'true', class: 'icon'});
  s.append(svg('path', {d}));
  return s;
}

const ICONS = {
  check: 'M5 13l4 4L19 7',
  send: 'M22 2 11 13M22 2l-7 20-4-9-9-4 20-7Z',
  halt: 'M6 6h12v12H6Z'
};

export function mountAgentCanvas(host, opts) {
  // Never place the project leader on the canvas or include it in edges.
  const agents = (opts.agents || []).filter(a => a && a.role !== 'coordinator');
  const rawEdges = opts.edges || [];
  const showInferred = opts.showInferred !== false;
  const {
    layout = {}, selected = '',
    viewport = {x: 0, y: 0, scale: 1, initialized: false},
    preferredScale = 0,
    onSelect, onLocalLayout, onNodeDragEnd,
    onQuickSend, onQuickAccept, onQuickHalt,
    onZoomChange, onZoomUser, onOpenTodo
  } = opts;

  const byKey = new Map(agents.map(a => [a.key, a]));
  const visibleEdges = rawEdges.filter(e =>
    e && byKey.has(e.from) && byKey.has(e.to) && e.from !== e.to &&
    (showInferred || edgeStrength(e) === 'causal')
  );

  const auto = computeGlobalEvolutionLayout(agents, visibleEdges);
  const pos = new Map();
  for (const a of agents) {
    const saved = layout?.[a.key];
    if (saved && Number.isFinite(saved.x) && Number.isFinite(saved.y)) {
      pos.set(a.key, {x: saved.x, y: saved.y});
    } else {
      pos.set(a.key, {...(auto.positions[a.key] || {x: 56, y: 74})});
    }
  }

  const upMap = new Map(agents.map(a => [a.key, []]));
  const downMap = new Map(agents.map(a => [a.key, []]));
  for (const e of visibleEdges) {
    downMap.get(e.from).push(e.to);
    upMap.get(e.to).push(e.from);
  }

  const computeChain = focusKey => {
    const set = new Set();
    if (!focusKey || !byKey.has(focusKey)) return set;
    for (const dirMap of [upMap, downMap]) {
      const q = [focusKey];
      while (q.length) {
        const cur = q.shift();
        set.add(cur);
        for (const nxt of dirMap.get(cur) || []) {
          if (!set.has(nxt)) { set.add(nxt); q.push(nxt); }
        }
      }
    }
    return set;
  };

  let hoveredKey = '';
  let hoveredEdgeId = '';
  let pinnedEdgeId = '';

  const world = el('div', 'canvas-world');
  const bandLayer = el('div', 'band-layer');
  const renderBands = bands => {
    bandLayer.replaceChildren();
    for (const b of bands || []) {
      const bd = el('div', `timeline-band tier-${b.tier}`,
        el('div', 'band-header',
          el('span', 'band-title', b.title),
          el('span', 'band-sub', b.sub)
        )
      );
      bd.style.left = `${b.x}px`;
      bd.style.top = `${b.y}px`;
      bd.style.width = `${b.w}px`;
      bd.style.height = `${b.h}px`;
      bandLayer.append(bd);
    }
  };
  renderBands(auto.bands);

  const svgLayer = svg('svg', {class: 'edge-layer', width: 1, height: 1, overflow: 'visible', 'aria-hidden': 'true'});
  const defs = svg('defs');
  const mkArrow = (id, cls, hollow = false) => {
    const m = svg('marker', {
      id,
      viewBox: '0 0 10 10',
      refX: hollow ? 9 : 8.5,
      refY: 5,
      markerWidth: hollow ? 6.5 : 7,
      markerHeight: hollow ? 6.5 : 7,
      orient: 'auto-start-reverse'
    });
    if (hollow) {
      m.append(svg('path', {d: 'M1.5 1.8L8.8 5L1.5 8.2Z', class: cls}));
    } else {
      m.append(svg('path', {d: 'M1 1.4L9.2 5L1 8.6Z', class: cls}));
    }
    return m;
  };
  defs.append(
    mkArrow('ph-arrow-auto', 'arrow-head auto'),
    mkArrow('ph-arrow-active', 'arrow-head active'),
    mkArrow('ph-arrow-amber', 'arrow-head amber'),
    mkArrow('ph-arrow-green', 'arrow-head green'),
    mkArrow('ph-arrow-blue', 'arrow-head blue'),
    mkArrow('ph-arrow-indigo', 'arrow-head indigo'),
    mkArrow('ph-arrow-teal', 'arrow-head teal'),
    mkArrow('ph-arrow-orange', 'arrow-head orange'),
    mkArrow('ph-arrow-violet', 'arrow-head violet'),
    mkArrow('ph-arrow-red', 'arrow-head red'),
    mkArrow('ph-arrow-inferred-hollow', 'arrow-head inferred-hollow', true)
  );
  svgLayer.append(defs);

  const edgeGroup = svg('g', {class: 'edges-group'});
  svgLayer.append(edgeGroup);

  const edgeLabelsLayer = el('div', 'edge-labels-layer');
  const nodeLayer = el('div', 'node-layer');
  world.append(bandLayer, svgLayer, edgeLabelsLayer, nodeLayer);

  // Edge detail popover (shown on hover or click: tier + short label + plain-language rationale)
  const edgePopover = el('div', 'edge-popover');
  edgePopover.hidden = true;

  const minimap = el('div', 'canvas-minimap',
    el('div', 'minimap-head', el('span', '', '全局演进概览'), el('span', 'mono dim', `${agents.length} 个节点`))
  );
  minimap.hidden = true;
  const miniSvg = svg('svg', {class: 'minimap-svg', viewBox: '0 0 184 92'});
  const miniViewportRect = svg('rect', {class: 'minimap-vp', x: 0, y: 0, width: 40, height: 24, rx: 2});
  minimap.append(miniSvg);

  host.replaceChildren(world, edgePopover, minimap);

  const cardEls = new Map();
  const edgeRefs = [];
  const edgeById = new Map();
  let spaceHeld = false;
  let miniBounds = {minX: 0, minY: 0, scale: 0.05, padX: 8, padY: 8};

  const minScaleFor = () => (host.clientWidth > 0 && host.clientWidth < 560 ? 0.24 : 0.32);
  const clampScale = s => Math.max(minScaleFor(), Math.min(1.8, s));
  const cardHeight = key => {
    const c = cardEls.get(key);
    return c ? (c.offsetHeight || CARD_H) : CARD_H;
  };

  const renderEdgePopover = edge => {
    if (!edge) {
      edgePopover.hidden = true;
      edgePopover.replaceChildren();
      return;
    }
    const str = edgeStrength(edge);
    const noun = edgeNoun(edge);
    const fromTitle = byKey.get(edge.from)?.title || edge.from;
    const toTitle = byKey.get(edge.to)?.title || edge.to;
    const basis = edge.basis || (str === 'causal' ? '确凿上游因果关系' : '语义推断关联，可由主管补标因果依据');
    const strengthPill = el('span', `edge-pop-badge ${str}`, str === 'causal' ? '确凿因果' : '语义推断');
    const nounEl = el('strong', 'edge-pop-noun', noun);
    const closeBtn = pinnedEdgeId === edge.id ? el('button', 'edge-pop-close', '×') : null;
    if (closeBtn) {
      closeBtn.type = 'button';
      closeBtn.title = '关闭连线说明';
      closeBtn.onclick = e => {
        e.stopPropagation();
        pinnedEdgeId = '';
        hoveredEdgeId = '';
        refreshChainHighlight();
      };
    }
    edgePopover.replaceChildren(
      el('div', 'edge-pop-head', el('div', 'edge-pop-tags', strengthPill, nounEl), closeBtn),
      el('div', 'edge-pop-pair', `${fromTitle} → ${toTitle}`),
      el('p', 'edge-pop-basis', basis)
    );
    edgePopover.hidden = false;
  };

  const updateMinimap = () => {
    if (!agents.length || host.clientWidth < 600 || host.clientHeight <= 0) {
      minimap.hidden = true;
      miniSvg.replaceChildren();
      return;
    }
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const a of agents) {
      const p = pos.get(a.key);
      if (!p) continue;
      minX = Math.min(minX, p.x);
      minY = Math.min(minY, p.y);
      maxX = Math.max(maxX, p.x + CARD_W);
      maxY = Math.max(maxY, p.y + cardHeight(a.key));
    }
    if (!Number.isFinite(minX)) {
      minimap.hidden = true;
      miniSvg.replaceChildren();
      return;
    }
    const spanX = Math.max(300, maxX - minX + 120);
    const spanY = Math.max(200, maxY - minY + 120);
    const scale = Math.min(168 / spanX, 76 / spanY);
    const padX = (184 - (maxX - minX) * scale) / 2;
    const padY = (92 - (maxY - minY) * scale) / 2;
    miniBounds = {minX, minY, scale, padX, padY};

    const children = [];
    for (const e of visibleEdges) {
      const pa = pos.get(e.from), pb = pos.get(e.to);
      if (!pa || !pb) continue;
      children.push(svg('line', {
        x1: padX + (pa.x + CARD_W - minX) * scale,
        y1: padY + (pa.y + CARD_H / 2 - minY) * scale,
        x2: padX + (pb.x - minX) * scale,
        y2: padY + (pb.y + CARD_H / 2 - minY) * scale,
        class: `mini-edge ${edgeVisual(e).cls}`
      }));
    }
    for (const a of agents) {
      const p = pos.get(a.key);
      if (!p) continue;
      let cls = 'mini-node';
      if (a.state === 'error' || a.state === 'halted') cls += ' red';
      else if (a.state === 'needs_you' || a.state === 'waiting_dep' || a.role === 'todo_wait') cls += ' amber';
      else if (a.state === 'working') cls += ' green';
      else if (a.role === 'reviewer') cls += ' violet';
      children.push(svg('rect', {
        x: padX + (p.x - minX) * scale,
        y: padY + (p.y - minY) * scale,
        width: Math.max(5, CARD_W * scale),
        height: Math.max(3.5, CARD_H * scale),
        rx: 1.5,
        class: cls
      }));
    }
    const vw = host.clientWidth || 800;
    const vh = host.clientHeight || 500;
    const wLeft = -viewport.x / viewport.scale;
    const wTop = -viewport.y / viewport.scale;
    miniViewportRect.setAttribute('x', String(padX + (wLeft - minX) * scale));
    miniViewportRect.setAttribute('y', String(padY + (wTop - minY) * scale));
    miniViewportRect.setAttribute('width', String(Math.max(10, (vw / viewport.scale) * scale)));
    miniViewportRect.setAttribute('height', String(Math.max(8, (vh / viewport.scale) * scale)));
    children.push(miniViewportRect);
    miniSvg.replaceChildren(...children);
    minimap.hidden = false;
  };

  const applyTransform = (animate = false) => {
    world.classList.toggle('smooth-pan', animate);
    world.style.transform = `translate(${viewport.x}px, ${viewport.y}px) scale(${viewport.scale})`;
    const gridSize = Math.max(14, Math.round(24 * viewport.scale));
    host.style.backgroundSize = `${gridSize}px ${gridSize}px`;
    host.style.backgroundPosition = `${viewport.x % gridSize}px ${viewport.y % gridSize}px`;
    host.dataset.scale = String(viewport.scale);
    onZoomChange?.(viewport.scale);
    updateMinimap();
  };

  miniSvg.addEventListener('pointerdown', e => {
    e.stopPropagation();
    const r = miniSvg.getBoundingClientRect();
    const mx = ((e.clientX - r.left) / r.width) * 184;
    const my = ((e.clientY - r.top) / r.height) * 92;
    const wx = miniBounds.minX + (mx - miniBounds.padX) / miniBounds.scale;
    const wy = miniBounds.minY + (my - miniBounds.padY) / miniBounds.scale;
    viewport.x = Math.round(host.clientWidth / 2 - wx * viewport.scale);
    viewport.y = Math.round(host.clientHeight / 2 - wy * viewport.scale);
    applyTransform(true);
  });

  const refreshChainHighlight = () => {
    const activeEdgeId = hoveredEdgeId || pinnedEdgeId;
    const activeEdge = activeEdgeId ? edgeById.get(activeEdgeId) : null;
    renderEdgePopover(activeEdge);

    if (activeEdge) {
      const endSet = new Set([activeEdge.from, activeEdge.to]);
      for (const ref of edgeRefs) {
        const isHit = ref.edge.id === activeEdge.id;
        ref.g.setAttribute('class', `edge-item ${ref.visMeta.cls}${isHit ? ' active' : ' muted'}`);
        if (ref.tag) {
          ref.tag.className = `edge-tag ${ref.visMeta.cls}${isHit ? ' active' : ' muted'}`;
        }
        ref.vis.setAttribute('marker-end', `url(#${ref.visMeta.marker})`);
      }
      for (const [key, c] of cardEls.entries()) {
        c.classList.toggle('chain-hi', endSet.has(key));
        c.classList.toggle('muted', !endSet.has(key));
      }
      return;
    }

    const focus = hoveredKey || selected;
    const chain = computeChain(focus);
    const hasFocus = chain.size > 0;
    for (const ref of edgeRefs) {
      const isChain = hasFocus && chain.has(ref.edge.from) && chain.has(ref.edge.to);
      const isMuted = hasFocus && !isChain;
      ref.g.setAttribute('class', `edge-item ${ref.visMeta.cls}${isChain ? ' active' : ''}${isMuted ? ' muted' : ''}`);
      if (ref.tag) {
        ref.tag.className = `edge-tag ${ref.visMeta.cls}${isChain ? ' active' : ''}${isMuted ? ' muted' : ''}`;
      }
      ref.vis.setAttribute('marker-end', `url(#${ref.visMeta.marker})`);
    }
    for (const [key, c] of cardEls.entries()) {
      c.classList.toggle('chain-hi', hasFocus && chain.has(key));
      c.classList.toggle('muted', hasFocus && !chain.has(key));
    }
  };

  const updateEdges = () => {
    for (const ref of edgeRefs) {
      const a = pos.get(ref.edge.from);
      const b = pos.get(ref.edge.to);
      if (!a || !b) continue;
      const geom = edgeGeom(a.x + CARD_W, a.y + cardHeight(ref.edge.from) / 2, b.x, b.y + cardHeight(ref.edge.to) / 2);
      ref.vis.setAttribute('d', geom.d);
      ref.hit.setAttribute('d', geom.d);
      if (ref.tag) {
        ref.tag.style.left = `${geom.mx}px`;
        ref.tag.style.top = `${geom.my}px`;
      }
    }
    refreshChainHighlight();
    updateMinimap();
  };

  for (const edge of visibleEdges) {
    const visMeta = edgeVisual(edge);
    const noun = edgeNoun(edge);
    const str = visMeta.strength;
    edgeById.set(edge.id, edge);

    const g = svg('g', {
      class: `edge-item ${visMeta.cls}`,
      'data-edge': edge.id,
      'data-edge-kind': edge.kind || '',
      'data-edge-strength': str,
      'data-edge-relation': edge.relation || '',
      'data-edge-status': edge.status || '',
      'data-from': edge.from,
      'data-to': edge.to
    });
    const hit = svg('path', {class: 'edge-hit'});
    const vis = svg('path', {
      class: 'edge-stroke',
      'stroke-dasharray': visMeta.dash,
      'marker-end': `url(#${visMeta.marker})`
    });
    const fromTitle = byKey.get(edge.from)?.title || edge.from;
    const toTitle = byKey.get(edge.to)?.title || edge.to;
    const strText = str === 'causal' ? '确凿因果' : '语义推断';
    g.append(
      svg('title', {}, `[${strText} · ${noun}] ${fromTitle} → ${toTitle}${edge.basis ? '：' + edge.basis : ''}`),
      hit,
      vis
    );

    const onEdgeEnter = () => {
      if (hoveredEdgeId !== edge.id) {
        hoveredEdgeId = edge.id;
        refreshChainHighlight();
      }
    };
    const onEdgeLeave = () => {
      if (hoveredEdgeId === edge.id) {
        hoveredEdgeId = '';
        refreshChainHighlight();
      }
    };
    const onEdgeClick = e => {
      e.stopPropagation();
      pinnedEdgeId = pinnedEdgeId === edge.id ? '' : edge.id;
      refreshChainHighlight();
    };
    hit.addEventListener('pointerenter', onEdgeEnter);
    hit.addEventListener('pointerleave', onEdgeLeave);
    hit.addEventListener('click', onEdgeClick);

    const tag = el('button', `edge-tag ${visMeta.cls}`,
      str === 'inferred' ? el('span', 'edge-inferred-mark', '推断') : null,
      el('span', 'edge-noun-txt', noun)
    );
    tag.type = 'button';
    tag.dataset.edgeId = edge.id;
    tag.dataset.edgeKind = edge.kind || '';
    tag.dataset.edgeStrength = str;
    tag.dataset.edgeRelation = edge.relation || '';
    tag.title = `${strText} · ${noun}${edge.basis ? '：' + edge.basis : ''}`;
    tag.addEventListener('pointerdown', e => e.stopPropagation());
    tag.addEventListener('pointerenter', onEdgeEnter);
    tag.addEventListener('pointerleave', onEdgeLeave);
    tag.addEventListener('click', onEdgeClick);
    edgeLabelsLayer.append(tag);

    edgeGroup.append(g);
    edgeRefs.push({edge, g, hit, vis, tag, visMeta});
  }

  for (const a of agents) {
    const p = pos.get(a.key);
    const st = AGENT_STATES[a.state] || AGENT_STATES.idle;
    const role = ROLE_META[a.role] || ROLE_META.worker;
    const isChosen = a.key === selected;
    const isTodoWait = !!(a.read_only || a.role === 'todo_wait');
    const hasAlert = a.state === 'needs_you' || a.state === 'error' || a.review_verdict === 'conflict' || (a.wait && a.wait.expired);

    const cardCls = [
      'node-card', 'agent-card', `tone-${st.tone}`, `role-${a.role || 'worker'}`,
      isTodoWait ? 'todo-wait-card' : '',
      isChosen ? 'chosen' : '',
      hasAlert ? 'alert-pulse' : ''
    ].filter(Boolean).join(' ');

    const card = el('article', cardCls);
    card.dataset.nodeId = a.key;
    card.dataset.role = a.role || 'worker';
    card.tabIndex = 0;
    card.setAttribute('role', 'button');
    card.setAttribute('aria-pressed', String(isChosen));
    card.setAttribute('aria-label', `${role.label} ${a.title}，状态 ${st.label}`);
    card.style.left = `${p.x}px`;
    card.style.top = `${p.y}px`;
    card.style.setProperty('--role-color', role.color);

    const roleBar = el('div', 'node-track-bar');
    const header = el('div', 'node-head',
      el('div', 'node-head-left',
        el('span', `dot ${st.tone}${st.pulse ? ' pulse' : ''}`),
        el('span', 'node-state-txt', st.label),
        el('span', `agent-role-tag role-${a.role || 'worker'}`, role.label)
      ),
      el('span', 'node-mono-meta', formatRelTime(a.sort_ts))
    );

    const titleEl = el('div', 'node-title', a.title || a.session || a.key);
    let subText = '';
    if (isTodoWait) {
      subText = Array.isArray(a.blocked_by) && a.blocked_by.length
        ? `等待前置：${a.blocked_by.join('、')}`
        : '前置已满足 · 待启动执行';
    } else {
      const hostBits = [a.machine_name || a.machine || '', a.launcher || a.model || ''].filter(Boolean);
      subText = hostBits.join(' · ') || a.key;
    }
    const subEl = el('div', isTodoWait ? 'agent-subline' : 'agent-subline mono', subText);

    const footItems = [];
    if (a.anomalies?.length) {
      footItems.push(el('span', `agent-badge ${a.churn_level === 'critical' ? 'red' : 'amber'}`, `异常 ${a.anomalies.length}`));
    }
    if (a.wait) {
      const rem = a.wait.until ? formatRemain(a.wait.remain_sec) : '';
      footItems.push(el('span', `agent-badge ${a.wait.expired ? 'amber' : 'cyan'}`, `等待 · ${rem || a.wait.waiting_on || '复核'}`));
    }
    if (!isTodoWait && Array.isArray(a.blocked_by) && a.blocked_by.length) {
      footItems.push(el('span', 'agent-badge amber', `等前置 ${a.blocked_by.length}`));
    }
    if (a.todo_badge) {
      const tb = el('button', 'todo-micro-badge', `待办 ${a.todo_badge.id}`);
      tb.type = 'button';
      tb.title = `关联待办：${a.todo_badge.title}`;
      tb.onpointerdown = e => e.stopPropagation();
      tb.onclick = e => { e.stopPropagation(); onOpenTodo?.(a.todo_badge); };
      footItems.push(tb);
    } else if (a.accepted) {
      footItems.push(el('span', 'agent-badge green', '已收口'));
    } else if (a.pending_interactions > 0) {
      footItems.push(el('span', 'agent-badge amber', `${a.pending_interactions} 项待确认`));
    }
    if (isTodoWait) {
      footItems.push(el('span', `agent-badge ${a.state === 'waiting_dep' ? 'amber' : 'green'}`, a.state === 'waiting_dep' ? '只读 · 待解锁' : '只读 · 已解锁'));
    }
    const footer = el('div', 'node-foot', ...footItems);

    const quickBtns = [];
    if (!a.planned && !isTodoWait) {
      const qS = el('button', 'qbtn', microIcon(ICONS.send));
      qS.type = 'button'; qS.title = '追加指令';
      qS.onpointerdown = e => e.stopPropagation();
      qS.onclick = e => { e.stopPropagation(); onQuickSend?.(a); };
      quickBtns.push(qS);
    }
    if (!a.accepted && !a.planned && !isTodoWait) {
      const qA = el('button', 'qbtn', microIcon(ICONS.check));
      qA.type = 'button'; qA.title = '确认收口';
      qA.onpointerdown = e => e.stopPropagation();
      qA.onclick = e => { e.stopPropagation(); onQuickAccept?.(a); };
      quickBtns.push(qA);
    }
    if (!a.planned && !isTodoWait && (a.churn_level === 'critical' || a.state === 'error')) {
      const qH = el('button', 'qbtn danger', microIcon(ICONS.halt));
      qH.type = 'button'; qH.title = '停止会话';
      qH.onpointerdown = e => e.stopPropagation();
      qH.onclick = e => { e.stopPropagation(); onQuickHalt?.(a); };
      quickBtns.push(qH);
    }
    const quickBar = el('div', 'node-quick', ...quickBtns);

    card.append(roleBar, header, titleEl, subEl, footer, quickBar);

    card.addEventListener('pointerenter', () => {
      if (hoveredKey !== a.key) {
        hoveredKey = a.key;
        refreshChainHighlight();
      }
    });
    card.addEventListener('pointerleave', () => {
      if (hoveredKey === a.key) {
        hoveredKey = '';
        refreshChainHighlight();
      }
    });

    card.addEventListener('pointerdown', e => {
      if (e.button !== 0 || spaceHeld) return;
      e.stopPropagation();
      const startX = e.clientX, startY = e.clientY;
      const origin = {...pos.get(a.key)};
      let moved = false;
      const onMove = ev => {
        const dx = (ev.clientX - startX) / viewport.scale;
        const dy = (ev.clientY - startY) / viewport.scale;
        if (!moved && Math.hypot(ev.clientX - startX, ev.clientY - startY) > 4) {
          moved = true;
          card.classList.add('dragging');
        }
        if (moved) {
          const nx = Math.round(origin.x + dx);
          const ny = Math.round(origin.y + dy);
          pos.set(a.key, {x: nx, y: ny});
          card.style.left = `${nx}px`;
          card.style.top = `${ny}px`;
          updateEdges();
        }
      };
      const onUp = () => {
        window.removeEventListener('pointermove', onMove);
        window.removeEventListener('pointerup', onUp);
        window.removeEventListener('pointercancel', onUp);
        card.classList.remove('dragging');
        if (moved) {
          onLocalLayout?.({[a.key]: {...pos.get(a.key)}});
          onNodeDragEnd?.(a.key);
        } else {
          pinnedEdgeId = '';
          onSelect?.(a.key);
        }
      };
      window.addEventListener('pointermove', onMove);
      window.addEventListener('pointerup', onUp);
      window.addEventListener('pointercancel', onUp);
    });

    card.addEventListener('keydown', e => {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        pinnedEdgeId = '';
        onSelect?.(a.key);
      }
    });

    nodeLayer.append(card);
    cardEls.set(a.key, card);
  }

  const onHostPointerDown = e => {
    if (e.button !== 0 && e.button !== 1) return;
    if (!spaceHeld && e.target.closest('.node-card, .canvas-minimap, .edge-popover, .edge-tag')) return;
    const startX = e.clientX, startY = e.clientY;
    const origX = viewport.x, origY = viewport.y;
    let panned = false;
    host.classList.add('panning');
    const onMove = ev => {
      if (Math.hypot(ev.clientX - startX, ev.clientY - startY) > 3) panned = true;
      viewport.x = origX + (ev.clientX - startX);
      viewport.y = origY + (ev.clientY - startY);
      applyTransform(false);
    };
    const onUp = () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
      window.removeEventListener('pointercancel', onUp);
      host.classList.remove('panning');
      if (!panned) {
        if (pinnedEdgeId) {
          pinnedEdgeId = '';
          refreshChainHighlight();
        }
        if (selected) onSelect?.('');
      }
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
    window.addEventListener('pointercancel', onUp);
  };
  host.addEventListener('pointerdown', onHostPointerDown);

  const onWheel = e => {
    e.preventDefault();
    const rect = host.getBoundingClientRect();
    const px = e.clientX - rect.left;
    const py = e.clientY - rect.top;
    const factor = e.deltaY < 0 ? 1.1 : 0.91;
    const nextScale = clampScale(viewport.scale * factor);
    const ratio = nextScale / viewport.scale;
    viewport.x = px - (px - viewport.x) * ratio;
    viewport.y = py - (py - viewport.y) * ratio;
    viewport.scale = nextScale;
    applyTransform(false);
    onZoomUser?.(viewport.scale);
  };
  host.addEventListener('wheel', onWheel, {passive: false});

  const onKeyDown = e => {
    if (e.code === 'Space' && !/INPUT|TEXTAREA|SELECT/.test(document.activeElement?.tagName || '')) {
      spaceHeld = true;
      host.classList.add('space-pan');
    }
  };
  const onKeyUp = e => {
    if (e.code === 'Space') {
      spaceHeld = false;
      host.classList.remove('space-pan');
    }
  };
  window.addEventListener('keydown', onKeyDown);
  window.addEventListener('keyup', onKeyUp);

  const fitBox = (targetList, animated = false, maxScale = 1.0, overrideScale = 0) => {
    if (!targetList.length) return;
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const a of targetList) {
      const p = pos.get(a.key);
      if (!p) continue;
      minX = Math.min(minX, p.x);
      minY = Math.min(minY, p.y);
      maxX = Math.max(maxX, p.x + CARD_W);
      maxY = Math.max(maxY, p.y + cardHeight(a.key));
    }
    if (!Number.isFinite(minX)) return;
    const vw = host.clientWidth || 920;
    const vh = host.clientHeight || 520;
    const padX = vw < 560 ? 20 : 52;
    const padTop = vw < 560 ? 72 : 76;
    const padBottom = vw < 560 ? 56 : 64;
    const boxMinY = Math.max(0, minY - 36);
    const contentW = Math.max(1, maxX - minX);
    const contentH = Math.max(1, maxY - boxMinY);
    const availW = Math.max(120, vw - padX * 2);
    const availH = Math.max(120, vh - padTop - padBottom);
    const autoS = clampScale(Math.min(availW / contentW, availH / contentH, maxScale));
    const s = overrideScale > 0 ? clampScale(overrideScale) : autoS;
    viewport.scale = Number(s.toFixed(3));
    viewport.x = Math.round((vw - contentW * viewport.scale) / 2 - minX * viewport.scale);
    viewport.y = Math.round(padTop + (availH - contentH * viewport.scale) / 2 - boxMinY * viewport.scale);
    viewport.initialized = true;
    applyTransform(animated);
  };

  const fitAll = (animated = true, usePreferred = false) => fitBox(agents, animated, 0.98, usePreferred ? preferredScale : 0);
  const focusLatest = (animated = true, usePreferred = false) => {
    const active = agents.filter(a => a.state === 'working' || a.state === 'needs_you' || a.state === 'unread');
    fitBox(active.length ? active : agents, animated, 1.0, usePreferred ? preferredScale : 0);
  };
  const focusNode = key => {
    const p = pos.get(key);
    if (!p) return;
    const vw = host.clientWidth || 920;
    const vh = host.clientHeight || 520;
    viewport.scale = clampScale(Math.max(viewport.scale, 0.92));
    viewport.x = Math.round(vw / 2 - (p.x + CARD_W / 2) * viewport.scale);
    viewport.y = Math.round(vh / 2 - (p.y + cardHeight(key) / 2) * viewport.scale);
    applyTransform(true);
  };
  const zoomBy = factor => {
    const vw = host.clientWidth || 920;
    const vh = host.clientHeight || 520;
    const cx = vw / 2, cy = vh / 2;
    const nextScale = clampScale(viewport.scale * factor);
    const ratio = nextScale / viewport.scale;
    viewport.x = cx - (cx - viewport.x) * ratio;
    viewport.y = cy - (cy - viewport.y) * ratio;
    viewport.scale = nextScale;
    applyTransform(false);
    onZoomUser?.(viewport.scale);
  };
  const autoLayout = () => {
    const fresh = computeGlobalEvolutionLayout(agents, visibleEdges);
    renderBands(fresh.bands);
    for (const a of agents) {
      const p = fresh.positions[a.key];
      if (!p) continue;
      pos.set(a.key, {...p});
      const c = cardEls.get(a.key);
      if (c) {
        c.style.left = `${p.x}px`;
        c.style.top = `${p.y}px`;
      }
    }
    updateEdges();
    fitAll(true, false);
    onLocalLayout?.(fresh.positions);
    return agents.length;
  };

  const onResize = () => updateMinimap();
  let resizeObserver = null;
  if (typeof ResizeObserver === 'function') {
    resizeObserver = new ResizeObserver(onResize);
    resizeObserver.observe(host);
  }
  window.addEventListener('resize', onResize);

  updateEdges();
  if (!viewport.initialized) fitAll(false, preferredScale > 0);
  else applyTransform(false);

  return {
    focusLatest,
    fitAll,
    focusNode,
    zoomBy,
    autoLayout,
    destroy() {
      if (resizeObserver) resizeObserver.disconnect();
      window.removeEventListener('resize', onResize);
      host.removeEventListener('pointerdown', onHostPointerDown);
      host.removeEventListener('wheel', onWheel);
      window.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('keyup', onKeyUp);
    }
  };
}
