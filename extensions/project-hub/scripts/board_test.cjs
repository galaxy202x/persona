// Project Hub 0.7.0 offline Chromium end-to-end interaction and responsive verification
// Covers: 1440px light/dark themes, 820px/980px embedded desktop, 390px mobile, and null-safety checks.
// Loads local WebBundle assets and synthetic test data only, with zero external network requests.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

function loadPlaywright() {
  const candidates = [
    process.env.PLAYWRIGHT_CORE_PATH,
    'playwright-core'
  ].filter(Boolean);
  for (const mod of candidates) {
    try {
      return require(mod);
    } catch (_) {}
  }
  throw new Error('playwright-core not found; set NODE_PATH or PLAYWRIGHT_CORE_PATH and retry');
}

const {chromium} = loadPlaywright();

function findChromiumExecutable() {
  if (process.env.CHROMIUM) return process.env.CHROMIUM;
  try {
    const def = chromium.executablePath();
    if (def && fs.existsSync(def)) return undefined;
  } catch (_) {}
  const cacheDirs = [
    process.env.PLAYWRIGHT_BROWSERS_PATH,
    path.join(os.homedir(), '.cache', 'ms-playwright')
  ].filter(Boolean);
  for (const dir of cacheDirs) {
    if (!fs.existsSync(dir)) continue;
    const entries = fs.readdirSync(dir)
      .filter(n => n.startsWith('chromium_headless_shell-') || n.startsWith('chromium-'))
      .sort()
      .reverse();
    for (const name of entries) {
      for (const rel of [
        path.join(name, 'chrome-headless-shell-linux64', 'chrome-headless-shell'),
        path.join(name, 'chrome-linux64', 'chrome'),
        path.join(name, 'chrome-linux', 'chrome')
      ]) {
        const full = path.join(dir, rel);
        if (fs.existsSync(full)) return full;
      }
    }
  }
  for (const sys of ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome']) {
    if (fs.existsSync(sys)) return sys;
  }
  return undefined;
}

function findChromiumEnv() {
  const env = {...process.env};
  if (process.env.CHROMIUM_LIB_DIR) {
    env.LD_LIBRARY_PATH = [env.LD_LIBRARY_PATH, process.env.CHROMIUM_LIB_DIR].filter(Boolean).join(':');
  }
  return env;
}

const ALLOWED_ACTIONS = new Set([
  'accept_agent', 'add_agent_node', 'add_record', 'approve', 'archive_project',
  'clear_usage_stats', 'create_project', 'delete_job', 'delete_target', 'dismiss',
  'halt_agent', 'infer_relations', 'kb_put_doc', 'kb_writeback_apply', 'kb_writeback_undo',
  'launch_team_agent', 'nudge_leader', 'pin_project', 'promote_record',
  'refresh_summary', 'reject_agent', 'remove_agent_node', 'resolve_interaction',
  'run_job', 'run_verify', 'save_agent_wait', 'save_charter', 'save_job',
  'save_target', 'save_ui_prefs', 'scan_minutes', 'send_team_agent',
  'spawn_leader', 'sync_leader_progress', 'toggle_inject', 'toggle_job',
  'track_usage', 'update_project'
]);

const REMOVED_ACTIONS = new Set([
  'accept_node', 'adopt_node', 'advance_ready', 'apply_preview', 'attach_agent',
  'attach_reviewer', 'create_node', 'create_track', 'delete_atc_slot',
  'detach_agent', 'done_node', 'interrupt_agent', 'launch_agent', 'link_agents',
  'link_nodes', 'patch_node', 'queue_add', 'queue_claim', 'queue_complete',
  'queue_delete', 'reject_node', 'release_atc_waiter', 'remove_node',
  'reopen_node', 'save_atc_slot', 'save_layout', 'send_agent', 'set_wait',
  'unlink_agents', 'unlink_nodes'
]);

async function setupPage(browser, width, height, darkMode = true, initialPrefs = null) {
  const page = await browser.newPage({viewport: {width, height}, deviceScaleFactor: 2});
  const errors = [];
  page.on('pageerror', e => { console.error('[pageerror]', e); errors.push(String(e)); });
  page.on('console', m => { if (m.type() === 'error') { console.error('[console.error]', m.text()); errors.push(m.text()); } });
  page.on('dialog', async d => { errors.push('unexpected dialog: ' + d.message()); await d.dismiss(); });

  await page.route('**/*', route => {
    const url = new URL(route.request().url());
    const file = url.pathname.slice(1);
    if (url.hostname !== 'board.invalid' || !['index.html', 'dag.js', 'bridge.js', 'app.js', 'styles.css'].includes(file)) {
      errors.push('blocked external request: ' + route.request().url());
      return route.abort();
    }
    return route.fulfill({path: path.join(__dirname, '../web/privileged/board', file)});
  });

  // Store simulated backend usage.json state in Node outside the host page to verify cross-reload persistence with zero browser storage.
  const backendState = {
    uiPrefs: {
      last_subview: 'topology',
      topology_mode: 'canvas',
      canvas_filter: '',
      canvas_zoom: 0,
      ...(initialPrefs || {})
    },
    usageEvents: []
  };

  await page.exposeFunction('__mockSavePrefs', patch => {
    Object.assign(backendState.uiPrefs, patch);
    return backendState.uiPrefs;
  });
  await page.exposeFunction('__mockGetPrefs', () => backendState.uiPrefs);
  await page.exposeFunction('__mockTrackUsage', evs => {
    backendState.usageEvents.push(...evs);
    return backendState.usageEvents.length;
  });
  await page.exposeFunction('__mockClearUsage', () => {
    backendState.usageEvents = [];
    return true;
  });
  await page.exposeFunction('__mockUsageStats', () => {
    const evs = backendState.usageEvents;
    const viewLabels = {
      topology: '拓扑画布',
      overview: '概览与拍板',
      charter: '原则与自验',
      routines: '例行维护',
      knowledge: '沉淀与讲解',
      home: '项目首页'
    };
    const featureCatalog = [
      {id: 'nav_decisions_shortcut', label: '等你拍板快捷入口', category: '导航总控'},
      {id: 'canvas_focus_latest', label: '画布定位最新', category: '拓扑画布'},
      {id: 'canvas_fit_all', label: '画布查看全部', category: '拓扑画布'},
      {id: 'canvas_auto_layout', label: '画布整理排版', category: '拓扑画布'},
      {id: 'canvas_zoom', label: '画布缩放', category: '拓扑画布'},
      {id: 'canvas_drag_node', label: '画布拖拽节点', category: '拓扑画布'},
      {id: 'canvas_select_node', label: '画布选中节点', category: '拓扑画布'},
      {id: 'canvas_filter', label: '画布状态筛选', category: '拓扑画布'},
      {id: 'cmdk_open', label: '打开 ⌘K 命令面板', category: '项目与通用'},
      {id: 'cmdk_execute', label: '执行 ⌘K 快捷命令', category: '项目与通用'},
      {id: 'theme_toggle', label: '切换深浅主题', category: '项目与通用'},
      {id: 'usage_stats_open', label: '查看使用统计面板', category: '项目与通用'},
      {id: 'knowledge_writeback', label: '知识库受控反写', category: '沉淀讲解'},
      {id: 'scan_minutes', label: '同步会议与日程', category: '项目与通用'}
    ];
    const enters = {};
    const dwell = {};
    const bounces = {};
    const clicks = {};
    let sessions = 0, totalEvents = 0, switches = 0, cmdkUses = 0, totalDwell = 0, bounceTotal = 0, leaveTotal = 0;
    for (const e of evs) {
      const n = e.count || 1;
      totalEvents += n;
      if (e.kind === 'view_enter') {
        enters[e.target] = (enters[e.target] || 0) + n;
        if (e.session_start) sessions++;
      } else if (e.kind === 'view_leave') {
        leaveTotal += n;
        const ms = Number(e.dwell_ms || 0);
        dwell[e.target] = (dwell[e.target] || 0) + ms;
        totalDwell += ms;
        if (e.bounced) {
          bounces[e.target] = (bounces[e.target] || 0) + n;
          bounceTotal += n;
        }
      } else if (e.kind === 'project_switch') {
        switches += n;
      } else {
        if (e.kind === 'cmdk_use') cmdkUses += n;
        clicks[e.target] = (clicks[e.target] || 0) + n;
      }
    }
    const views = Object.entries(viewLabels).map(([id, label]) => {
      const en = enters[id] || 0;
      const dw = dwell[id] || 0;
      const bo = bounces[id] || 0;
      return {
        view: id, label, enters: en, dwell_ms: dw,
        avg_dwell_ms: en ? Math.round(dw / en) : 0,
        bounces: bo, bounce_rate_pct: en ? Math.round((bo * 100) / en) : 0
      };
    }).sort((a, b) => (b.dwell_ms - a.dwell_ms) || (b.enters - a.enters));
    const top_features = featureCatalog
      .filter(f => (clicks[f.id] || 0) > 0)
      .map(f => ({...f, count: clicks[f.id]}))
      .sort((a, b) => b.count - a.count);
    const unused_features = featureCatalog.filter(f => !(clicks[f.id] > 0));
    const win = days => ({
      days,
      active_days: totalEvents > 0 ? 1 : 0,
      sessions,
      total_events: totalEvents,
      project_switches: switches,
      cmdk_uses: cmdkUses,
      total_dwell_ms: totalDwell,
      bounce_total: bounceTotal,
      bounce_rate_pct: leaveTotal ? Math.round((bounceTotal * 100) / leaveTotal) : 0,
      views,
      top_features,
      unused_features
    });
    return {
      retention_days: 30,
      last_7d: win(7),
      last_30d: win(30),
      ui_prefs: backendState.uiPrefs,
      updated_at: new Date().toISOString()
    };
  });

  await page.addInitScript(({isDark}) => {
    const nowSec = Math.floor(Date.now() / 1000);
    const nowISO = new Date(nowSec * 1000).toISOString();

    const makeProfile = (id, name) => ({
      id,
      name,
      goal: '默认直达拓扑首屏、主管顶部总控、零假连线与零假审批减法',
      note: '0.7.0 因果拓扑与减法重构',
      status: 'active',
      category: '',
      pinned: id === 'proj-hub',
      aliases: ['project-hub'],
      keywords: ['工作台'],
      people: ['Alice'],
      chats: [],
      dirs: ['devbox:/workspace/project-hub'],
      linked_kb_projects: ['native-hub'],
      external_refs: [],
      charter: {
        north_star: 'docs/NORTH_STAR.md',
        product_doc: 'docs/PRODUCT.md',
        design_doc: 'docs/DESIGN.md',
        security_doc: 'docs/SECURITY.md',
        verify_skill: '.claude/skills/verify/SKILL.md'
      },
      created_at: '2026-12-20T08:00:00Z',
      updated_at: nowISO
    });

    const profiles = {
      'proj-hub': makeProfile('proj-hub', '项目工作台 0.7.0'),
      'proj-docs': makeProfile('proj-docs', '文档与规范同步')
    };

    const settings = {
      machine: 'devbox',
      launcher: 'claude-opus',
      leader: 'lead-hub',
      leader_machine: 'devbox',
      leader_session: 'sess-leader',
      leader_auto_supervise: true,
      policy: 'yellow',
      redlines: '禁止绕过高危权限审批，禁止破坏 state.json 兼容',
      repos: ['org/project-hub'],
      contacts: [],
      locked: false,
      autonomous: false,
      since: ''
    };

    const leader_status = {
      bound: true,
      id: 'lead-hub',
      title: '工作台方向主管',
      project: 'native-hub',
      machine: 'devbox',
      session: 'sess-leader',
      session_state: 'working',
      auto_supervise: true,
      can_nudge: true,
      progress: {
        reached: '完成 0.7.0 后端因果拓扑、假审批减法与纯本地脱敏埋点，全量 race 单测通过',
        doing: '推进 0.7.0 前端拓扑默认首屏与 Chromium 离线端到端验收',
        needs_you: '确认生产配置权限与 1 项已完成会话收口',
        links: ['pr/project-hub/701', 'docs/API-0.7.0.md'],
        at: nowISO
      }
    };

    const charter = {
      north_star: 'docs/NORTH_STAR.md',
      ready_count: 4,
      total_count: 5,
      docs: [
        {
          kind: 'product_doc', title: '产品原则', path: 'docs/PRODUCT.md',
          exists: true, readable: true, summary: '拓扑首屏、真实因果与做减法',
          body: '# 产品原则\n\n1. **拓扑首屏与真实因果优先**\n2. 做减法，不做无意义加法\n3. 防注入校验样本：`<img src=x onerror=window.__xss=1>`',
          updated_at: nowISO
        },
        {
          kind: 'design_doc', title: '设计原则', path: 'docs/DESIGN.md',
          exists: true, readable: true, summary: '复用 Persona 原生实体',
          body: '# 设计原则\n\n- 方向主管退出 DAG 节点，升级顶部总控状态条\n- 只画任务间真实因果与状态关系边',
          updated_at: nowISO
        },
        {
          kind: 'security_doc', title: '威胁模型', path: 'docs/SECURITY.md',
          exists: true, readable: true, summary: '守住四条安全红线',
          body: '# 威胁模型\n\n- 权限零新增（保持 14 项）\n- 高危权限卡严禁代批，只在原生界面确认',
          updated_at: nowISO
        },
        {
          kind: 'verify_skill', title: '端到端自验', path: '.claude/skills/verify/SKILL.md',
          exists: true, readable: true, summary: '单测、前端验收与离线打包',
          body: '# 端到端自验步骤\n\n```bash\nGOPROXY=off go test -race -count=1 ./...\n```',
          updated_at: nowISO
        },
        {
          kind: 'north_star', title: '北极星', path: 'docs/NORTH_STAR.md',
          exists: false, readable: false, summary: '',
          updated_at: ''
        }
      ]
    };

    const targets = [
      {id: 'tgt-1', name: '首屏渲染耗时', baseline: '920', current: '380', target: '450', unit: 'ms', status: 'achieved', command: 'node scripts/board_test.cjs', updated_at: nowISO},
      {id: 'tgt-2', name: '总览响应体积', baseline: '32', current: '9.4', target: '16', unit: 'KiB', status: 'on_track', command: 'go test -run TestOverviewBudget ./internal/desk', updated_at: nowISO}
    ];

    const routine_presets = [
      {id: 'verify', title: '端到端自验', kind: 'agent', rule: '0 9 * * 1', task: '运行 verify 自验'},
      {id: 'dead_code', title: '清理死代码', kind: 'agent', rule: '0 9 * * 2', task: '清理死代码'},
      {id: 'flaky_tests', title: '修复不稳定测试', kind: 'agent', rule: '0 9 * * 3', task: '修复不稳定测试'},
      {id: 'optimize', title: '指标性能优化', kind: 'agent', rule: '0 9 * * 4', task: '指标性能优化'},
      {id: 'sync_docs', title: '文档对齐代码', kind: 'agent', rule: '0 9 * * 5', task: '文档对齐代码'},
      {id: 'summary', title: '阶段成果汇总', kind: 'summary', rule: '0 17 * * 5', task: '阶段成果汇总'}
    ];

    const jobs = [
      {id: 'job-1', preset: 'verify', title: '每周端到端自验', rule: '0 9 * * 1', kind: 'agent', task: '运行 verify 自验', alert: '失败,异常', machine: 'devbox', launcher: 'claude-opus', enabled: true, next: '2026-12-28T01:00:00Z'}
    ];

    const runs = [
      {id: 'run-1', job: 'job-1', title: '每周端到端自验', state: '异常', text: '发现 1 个边界用例失败，请检查日志。', machine: 'devbox', session: 'sess-err', alert: '失败', started: nowISO, millis: 42000}
    ];

    const explainerJSON = JSON.stringify({
      kind: 'pipeline',
      summary: '展示项目工作台 0.7.0 因果拓扑与假审批减法主链',
      steps: [
        {
          title: '真实因果拓扑推导',
          goal: '移除主管星型兜底与同目录时间假边，只保留任务间真实依赖与拆解关系',
          files: ['internal/desk/team.go', 'web/privileged/board/dag.js'],
          detail: '方向主管独立至 TeamView.Coordinator；依据 After/PartOf/SplitFrom/Relays/ReviewOf 构图。',
          tradeoff: '独立并行任务清爽并排不强行拉线，信息信噪比显著提高。'
        },
        {
          title: '假审批源头止血',
          goal: '只留真正需要当下拍板的硬事项，过滤噪音提案与已关待办会话',
          files: ['internal/desk/automation.go', 'internal/desk/digest.go'],
          detail: '停掉 next 虚线建议与 check 关键词假审批；高危权限卡硬性只跳原生确认。',
          tradeoff: '不再制造“看起来很忙”的虚假待办计数。'
        },
        {
          title: '安全渲染与离线打包',
          goal: '保证零外链、零不安全 HTML 注入与产物可校验',
          files: ['web/privileged/board/app.js', 'bundle_test.go'],
          detail: '全部正文与 Markdown 使用原生 DOM textContent 构建，并通过 SHA-256 指纹校验封包。',
          tradeoff: '不引入外部前端框架，换取零依赖与极致首屏加载速度。'
        }
      ]
    });

    const records = [
      {
        id: 'exp-1', column: 'explainers', title: '0.7.0 因果拓扑与减法流水线讲解',
        content: explainerJSON, source_type: 'manual', source_ref: 'docs/API-0.7.0.md',
        recorded_at: nowISO, status: 'active', inject_to_agent: false
      },
      {
        id: 'exp-md', column: 'explainers', title: 'Markdown 自动分步示例',
        content: '快速说明安全边界校验。\n\n## 第一步：白名单拦截\n目标：拒绝未授权动作\n文件：`internal/desk/bundle.go`\n说明：核对 37 个允许动作。\n取舍：宁严勿宽。\n\n## 第二步：离线打包验证\n目标：核对封包指纹\n文件：`bundle_test.go`\n说明：校验 SHA-256 与正则黑名单。\n取舍：不触碰运行中的 Hub。',
        source_type: 'manual', source_ref: 'docs/SECURITY.md',
        recorded_at: nowISO, status: 'active', inject_to_agent: false
      },
      {
        id: 'rec-dec-1', column: 'decisions', title: '0.7.0 拓扑默认首屏与假审批减法',
        content: '进入项目直达拓扑画布，主管升级为顶部总控状态条，砍掉 95% 假审批噪音。',
        source_type: 'manual', source_ref: 'docs/PRODUCT.md',
        recorded_at: nowISO, status: 'active', inject_to_agent: true
      }
    ];

    const pending = [
      {project: 'proj-hub', id: 'prop-1', kind: 'draft', title: '确认对外回复草稿', text: '建议在群内同步 0.7.0 离线验收结论', ref: '', node: '', parent: '', source: 'lark', status: 'pending', at: nowISO}
    ];

    // Project leader lives solely in team.coordinator and must never be added to baseAgents.
    const coordinator = {
      key: 'devbox/sess-leader', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-leader',
      title: '工作台方向主管', role: 'coordinator', state: 'working', launcher: 'claude-opus',
      cwd: '/workspace/project-hub', sort_ts: nowSec - 60, recency_tier: 'latest', source: 'leader',
      updated_at: nowISO, interactions: [], anomalies: [], last_reply: '正在推进 0.7.0 并汇总各线程成果。'
    };

    const baseAgents = [
      {
        key: 'devbox/sess-accepted', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-accepted',
        title: '上游实证与契约基线', role: 'worker', state: 'accepted', accepted: true, launcher: 'claude-opus',
        cwd: '/workspace/project-hub', sort_ts: nowSec - 3600, recency_tier: 'latest', source: 'dir',
        updated_at: nowISO, accepted_at: nowISO, accept_note: '已验收通过，37 个白名单动作核验一致',
        todo_badge: {id: 'td-600', title: '上游实证与契约基线', state: '已完成'},
        interactions: [], anomalies: [], last_reply: '全部 Go race 单测通过。'
      },
      {
        key: 'devbox/sess-done', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-done',
        title: '重构安全渲染模块', role: 'worker', state: 'unread', launcher: 'claude-opus',
        cwd: '/workspace/project-hub', sort_ts: nowSec - 180, recency_tier: 'latest', source: 'dir',
        updated_at: nowISO, accepted: false, interactions: [], anomalies: [],
        todo_badge: {id: 'td-601', title: '完成 DOM 安全渲染', state: '进行中', pr_url: 'pr/project-hub/701'},
        last_reply: '已完成全部 Markdown 与讲解器纯 DOM 渲染，无任何不安全注入。'
      },
      {
        key: 'devbox/sess-rev', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-rev',
        title: '独立安全互查复核', role: 'reviewer', state: 'accepted', accepted: true, launcher: 'claude-opus',
        cwd: '/workspace/project-hub', sort_ts: nowSec - 140, recency_tier: 'latest', source: 'launched',
        review_of: 'devbox/sess-done', review_verdict: 'passed', review_summary: 'REVIEW: PASS 零注入风险',
        updated_at: nowISO, interactions: [], anomalies: [], last_reply: 'REVIEW: PASS'
      },
      {
        key: 'todo/td-waiting', planned: true, read_only: true,
        title: '端到端验收与灰度放量', role: 'todo_wait', state: 'waiting_dep',
        sort_ts: nowSec - 90, recency_tier: 'latest', source: 'todo_causal',
        blocked_by: ['完成 DOM 安全渲染'],
        todo_badge: {id: 'td-waiting', title: '端到端验收与灰度放量', state: '已阻塞'},
        updated_at: nowISO, interactions: [], anomalies: []
      },
      {
        key: 'todo/td-unlocked', planned: true, read_only: true,
        title: '灰度观察收口评估', role: 'todo_wait', state: 'planned',
        sort_ts: nowSec - 80, recency_tier: 'latest', source: 'todo_causal',
        blocked_by: [],
        todo_badge: {id: 'td-unlocked', title: '灰度观察收口评估', state: '进行中'},
        updated_at: nowISO, interactions: [], anomalies: []
      },
      {
        key: 'devbox/sess-err', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-err',
        title: '异常重试会话', role: 'worker', state: 'error', launcher: 'claude-opus',
        cwd: '/workspace/project-hub', sort_ts: nowSec - 300, recency_tier: 'latest', source: 'dir',
        updated_at: nowISO, interactions: [],
        anomalies: [{code: 'error_loop', severity: 'critical', message: '连续 3 轮触发构建超时'}],
        last_reply: '构建持续超时，建议停止会话。'
      },
      {
        key: 'devbox/sess-perm', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-perm',
        title: '高危脚本权限确认会话', role: 'worker', state: 'needs_you', launcher: 'claude-opus',
        cwd: '/workspace/project-hub', sort_ts: nowSec - 120, recency_tier: 'latest', source: 'dir',
        updated_at: nowISO, pending_interactions: 2,
        interactions: [
          {id: 'int-perm-1', machine: 'devbox', session: 'sess-perm', kind: 'permission', tool_name: 'Bash', summary: '请求执行生产配置变更命令', questions: [], high_risk: true},
          {id: 'int-q-1', machine: 'devbox', session: 'sess-perm', kind: 'question', summary: '确认打包输出目录是否保持 dist/？', questions: ['输出目录是否保持 dist/？'], high_risk: false}
        ],
        anomalies: [], last_reply: '等待安全确认和路径答复。'
      },
      {
        key: 'devbox/sess-indep', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-indep',
        title: '独立并行性能剖析', role: 'worker', state: 'working', launcher: 'claude-opus',
        cwd: '/workspace/project-hub', sort_ts: nowSec - 100, recency_tier: 'latest', source: 'dir',
        updated_at: nowISO, interactions: [], anomalies: [], last_reply: '独立并行运行中，无上下游因果边。'
      }
    ];

    const historyAgents = [
      {
        key: 'devbox/sess-hist-1', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-hist-1',
        title: '早期历史基线调研', role: 'worker', state: 'offline', accepted: true, launcher: 'claude-opus',
        cwd: '/workspace/project-hub', sort_ts: nowSec - 200000, recency_tier: 'archive', source: 'dir',
        updated_at: '2026-12-20T10:00:00Z', interactions: [], anomalies: [], last_reply: '已完成早期方案调研。'
      },
      {
        key: 'devbox/sess-hist-2', machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-hist-2',
        title: '旧版状态兼容性审计', role: 'worker', state: 'offline', accepted: true, launcher: 'claude-opus',
        cwd: '/workspace/project-hub', sort_ts: nowSec - 180000, recency_tier: 'archive', source: 'dir',
        updated_at: '2026-12-21T10:00:00Z', interactions: [], anomalies: [], last_reply: '核对 v2 兼容无损。'
      }
    ];

    // 0.9.0 two-tier edge model (confirmed strong causal + semantic inferred short labels and rationales, zero leader edges)
    const edges = [
      {id: 'e-hist-origin', from: 'devbox/sess-hist-1', to: 'devbox/sess-accepted', kind: 'derive', strength: 'causal', relation: 'spawns', relation_noun: '方案落地', label: '方案落地', basis: '基于早期方案调研落地契约基线', explicit: false},
      {id: 'e-part', from: 'devbox/sess-accepted', to: 'devbox/sess-done', kind: 'part_of', strength: 'causal', relation: 'spawns', relation_noun: '拆解执行', label: '拆解执行', basis: '由上游实证基线直接拆解执行', explicit: false},
      {id: 'e-dep-unlock', from: 'devbox/sess-accepted', to: 'todo/td-unlocked', kind: 'depends', strength: 'causal', relation: 'blocks', status: 'unlocked', relation_noun: '前置解锁', label: '前置解锁', basis: '前置任务完成后解锁', explicit: false},
      {id: 'e-dep-block', from: 'devbox/sess-done', to: 'todo/td-waiting', kind: 'depends', strength: 'causal', relation: 'blocks', status: 'blocking', relation_noun: '前置阻塞', label: '前置阻塞', basis: '等待 DOM 安全渲染完成', explicit: false},
      {id: 'e-rev', from: 'devbox/sess-done', to: 'devbox/sess-rev', kind: 'review', strength: 'causal', relation: 'review', status: 'passed', relation_noun: '互查复核', label: '互查复核', basis: '独立互查复核已通过', explicit: false},
      {id: 'e-handoff', from: 'devbox/sess-err', to: 'devbox/sess-perm', kind: 'handoff', strength: 'causal', relation: 'rework', relation_noun: '缺陷返工', label: '缺陷返工', basis: '上次执行失败后返工重做', explicit: false},
      {id: 'e-inferred', from: 'devbox/sess-accepted', to: 'devbox/sess-rev', kind: 'derive', strength: 'inferred', relation: 'context', relation_noun: '验证支撑', label: '验证支撑', basis: '为安全互查提供上游契约基线灰度观察验证支撑', explicit: false}
    ];

    const leaderMessages = [
      {role: 'user', kind: 'text', text: '请汇总 0.9.0 体验改造进度', at: nowISO},
      {role: 'assistant', kind: 'text', text: '已完成沙箱安全抽屉、全局演进排版与双层因果视觉。', at: nowISO}
    ];

    const minutesSync = {
      auto_enabled: true,
      last_run_at: nowISO,
      last_auto_at: nowISO,
      last_summary: '会议同步完成：新增/更新 1 场，跳过已同步 3 场，待飞书生成正文 1 场',
      last_synced_count: 1,
      last_skipped: 3,
      last_remaining: 0,
      pending_body_count: 1,
      pending_body: [
        {id: 'meetings/m-wait-1', kind: 'meetings', title: '项目工作台 0.9.0 体验评审会', at: nowISO, status_note: '等飞书生成正文，生成后自动补齐'}
      ]
    };

    const catalog = {
      machines: [
        {
          id: 'devbox', name: 'DevBox-主节点', online: true, os: 'linux', active_sessions: 3,
          default_launcher: 'claude-opus',
          launchers: [{name: 'claude-opus', display_name: 'Claude Opus', agent: 'claude', model: 'claude-opus-5-5'}]
        }
      ],
      launchers: [{name: 'claude-opus', display_name: 'Claude Opus', agent: 'claude', model: 'claude-opus-5-5'}],
      leaders: [{id: 'lead-hub', title: '工作台方向主管', project: 'native-hub', machine_id: 'devbox', session_id: 'sess-leader'}],
      sessions: [
        {machine: 'devbox', machine_name: 'DevBox-主节点', session: 'sess-unpinned', title: '待收录性能排查会话', state: 'idle', launcher: 'claude-opus'}
      ],
      interactions: [],
      degraded: []
    };

    const decisions = {
      high_risk_permissions: [
        {id: 'int-perm-1', kind: 'permission', title: '高危脚本权限确认会话', summary: '请求执行生产配置变更命令', agent: 'devbox/sess-perm', machine: 'devbox', session: 'sess-perm', native_only: true}
      ],
      urgent_blockers: [
        {id: 'int-q-1', kind: 'question', title: '高危脚本权限确认会话', summary: '确认打包输出目录是否保持 dist/？', agent: 'devbox/sess-perm', machine: 'devbox', session: 'sess-perm', native_only: false},
        {id: 'devbox/sess-err', kind: 'error_loop', title: '异常重试会话', summary: '连续 3 轮触发构建超时', agent: 'devbox/sess-err', machine: 'devbox', session: 'sess-err', native_only: false},
        {id: 'td-native-1', kind: 'todo', title: '外部审批门禁待确认', summary: '需在原生待办中确认发布窗口', node: 'td-native-1', native_only: true}
      ],
      ready_to_accept: [
        {id: 'devbox/sess-done', kind: 'unread', title: '重构安全渲染模块', summary: '已完成全部 Markdown 与讲解器纯 DOM 渲染', agent: 'devbox/sess-done'}
      ],
      proposals: [
        {id: 'prop-1', kind: 'draft', title: '确认对外回复草稿', summary: '建议在群内同步 0.7.0 离线验收结论'}
      ]
    };

    const outcomes = [
      {agent: 'devbox/sess-done', title: '重构安全渲染模块', summary: '已完成全部 Markdown 与讲解器纯 DOM 渲染，无任何不安全注入。', todo_badge: baseAgents[1].todo_badge, accepted: false, at: nowISO},
      {agent: 'devbox/sess-accepted', title: '上游实证与契约基线', summary: '已验收通过，37 个白名单动作核验一致', todo_badge: baseAgents[0].todo_badge, accepted: true, at: nowISO}
    ];

    const projects = [
      {
        id: 'proj-hub', name: '项目工作台 0.7.0', status: 'active', pinned: true,
        goal: profiles['proj-hub'].goal, linked_kb_projects: ['native-hub'], autonomous: false, policy: 'yellow',
        machine: 'devbox', leader: 'lead-hub',
        leader_bound: true, leader_title: '工作台方向主管', leader_machine: 'devbox', leader_session: 'sess-leader',
        leader_reached: '完成 0.7.0 后端因果拓扑、假审批减法与纯本地脱敏埋点',
        recent_outcomes: 2, needs_decision: 6, active_agents: 1,
        charter_ready: 4, charter_total: 5, targets_total: 2, targets_achieved: 1,
        routines_enabled: 1, routines_failing: 1,
        total: 0, done: 0, waiting: 0, waits: 0, running: 1, pending: 1,
        agents_total: 8, agents_active: 1, delivered: 2, blocked_minutes: 0, anomalies: 1, queue_open: 0, atc_queued: 0
      },
      {
        id: 'proj-docs', name: '文档与规范同步', status: 'paused', pinned: false,
        goal: '保持仓库文档与实际契约一致', linked_kb_projects: [], autonomous: false, policy: 'yellow',
        leader_bound: false, leader_title: '', leader_machine: '', leader_session: '', leader_reached: '',
        recent_outcomes: 1, needs_decision: 0, active_agents: 0,
        charter_ready: 4, charter_total: 4, targets_total: 1, targets_achieved: 1,
        routines_enabled: 1, routines_failing: 0,
        total: 0, done: 0, waiting: 0, waits: 0, running: 0, pending: 0,
        agents_total: 1, agents_active: 0, delivered: 1, blocked_minutes: 0, anomalies: 0, queue_open: 0, atc_queued: 0
      }
    ];

    const urgent_reviews = [
      {project: 'proj-hub', project_name: '项目工作台 0.7.0', id: 'int-perm-1', kind: 'permission', agent: 'devbox/sess-perm', node: '', title: '高危脚本权限确认会话', text: '请求执行生产配置变更命令', native_only: true}
    ];

    window.calls = [];
    window.queries = [];
    window.copied = [];
    window.__xss = 0;

    let targetSeq = 1;
    let jobSeq = 1;

    window.persona = {
      theme: {dark: isDark},
      clipboard: {
        copy: async text => {
          window.copied.push(String(text || ''));
        }
      },
      data: {
        query: async (name, params = {}) => {
          window.queries.push([name, structuredClone(params)]);
          const ui_prefs = await window.__mockGetPrefs();
          if (name === 'home') {
            return structuredClone({
              recent_outcomes_total: 3,
              needs_decision_total: 6,
              routines_enabled_total: 2,
              routines_failing_total: 1,
              active_team_total: 1,
              projects: projects.map(p => ({...p, leader_direct_path: p.leader_session ? `/persona/${p.leader_session}` : ''})),
              urgent_reviews,
              active: 1, doing: 0, waiting: 0, running: 1, unassigned: 0, pending: 1,
              delivered_total: 3, blocked_wait_minutes: 0, anomaly_total: 1, queue_open_total: 0,
              warning: '', limited: false, ui_prefs, minutes_sync: minutesSync
            });
          }
          if (name === 'leader_conversation') {
            return structuredClone({
              project: {id: params.project || 'proj-hub', name: '项目工作台 0.9.0'},
              leader: {...leader_status, direct_path: '/persona/sess-leader'},
              messages: leaderMessages,
              direct_path: '/persona/sess-leader',
              open_hint: '可在 Persona 左侧边栏打开主管对话，或点击顶栏切换至标准视图直达。',
              fetched_at: nowISO,
              degraded_note: ''
            });
          }
          if (name === 'usage_stats') {
            return await window.__mockUsageStats();
          }
          if (name === 'catalog') return structuredClone(catalog);
          if (name === 'workspace') {
            const pid = params.project || 'proj-hub';
            const withHist = params.include_history === 'true' || params.view_scope === 'all';
            const agents = withHist ? [...baseAgents, ...historyAgents] : [...baseAgents];
            return structuredClone({
              profile: profiles[pid] || profiles['proj-hub'],
              settings, leader_status: {...leader_status, direct_path: '/persona/sess-leader'}, revision: 'rev-090',
              charter, targets, routine_presets,
              digest: {
                outcomes,
                decisions,
                active_threads: [{agent: 'devbox/sess-indep', title: '独立并行性能剖析', updated_at: nowISO}],
                metrics: {
                  recent_outcomes: outcomes.length,
                  needs_decision: decisions.high_risk_permissions.length + decisions.urgent_blockers.length + decisions.ready_to_accept.length + decisions.proposals.length,
                  active_agents: 1, total_agents: baseAgents.length + historyAgents.length,
                  high_risk_permissions: decisions.high_risk_permissions.length,
                  urgent_blockers: decisions.urgent_blockers.length,
                  ready_to_accept: decisions.ready_to_accept.length,
                  proposals: decisions.proposals.length
                }
              },
              team: {
                archived_count: withHist ? 0 : historyAgents.length,
                has_more: !withHist,
                coordinator_key: 'devbox/sess-leader',
                coordinator,
                agents,
                edges,
                metrics: {total_agents: agents.length, active_team_size: 1}
              },
              catalog,
              projects: projects.map(p => ({id: p.id, name: p.name, status: p.status})),
              summary: '当前 0.9.0 后端已验收，前端全局演进拓扑与沙箱交互验证中。',
              summary_at: nowISO,
              limited: false,
              ui_prefs,
              minutes_sync: minutesSync,
              tracks: [], nodes: [], layout: {},
              records, jobs, runs, pending, history: []
            });
          }
          if (name === 'agent_evidence') {
            const all = [...baseAgents, ...historyAgents];
            const ag = all.find(x => x.key === params.agent);
            return structuredClone({
              agent: ag,
              reply: ag?.last_reply || '暂无回复',
              interactions: ag?.interactions || [],
              outgoing: []
            });
          }
          throw new Error('unknown query: ' + name);
        }
      },
      actions: {
        invoke: async (name, a = {}) => {
          window.calls.push([name, structuredClone(a)]);
          if (name === 'track_usage') {
            const evs = JSON.parse(a.events || '[]');
            await window.__mockTrackUsage(evs);
            return {data: {id: String(evs.length)}, toast: ''};
          }
          if (name === 'save_ui_prefs') {
            const patch = {};
            if (a.last_subview) patch.last_subview = a.last_subview;
            if (a.topology_mode) patch.topology_mode = a.topology_mode;
            if ('canvas_filter' in a) patch.canvas_filter = a.canvas_filter;
            if ('canvas_zoom' in a) patch.canvas_zoom = Number(a.canvas_zoom);
            await window.__mockSavePrefs(patch);
            return {data: {id: patch.last_subview || 'ok'}, toast: ''};
          }
          if (name === 'clear_usage_stats') {
            await window.__mockClearUsage();
            return {data: {id: 'cleared'}, toast: '已清空本地使用统计'};
          }
          if (name === 'save_target') {
            if (a.target_id) {
              const idx = targets.findIndex(t => t.id === a.target_id);
              if (idx >= 0) targets[idx] = {...targets[idx], ...a, id: a.target_id, updated_at: nowISO};
              return {data: {id: a.target_id}, toast: '指标已更新'};
            }
            const id = 'tgt-new-' + (targetSeq++);
            targets.push({
              id, name: a.name, baseline: a.baseline || '', current: a.current || '',
              target: a.target, unit: a.unit || '', status: a.status || 'improving',
              command: a.command || '', updated_at: nowISO
            });
            return {data: {id}, toast: '指标已新增'};
          }
          if (name === 'delete_target') {
            const idx = targets.findIndex(t => t.id === a.target_id);
            if (idx >= 0) targets.splice(idx, 1);
            return {data: {id: a.target_id}, toast: '指标已删除'};
          }
          if (name === 'save_charter') {
            profiles['proj-hub'].charter = {...profiles['proj-hub'].charter, north_star: a.north_star ?? profiles['proj-hub'].charter.north_star};
            charter.north_star = profiles['proj-hub'].charter.north_star;
            return {data: {id: 'proj-hub'}, toast: '文档路径已更新'};
          }
          if (name === 'run_verify') {
            return {data: {id: 'devbox/sess-verify-1'}, toast: '已启动端到端自验'};
          }
          if (name === 'save_job') {
            const id = a.job || ('job-new-' + (jobSeq++));
            jobs.push({
              id, preset: a.preset || '', title: a.title || '新维护任务', rule: a.rule || '0 9 * * 1',
              kind: a.kind || 'agent', task: a.task || '', alert: a.alert || '',
              machine: a.machine || '', launcher: a.launcher || '', enabled: true, next: '2026-12-29T01:00:00Z'
            });
            return {data: {id}, toast: '例行任务已保存'};
          }
          if (name === 'resolve_interaction') {
            decisions.urgent_blockers = decisions.urgent_blockers.filter(d => d.id !== a.interaction);
            const ag = baseAgents.find(x => x.key === 'devbox/sess-perm');
            if (ag) ag.interactions = ag.interactions.filter(it => it.id !== a.interaction);
            return {data: {id: a.interaction}, toast: '已提交回复'};
          }
          if (name === 'accept_agent') {
            decisions.ready_to_accept = decisions.ready_to_accept.filter(d => (d.agent || d.id) !== a.agent);
            const o = outcomes.find(x => x.agent === a.agent);
            if (o) o.accepted = true;
            return {data: {id: a.agent}, toast: '已确认收口'};
          }
          if (name === 'halt_agent') {
            decisions.urgent_blockers = decisions.urgent_blockers.filter(d => d.agent !== a.agent);
            return {data: {id: a.agent}, toast: '会话已停止'};
          }
          if (name === 'approve' || name === 'dismiss') {
            decisions.proposals = decisions.proposals.filter(d => d.id !== a.proposal);
            return {data: {id: a.proposal}, toast: '已处理建议'};
          }
          if (name === 'nudge_leader') {
            if (a.prompt) {
              leaderMessages.push({role: 'user', kind: 'text', text: a.prompt, at: nowISO});
              leaderMessages.push({role: 'assistant', kind: 'text', text: '收到指令，已同步推进：' + a.prompt, at: nowISO});
            }
            return {data: {id: 'nudged'}, toast: '已唤醒方向主管'};
          }
          if (name === 'infer_relations') {
            return {data: {id: JSON.stringify({project: a.project, inferred: 0}), result: {project: a.project, inferred: 0}}, toast: ''};
          }
          if (name === 'add_agent_node') {
            const ag = baseAgents.find(x => x.machine === a.machine && x.session === a.session);
            if (ag) ag.parent_key = a.parent_key || '';
            return {data: {id: `${a.machine}/${a.session}`}, toast: '已保存关系'};
          }
          return {data: {id: 'ok'}, toast: '已处理'};
        }
      }
    };
  }, {isDark: darkMode});

  page.setDefaultTimeout(7000);
  await page.goto('http://board.invalid/index.html');
  return {page, errors, backendState};
}

function assertAllowedActions(calls) {
  for (const [name] of calls) {
    assert.equal(REMOVED_ACTIONS.has(name), false, `禁止调用已移除旧动作：${name}`);
    assert.equal(ALLOWED_ACTIONS.has(name), true, `调用了白名单外的动作：${name}`);
  }
}

async function assertNoOverflow(page, label) {
  const res = await page.evaluate(() => ({
    scrollWidth: document.documentElement.scrollWidth,
    clientWidth: document.documentElement.clientWidth,
    hasRawNull: /\b(null|undefined)\b/.test(document.getElementById('app')?.innerText || ''),
    hasLockEmoji: (document.getElementById('app')?.innerText || '').includes('🔒')
  }));
  assert.ok(res.scrollWidth <= res.clientWidth, `${label} 出现横向溢出：scrollWidth=${res.scrollWidth} > clientWidth=${res.clientWidth}`);
  assert.equal(res.hasRawNull, false, `${label} 页面正文不应出现原始 null/undefined 文本`);
  assert.equal(res.hasLockEmoji, false, `${label} 不应渲染裸 🔒 字符，应使用原生 SVG 锁图标`);
}

async function assertLockSvg(page, scopeSelector, expectedText, label) {
  const res = await page.evaluate(({sel, txt}) => {
    const scope = document.querySelector(sel);
    if (!scope) return {foundScope: false};
    const pills = [...scope.querySelectorAll('.lock-pill')];
    const matched = pills.find(p => (p.textContent || '').includes(txt));
    if (!matched) return {foundScope: true, foundPill: false, pillTexts: pills.map(p => p.textContent)};
    const svgEl = matched.querySelector('svg.lock-icon');
    return {
      foundScope: true,
      foundPill: true,
      hasSvg: !!svgEl,
      width: svgEl?.getAttribute('width') || '',
      height: svgEl?.getAttribute('height') || '',
      shapes: svgEl ? svgEl.querySelectorAll('rect, path').length : 0,
      hasEmoji: (matched.textContent || '').includes('🔒')
    };
  }, {sel: scopeSelector, txt: expectedText});
  assert.equal(res.foundScope, true, `${label} 未找到容器 ${scopeSelector}`);
  assert.equal(res.foundPill, true, `${label} 未找到包含「${expectedText}」的锁图标徽章`);
  assert.equal(res.hasSvg, true, `${label} 锁图标徽章必须使用原生 SVG（svg.lock-icon）`);
  assert.equal(res.width, '12', `${label} SVG 锁图标宽度应为 12`);
  assert.equal(res.height, '12', `${label} SVG 锁图标高度应为 12`);
  assert.ok(res.shapes >= 2, `${label} SVG 锁图标应包含锁身与锁梁几何图形`);
  assert.equal(res.hasEmoji, false, `${label} 锁图标徽章不应包含裸 🔒 字符`);
}

async function assertTopbarGeometry(page, label) {
  const info = await page.evaluate(() => {
    const vw = window.innerWidth;
    const topbar = document.querySelector('.topbar');
    const tbRect = topbar.getBoundingClientRect();
    const controls = [...topbar.querySelectorAll('button, select')].map(el => {
      const r = el.getBoundingClientRect();
      return {
        cls: el.className,
        view: el.dataset.view || '',
        text: (el.textContent || '').trim().slice(0, 24),
        left: r.left,
        right: r.right,
        width: r.width,
        height: r.height
      };
    });
    const navTabs = [...topbar.querySelectorAll('.nav-tabs button')].map(el => {
      const r = el.getBoundingClientRect();
      return {
        view: el.dataset.view || '',
        text: (el.textContent || '').trim(),
        left: r.left,
        right: r.right,
        width: r.width,
        height: r.height
      };
    });
    const cmdk = topbar.querySelector('.cmdk-trigger');
    const cmdkRect = cmdk ? cmdk.getBoundingClientRect() : null;
    const rightIcons = [...topbar.querySelectorAll('.topbar-right .btn.icon-only')].map(el => {
      const r = el.getBoundingClientRect();
      return {title: el.title, width: r.width, height: r.height, left: r.left, right: r.right};
    });
    const hasTopbarUsageBtn = !!topbar.querySelector('[data-action="usage-stats"], [title="使用统计"]');
    const inspector = document.querySelector('.inspector');
    const inspRect = inspector ? inspector.getBoundingClientRect() : null;
    const inspPos = inspector ? getComputedStyle(inspector).position : '';
    const decisions = document.querySelector('.overview-decisions');
    const decPos = decisions ? getComputedStyle(decisions).position : '';
    const decTop = decisions ? parseFloat(getComputedStyle(decisions).top) : NaN;
    return {
      vw,
      tbRect: {top: tbRect.top, bottom: tbRect.bottom, height: tbRect.height},
      controls,
      navTabs,
      cmdkRect: cmdkRect ? {width: cmdkRect.width, height: cmdkRect.height, left: cmdkRect.left, right: cmdkRect.right} : null,
      rightIcons,
      hasTopbarUsageBtn,
      inspRect: inspRect ? {top: inspRect.top, width: inspRect.width} : null,
      inspPos,
      decPos,
      decTop
    };
  });

  // Keep top bar minimal: preserve 5 primary tabs with topology first, and do not add a Usage Stats button to the top bar.
  assert.equal(info.navTabs.length, 5, `${label} 顶栏应严格保持 5 个导航标签`);
  assert.deepEqual(info.navTabs.map(t => t.view), ['topology', 'overview', 'charter', 'routines', 'knowledge'], `${label} 一级导航顺序应以拓扑画布居首`);
  assert.equal(info.hasTopbarUsageBtn, false, `${label} 顶栏不应新增「使用统计」按钮（应收拢于 ⌘K 与项目设置）`);
  for (const c of info.controls) {
    assert.ok(c.left >= -0.5 && c.right <= info.vw + 0.5, `${label} 顶栏控件超出视口：${c.cls} "${c.text}" left=${c.left} right=${c.right} vw=${info.vw}`);
  }
  for (const t of info.navTabs) {
    assert.ok(t.left >= -0.5 && t.right <= info.vw + 0.5, `${label} 导航标签超出视口：${t.view} "${t.text}" left=${t.left} right=${t.right} vw=${info.vw}`);
    assert.ok(t.height <= 36, `${label} 导航标签高度异常：${t.view} height=${t.height}`);
  }
  assert.ok(info.cmdkRect && info.cmdkRect.height <= 36, `${label} .cmdk-trigger 高度超标（文字折行）：height=${info.cmdkRect?.height}`);
  assert.equal(info.rightIcons.length, 3, `${label} 顶栏右侧应克制保持 3 个图标按钮（设置/主题/刷新）`);
  for (const ic of info.rightIcons) {
    assert.ok(ic.width >= 28, `${label} 顶栏右侧图标按钮被压扁：${ic.title} width=${ic.width}`);
  }
  if (info.inspRect && info.inspPos === 'sticky') {
    assert.ok(info.inspRect.top >= info.tbRect.bottom - 1, `${label} 右侧检查器吸顶偏移遮挡顶栏：inspTop=${info.inspRect.top} < topbarBottom=${info.tbRect.bottom}`);
  }
  if (info.decPos === 'sticky' && Number.isFinite(info.decTop)) {
    assert.ok(info.decTop >= info.tbRect.height, `${label} 拍板区吸顶偏移不足：decTop=${info.decTop} < topbarHeight=${info.tbRect.height}`);
  }
  return info;
}

async function assertMinimapHealthy(page, label) {
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  const mm = await page.evaluate(() => {
    const box = document.querySelector('.canvas-minimap');
    if (!box) return {exists: false};
    const cs = getComputedStyle(box);
    const r = box.getBoundingClientRect();
    const visible = !box.hidden && cs.display !== 'none' && cs.visibility !== 'hidden' && r.width > 0 && r.height > 0;
    const miniNodes = box.querySelectorAll('.minimap-svg .mini-node').length;
    const host = document.querySelector('.canvas-viewport');
    return {exists: true, hidden: box.hidden, display: cs.display, visible, miniNodes, hostWidth: host?.clientWidth || 0};
  });
  assert.equal(mm.exists, true, `${label} 画布缺少 .canvas-minimap 容器`);
  if (mm.visible) {
    assert.ok(mm.miniNodes > 0, `${label} .canvas-minimap 可见但 SVG 无 .mini-node（空白灰框），hostWidth=${mm.hostWidth}`);
  }
  return mm;
}

async function runDesktop(browser, shotsDir) {
  const {page, errors, backendState} = await setupPage(browser, 1440, 900, true);

  // 1. Home page: v0.9.0, 4 KPI cards, no bare native scheme links, and clicking Leader Chat opens the embedded leader chat drawer without errors
  await page.waitForSelector('.project-card');
  const homeInfo = await page.evaluate(() => {
    const kpis = [...document.querySelectorAll('.kpi-card')].map(el => el.textContent);
    const leaderBtn = document.querySelector('.leader-direct-btn');
    const leaderTag = leaderBtn?.tagName || '';
    const rawPersonaLinks = document.querySelectorAll('a[href^="persona:"]').length;
    const urgentText = document.querySelector('.urgent-strip')?.textContent || '';
    const title = document.querySelector('.brand-lockup')?.textContent || '';
    const hasHomeUsageBtn = !!document.querySelector('.home-header [title="使用统计"]');
    const hasTopoBtn = !!document.querySelector('.project-card [data-open-topology]');
    return {kpiCount: kpis.length, kpis, leaderTag, rawPersonaLinks, urgentText, title, hasHomeUsageBtn, hasTopoBtn};
  });
  assert.equal(homeInfo.kpiCount, 4, '首页应展示 4 张 KPI 卡');
  assert.ok(homeInfo.title.includes('项目工作台') && homeInfo.title.includes('v0.9.0'), '首页标题应为 项目工作台 v0.9.0');
  assert.equal(homeInfo.hasHomeUsageBtn, false, '首页头部不应新增「使用统计」按钮');
  assert.equal(homeInfo.hasTopoBtn, true, '首页项目卡应支持直达拓扑首屏');
  assert.ok(homeInfo.kpis[3].includes('失败 1'), '例行维护 KPI 应高亮失败数');
  assert.equal(homeInfo.leaderTag, 'BUTTON', '项目卡片「进入主管对话」必须为沙箱安全按钮而非裸 <a> 跳转');
  assert.equal(homeInfo.rawPersonaLinks, 0, '首页绝不可存在裸 persona:// 导航链接');
  assert.ok(homeInfo.urgentText.includes('仅原生确认'), '跨项目 native_only 拍板项应标明「仅原生确认」');
  await assertLockSvg(page, '.urgent-strip', '仅原生确认', '1440px 首页跨项目拍板');
  await assertNoOverflow(page, '1440px 首页(深色)');
  if (shotsDir) await page.screenshot({animations: 'disabled', path: path.join(shotsDir, '070_home_dark.png')});

  // 1.5 Verify clicking Leader Chat opens the embedded leader chat drawer, supporting message viewing, direct-path copying, and sending messages with zero navigation crashes
  await page.locator('.leader-direct-btn').click();
  await page.waitForSelector('.leader-chat-drawer .chat-bubble');
  const drawerInfo = await page.evaluate(() => ({
    text: document.querySelector('.leader-chat-drawer')?.textContent || '',
    bubbles: document.querySelectorAll('.leader-chat-drawer .chat-bubble').length,
    rawPersonaLinks: document.querySelectorAll('a[href^="persona:"]').length
  }));
  assert.ok(drawerInfo.text.includes('/persona/sess-leader') && drawerInfo.text.includes('已完成沙箱安全抽屉'), '主管对话抽屉应展示直达路径与最近对话消息');
  assert.equal(drawerInfo.bubbles, 2, '主管对话抽屉应展示 2 条多轮消息');
  assert.equal(drawerInfo.rawPersonaLinks, 0, '主管对话抽屉内绝不可存在裸 persona:// 导航链接');
  await page.locator('.leader-chat-drawer').getByRole('button', {name: '复制对话直达地址'}).click();
  const copiedList = await page.evaluate(() => window.copied);
  assert.equal(copiedList[copiedList.length - 1], '/persona/sess-leader', '复制按钮应通过 clipboard.copy 复制 /persona/<id>');
  await page.locator('.leader-chat-drawer textarea.leader-chat-input').fill('请核对 0.9.0 发布包');
  await page.locator('.leader-chat-drawer .leader-drawer-composer button', {hasText: '发送'}).click();
  await page.locator('.leader-chat-drawer .chat-bubble', {hasText: '收到指令，已同步推进：请核对 0.9.0 发布包'}).waitFor();
  await page.locator('.leader-chat-drawer').getByRole('button', {name: '关闭抽屉'}).click();

  // 2. Clicking a project card lands directly on the default view: global evolution topology canvas (no Latest/Recent/History 3-bucket strips)
  await page.locator('.project-card[data-project-id="proj-hub"]').click();
  await page.waitForSelector('.agent-card');
  await page.waitForSelector('.leader-control-bar');
  await page.mouse.move(10, 10);
  await page.waitForTimeout(80);
  const topoCheck = await page.evaluate(() => {
    const activeTab = document.querySelector('.nav-tabs button.on')?.dataset.view || '';
    const leaderBar = document.querySelector('.leader-control-bar')?.textContent || '';
    const decisionsShortcut = document.querySelector('.leader-control-bar [data-shortcut="decisions"]')?.textContent || '';
    const coordCards = document.querySelectorAll('.agent-card[data-role="coordinator"], .agent-card[data-node-id="devbox/sess-leader"]').length;
    const rawPersonaLinks = document.querySelectorAll('a[href^="persona:"]').length;
    const legacyTierBands = document.querySelectorAll('.timeline-band.tier-archive, .timeline-band.tier-recent, .timeline-band.tier-latest').length;
    const allEdges = [...document.querySelectorAll('.edge-item')].map(el => ({
      id: el.dataset.edge,
      kind: el.dataset.edgeKind,
      strength: el.dataset.edgeStrength,
      status: el.dataset.edgeStatus,
      dash: el.querySelector('.edge-stroke')?.getAttribute('stroke-dasharray') || '',
      from: el.dataset.from,
      to: el.dataset.to
    }));
    const coordEdges = allEdges.filter(e => e.from === 'devbox/sess-leader' || e.to === 'devbox/sess-leader');
    const todoWaitCards = document.querySelectorAll('.agent-card.todo-wait-card').length;
    const legendVisible = !!document.querySelector('.canvas-legend');
    const inferredToggleVisible = !!document.querySelector('[data-toggle-inferred]');
    return {activeTab, leaderBar, decisionsShortcut, coordCards, rawPersonaLinks, legacyTierBands, allEdges, coordEdges, todoWaitCards, legendVisible, inferredToggleVisible};
  });
  assert.equal(topoCheck.activeTab, 'topology', '首次进入项目必须直接落在「拓扑画布」首屏');
  assert.equal(topoCheck.rawPersonaLinks, 0, '拓扑画布页绝不可存在裸 persona:// 链接');
  assert.equal(topoCheck.legacyTierBands, 0, '0.9.0 必须彻底移除最新/近期/历史三段竖带分桶');
  assert.ok(topoCheck.leaderBar.includes('工作台方向主管') && topoCheck.leaderBar.includes('方向主管'), '拓扑顶部应展示方向主管项目总控状态条');
  assert.ok(topoCheck.decisionsShortcut.includes('等你拍板 6'), '项目总控条应给出醒目「等你拍板 N」快捷入口');
  assert.equal(topoCheck.coordCards, 0, '方向主管绝不可作为卡片混入 DAG 画布');
  assert.equal(topoCheck.coordEdges.length, 0, 'DAG 画布中绝不可存在任何主管连线');
  assert.equal(topoCheck.todoWaitCards, 2, '应自动渲染 2 个带因果关系的只读待启动待办节点');
  assert.equal(topoCheck.legendVisible, true, '桌面端画布左下角应展示语义图例');
  assert.equal(topoCheck.inferredToggleVisible, true, '画布顶部应提供「显示推断关联」一键开关');
  const causalEdges = topoCheck.allEdges.filter(e => e.strength === 'causal');
  const inferredEdges = topoCheck.allEdges.filter(e => e.strength === 'inferred');
  assert.ok(causalEdges.length >= 5 && causalEdges.every(e => e.dash === 'none'), '强因果边必须渲染为实线');
  assert.ok(inferredEdges.length === 1 && inferredEdges[0].dash === '5 4', '语义推断边必须渲染为细虚线');
  const edgeKinds = new Set(topoCheck.allEdges.map(e => `${e.kind}:${e.status || ''}`));
  for (const want of ['depends:blocking', 'depends:unlocked', 'part_of:', 'handoff:', 'review:passed']) {
    assert.ok(edgeKinds.has(want), `画布缺少预期因果边 ${want}，实际：${[...edgeKinds].join(',')}`);
  }
  await assertTopbarGeometry(page, '1440px 拓扑默认首屏');
  await assertMinimapHealthy(page, '1440px 拓扑默认首屏');
  await assertNoOverflow(page, '1440px 拓扑默认首屏(深色)');
  if (shotsDir) await page.screenshot({animations: 'disabled', path: path.join(shotsDir, '070_desktop_dark_topology.png')});

  // 2.2 Click an edge label pill and verify the edge detail popover opens (tier + short label + one-line rationale)
  await page.locator('.edge-tag[data-edge-id="e-inferred"]').click();
  await page.waitForSelector('.edge-popover:not([hidden])');
  const popText = await page.locator('.edge-popover').textContent();
  assert.ok(popText.includes('语义推断') && popText.includes('验证支撑') && popText.includes('灰度观察'), `连线详情浮卡应展示强弱+短名词+依据，实际：${popText}`);

  // 2.3 Test top toggle for inferred links: disabling shows only the strong causal backbone, re-enabling restores inferred edges
  await page.locator('[data-toggle-inferred]').click();
  await page.waitForTimeout(60);
  assert.equal(await page.locator('.edge-item[data-edge-strength="inferred"]').count(), 0, '关闭「显示推断关联」后应只展示强因果主干');
  await page.locator('[data-toggle-inferred]').click();
  await page.waitForTimeout(60);
  assert.equal(await page.locator('.edge-item[data-edge-strength="inferred"]').count(), 1, '再次开启「显示推断关联」应恢复显示虚线推断边');

  // 2.4 Click Auto-Layout: loads all project nodes in global evolution mode without history buckets, with every predecessor strictly left of its successors
  await page.locator('[data-action="organize-evolution"]').click();
  await page.locator('.agent-card', {hasText: '早期历史基线调研'}).waitFor();
  await page.waitForTimeout(100);
  const orgCheck = await page.evaluate(() => {
    const cards = new Map([...document.querySelectorAll('.agent-card')].map(el => [
      el.dataset.nodeId,
      {x: parseFloat(el.style.left || '0'), y: parseFloat(el.style.top || '0')}
    ]));
    const backwardEdges = [...document.querySelectorAll('.edge-item')].filter(el => {
      const a = cards.get(el.dataset.from);
      const b = cards.get(el.dataset.to);
      return a && b && a.x >= b.x;
    }).map(el => `${el.dataset.from}->${el.dataset.to}`);
    const legacyBands = document.querySelectorAll('.timeline-band.tier-archive, .timeline-band.tier-recent, .timeline-band.tier-latest').length;
    const hadScopeAll = window.queries.some(([name, p]) => name === 'workspace' && p.view_scope === 'all');
    return {totalCards: cards.size, backwardEdges, legacyBands, hadScopeAll};
  });
  assert.equal(orgCheck.totalCards, 10, '整理排版后应加载并排布完整项目全部 10 个节点');
  assert.equal(orgCheck.legacyBands, 0, '整理排版后绝不可出现历史/近期/当前三段分桶');
  assert.equal(orgCheck.hadScopeAll, true, '整理排版应请求 view_scope=all 加载全量节点');
  assert.deepEqual(orgCheck.backwardEdges, [], '全局演进排版所有前驱必须严格在后继左侧');

  // Verify default topology landing view under light theme
  await page.getByRole('button', {name: '切换深浅主题'}).click();
  assert.equal(await page.evaluate(() => document.documentElement.dataset.scheme), 'light');
  await assertNoOverflow(page, '1440px 拓扑默认首屏(浅色)');
  if (shotsDir) await page.screenshot({animations: 'disabled', path: path.join(shotsDir, '070_desktop_light_topology.png')});
  await page.getByRole('button', {name: '切换深浅主题'}).click();

  // Verify hovering a node highlights the full upstream/downstream causal chain and dims unrelated standalone nodes
  await page.locator('.agent-card[data-node-id="devbox/sess-done"]').hover();
  const hoverState = await page.evaluate(() => ({
    doneHi: document.querySelector('.agent-card[data-node-id="devbox/sess-done"]')?.classList.contains('chain-hi'),
    waitingHi: document.querySelector('.agent-card[data-node-id="todo/td-waiting"]')?.classList.contains('chain-hi'),
    indepMuted: document.querySelector('.agent-card[data-node-id="devbox/sess-indep"]')?.classList.contains('muted')
  }));
  assert.equal(hoverState.doneHi, true, '悬停节点应高亮自身');
  assert.equal(hoverState.waitingHi, true, '悬停节点应高亮下游因果待办节点');
  assert.equal(hoverState.indepMuted, true, '悬停节点时应淡化无关并行节点');

  // Click a read-only pending todo node: opens the read-only inspector without calling agent_evidence
  const evCallsBefore = await page.evaluate(() => window.queries.filter(([n]) => n === 'agent_evidence').length);
  await page.locator('.agent-card[data-node-id="todo/td-waiting"] .node-title').click();
  await page.waitForSelector('.inspector');
  const waitInspText = await page.locator('.inspector').textContent();
  assert.ok(waitInspText.includes('只读待办节点') && waitInspText.includes('完成 DOM 安全渲染'), '只读待办检查器应展示等待前置说明');
  const evCallsAfter = await page.evaluate(() => window.queries.filter(([n]) => n === 'agent_evidence').length);
  assert.equal(evCallsAfter, evCallsBefore, '点击只读待办节点不应调用 agent_evidence');
  await page.getByRole('button', {name: '关闭详情'}).click();

  // Drag a node (verify local view state only and save_layout is never called)
  const cardBox = await page.locator('.agent-card[data-node-id="devbox/sess-done"]').boundingBox();
  await page.mouse.move(cardBox.x + 40, cardBox.y + 30);
  await page.mouse.down();
  await page.mouse.move(cardBox.x + 110, cardBox.y + 65, {steps: 6});
  await page.mouse.up();

  // Verify lightweight canvas/list toggle inside topology (all 10 nodes present after auto-layout)
  await page.locator('button[data-topology-mode="list"]').click();
  await page.waitForSelector('.session-row');
  assert.equal(await page.locator('.session-row').count(), 10, '列表模式应展示全部 10 个任务节点（不含主管）');
  const hadHistoryQuery = await page.evaluate(() =>
    window.queries.some(([name, p]) => name === 'workspace' && p.include_history === 'true')
  );
  assert.equal(hadHistoryQuery, true, '全局演进加载必须调用 workspace({include_history: "true"})');
  await page.locator('button[data-topology-mode="canvas"]').click();
  await page.waitForSelector('.agent-card');

  // Click a session node to open the inspector; verify high-risk permission cards have zero approve buttons, no bare native scheme links, an SVG lock icon, and healthy thumbnails
  await page.locator('.agent-card[data-node-id="devbox/sess-perm"] .node-title').click();
  await page.waitForSelector('.inspector');
  const inspPerm = await page.evaluate(() => {
    const high = document.querySelector('.inspector .inter-card.high-risk');
    const approveBtn = high ? [...high.querySelectorAll('button')].some(b => /批准|同意|允许/.test(b.textContent || '')) : false;
    return {
      exists: !!high,
      approveBtn,
      rawPersonaLinks: document.querySelectorAll('a[href^="persona:"]').length,
      confirmPath: high?.querySelector('[data-native-confirm]')?.dataset.nativePath || ''
    };
  });
  assert.equal(inspPerm.exists, true, '检查器应展示高危权限卡');
  assert.equal(inspPerm.approveBtn, false, '检查器内高危权限卡严禁渲染批准/同意按钮');
  assert.equal(inspPerm.rawPersonaLinks, 0, '检查器内绝不可存在裸 persona:// 导航链接');
  assert.equal(inspPerm.confirmPath, '/sessions/devbox/sess-perm');
  await assertLockSvg(page, '.inspector .inter-card.high-risk', '安全权限确认', '1440px 检查器高危权限卡');
  const mm1440 = await assertMinimapHealthy(page, '1440px 拓扑画布展开检查器');
  assert.equal(mm1440.visible, true, '1440px 展开检查器时拓扑缩略图应可见且有节点');

  // Adding an upstream link calls add_agent_node only
  await page.getByRole('button', {name: '补标上游关系'}).click();
  await page.locator('dialog#sheet select[name="parent_key"]').selectOption('devbox/sess-accepted');
  await page.locator('dialog#sheet button[type="submit"]').click();
  await page.getByRole('button', {name: '关闭详情'}).click();

  // 3. Click the summary bar pending-decisions badge (6) to jump straight to Overview & Decisions
  await page.locator('.leader-control-bar [data-shortcut="decisions"]').click();
  await page.waitForSelector('.overview-grid');
  assert.equal(await page.evaluate(() => document.querySelector('.nav-tabs button.on')?.dataset.view), 'overview');
  await assertNoOverflow(page, '1440px 概览与拍板');
  if (shotsDir) await page.screenshot({animations: 'disabled', path: path.join(shotsDir, '070_desktop_overview.png')});

  const decCheck = await page.evaluate(() => {
    const highCards = [...document.querySelectorAll('.decision-card[data-group="high_risk_permissions"]')];
    const highApproveButtons = highCards.flatMap(c => [...c.querySelectorAll('button')]).filter(b => /批准|同意|允许/.test(b.textContent || ''));
    const highInputs = highCards.flatMap(c => [...c.querySelectorAll('input')]);
    const highConfirmBtns = highCards.flatMap(c => [...c.querySelectorAll('[data-native-confirm]')]);
    const rawPersonaLinks = document.querySelectorAll('a[href^="persona:"]').length;
    const groups = ['high_risk_permissions', 'urgent_blockers', 'ready_to_accept', 'proposals']
      .map(g => document.querySelectorAll(`.decision-card[data-group="${g}"]`).length);
    return {
      highCardCount: highCards.length,
      highApproveButtonCount: highApproveButtons.length,
      highInputCount: highInputs.length,
      highConfirmCount: highConfirmBtns.length,
      rawPersonaLinks,
      groups
    };
  });
  assert.equal(decCheck.highCardCount, 1);
  assert.equal(decCheck.highApproveButtonCount, 0, '高危权限卡严禁渲染任何批准按钮');
  assert.equal(decCheck.highInputCount, 0);
  assert.equal(decCheck.highConfirmCount, 1);
  assert.equal(decCheck.rawPersonaLinks, 0, '概览与拍板页绝不可存在裸 persona:// 导航链接');
  assert.deepEqual(decCheck.groups, [1, 3, 1, 1]);
  await assertLockSvg(page, '.decision-card[data-group="high_risk_permissions"]', '仅原生确认', '1440px 高危权限确认卡');
  await assertLockSvg(page, '.decision-card[data-group="urgent_blockers"].high-risk', '原生处理', '1440px 阻塞区原生处理卡');

  // Trigger Q&A response, accept/close, confirm draft, halt errored session, and target CRUD
  await page.locator('.decision-card[data-group="urgent_blockers"] input').fill('保持 dist/ 目录');
  await page.locator('.decision-card[data-group="urgent_blockers"] button', {hasText: '提交回复'}).click();
  await page.locator('.decision-card[data-group="ready_to_accept"] button', {hasText: '确认收口'}).click();
  await page.locator('.decision-card[data-group="proposals"] button', {hasText: '确认草稿'}).click();
  await page.locator('.decision-card[data-group="urgent_blockers"] button', {hasText: '停止会话'}).click();

  await page.getByRole('button', {name: '新增目标'}).click();
  await page.locator('dialog#sheet input[name="name"]').fill('打包体积');
  await page.locator('dialog#sheet input[name="baseline"]').fill('220');
  await page.locator('dialog#sheet input[name="current"]').fill('180');
  await page.locator('dialog#sheet input[name="target"]').fill('150');
  await page.locator('dialog#sheet input[name="unit"]').fill('KiB');
  await page.locator('dialog#sheet button[type="submit"]').click();
  await page.getByText('打包体积').waitFor();
  await page.locator('.target-item', {hasText: '打包体积'}).getByRole('button', {name: '删除'}).click();
  assert.equal(await page.locator('.target-item', {hasText: '打包体积'}).count(), 0);

  // 4. Number shortcut 3 -> Charter & Verification, and verify switching projects does not force-reset to overview
  await page.keyboard.press('3');
  await page.waitForSelector('.charter-reader');
  assert.equal(await page.evaluate(() => document.querySelector('.nav-tabs button.on')?.dataset.view), 'charter', '数字键 3 应切换到原则与自验');
  const xssFlag = await page.evaluate(() => window.__xss);
  assert.equal(xssFlag, 0, '不可信 Markdown 内容绝不可执行脚本');
  await page.getByRole('button', {name: '执行端到端自验'}).click();
  await page.getByRole('button', {name: '编辑文档路径'}).click();
  await page.locator('dialog#sheet input[name="north_star"]').fill('docs/STAR.md');
  await page.locator('dialog#sheet button[type="submit"]').click();
  await page.waitForTimeout(350);

  // Switch to another project and verify it stays on the charter view (no longer force-resetting to overview/list)
  await page.locator('.project-switcher').selectOption('proj-docs');
  await page.waitForSelector('.charter-reader');
  assert.equal(await page.evaluate(() => document.querySelector('.nav-tabs button.on')?.dataset.view), 'charter', '切换项目不应重置用户最后选择的视图');
  // Switch back to proj-hub
  await page.locator('.project-switcher').selectOption('proj-hub');
  await page.waitForSelector('.charter-reader');

  // 5. Number shortcuts: 4 -> Routines, 5 -> Knowledge & Explainers
  await page.keyboard.press('4');
  await page.waitForSelector('.preset-card');
  assert.equal(await page.locator('.preset-card').count(), 6);
  await page.locator('.preset-card[data-preset-id="dead_code"]').click();
  await page.locator('dialog#sheet button[type="submit"]').click();

  await page.keyboard.press('5');
  await page.waitForSelector('.minutes-sync-card');
  const minText = await page.locator('.minutes-sync-card').textContent();
  assert.ok(minText.includes('飞书妙记自动同步') && minText.includes('自动同步运行中') && minText.includes('等飞书生成正文，生成后自动补齐'), `沉淀与讲解应展示妙记自动同步与待补正文提示，实际：${minText}`);
  await page.waitForSelector('.explainer-card[data-explainer-id="exp-1"]');
  const exp1 = page.locator('.explainer-card[data-explainer-id="exp-1"]');
  await exp1.getByRole('button', {name: '下一步'}).click();
  assert.ok((await exp1.locator('.step-counter').textContent()).includes('2 / 3'));

  // 6. Switch back to 1 (topology canvas), open Cmd+K -> Local Usage Statistics modal, and verify telemetry capture, stats rendering, 7/30-day switch, and clear
  await page.keyboard.press('1');
  await page.waitForSelector('.agent-card');
  await page.locator('.cmdk-trigger').click();
  await page.waitForSelector('dialog#cmdk[open]');
  await page.locator('.cmdk-input').fill('使用统计');
  await page.locator('.cmdk-item', {hasText: '查看本地使用统计'}).click();
  await page.waitForSelector('dialog#sheet[data-modal="usage-stats"]');
  await page.locator('dialog#sheet .usage-kpi').first().waitFor();
  const statsText = await page.locator('dialog#sheet').textContent();
  assert.ok(statsText.includes('本地功能使用统计') && statsText.includes('拓扑画布') && statsText.includes('冷门功能'), '使用统计弹窗应展示视图停留与冷门功能');
  if (shotsDir) await page.screenshot({animations: 'disabled', path: path.join(shotsDir, '070_desktop_usage_stats.png')});
  await page.locator('dialog#sheet button[data-usage-range="30d"]').click();
  await page.locator('dialog#sheet button[data-action="clear-usage-stats"]').click();
  await page.waitForTimeout(150);
  assert.equal(backendState.usageEvents.length, 0, '点击清空本地统计应清空后端统计数据');
  await page.locator('dialog#sheet .modal-head button[aria-label="关闭"]').click();

  // Verify the Project Settings modal also includes a subtle Local Usage Statistics entry and update_project always passes revision
  await page.getByRole('button', {name: '项目设置'}).click();
  await page.locator('dialog#sheet button', {hasText: '本地使用统计'}).waitFor();
  await page.locator('dialog#sheet input[name="name"]').fill('项目工作台 0.7.0');
  await page.locator('dialog#sheet button[type="submit"]').click();

  // 7. Verify cross-reload persistence (backend usage.json ui_prefs, zero browser storage)
  await page.locator('.nav-tabs button[data-view="routines"]').click();
  await page.waitForSelector('.preset-card');
  await page.waitForTimeout(380);
  await page.reload();
  await page.waitForSelector('.project-card');
  await page.locator('.project-card[data-project-id="proj-hub"]').click();
  await page.waitForSelector('.preset-card');
  assert.equal(await page.evaluate(() => document.querySelector('.nav-tabs button.on')?.dataset.view), 'routines', '刷新后应从后端 ui_prefs 恢复用户上次停留视图');
  // Clicking the Topology button on a home project card should open the topology landing view directly
  await page.getByRole('button', {name: '返回项目列表'}).click();
  await page.waitForSelector('.project-card');
  await page.locator('.project-card[data-project-id="proj-hub"] [data-open-topology]').click();
  await page.waitForSelector('.agent-card');
  assert.equal(await page.evaluate(() => document.querySelector('.nav-tabs button.on')?.dataset.view), 'topology', '首页项目卡「拓扑」入口应直达拓扑首屏');
  await page.waitForTimeout(350);

  const calls = await page.evaluate(() => window.calls);
  assertAllowedActions(calls);
  assert.ok(backendState.uiPrefs.last_subview === 'topology', 'ui_prefs 应持久化到后端');
  assert.deepEqual(errors, [], '1440px 桌面端存在报错或外链请求');
  await page.close();
  console.log('✓ 1440px 桌面（深浅主题 + 拓扑首屏 + 因果连线 + 视图记忆 + 本地埋点与使用统计）验收通过');
}

async function runEmbeddedDesktop(browser, width, height, shotsDir) {
  const {page, errors} = await setupPage(browser, width, height, true);
  const tag = `${width}px 嵌入式桌面`;

  await page.waitForSelector('.project-card');
  await assertNoOverflow(page, `${tag} 首页`);
  await assertLockSvg(page, '.urgent-strip', '仅原生确认', `${tag} 首页跨项目拍板`);

  // Land on topology view by default
  await page.locator('.project-card').first().click();
  await page.waitForSelector('.agent-card');
  await assertNoOverflow(page, `${tag} 拓扑默认首屏`);
  await assertTopbarGeometry(page, `${tag} 拓扑默认首屏`);
  await assertMinimapHealthy(page, `${tag} 拓扑默认首屏`);
  if (shotsDir) await page.screenshot({animations: 'disabled', path: path.join(shotsDir, `070_embed_${width}_topology.png`)});

  // Expand inspector on the topology canvas (340px sticky sidebar at 980px, bottom drawer at 820px)
  await page.locator('.agent-card[data-node-id="devbox/sess-perm"] .node-title').click();
  await page.waitForSelector('.inspector');
  await assertNoOverflow(page, `${tag} 拓扑展开检查器`);
  const inspInfo = await assertTopbarGeometry(page, `${tag} 拓扑展开检查器`);
  await assertMinimapHealthy(page, `${tag} 拓扑展开检查器`);
  await assertLockSvg(page, '.inspector .inter-card.high-risk', '安全权限确认', `${tag} 检查器高危权限卡`);
  const embPerm = await page.evaluate(() => {
    const high = document.querySelector('.inspector .inter-card.high-risk');
    const approveBtn = high ? [...high.querySelectorAll('button')].some(b => /批准|同意|允许/.test(b.textContent || '')) : false;
    return {approveBtn, rawPersonaLinks: document.querySelectorAll('a[href^="persona:"]').length, hasConfirm: !!high?.querySelector('[data-native-confirm]')};
  });
  assert.equal(embPerm.approveBtn, false, `${tag} 高危权限卡严禁渲染批准按钮`);
  assert.equal(embPerm.rawPersonaLinks, 0, `${tag} 严禁存在裸 persona:// 导航链接`);
  assert.equal(embPerm.hasConfirm, true, `${tag} 高危权限卡应提供沙箱安全原生指引按钮`);
  if (width >= 961 && width <= 1180) {
    assert.ok(inspInfo.inspRect && inspInfo.inspRect.width >= 335 && inspInfo.inspRect.width <= 345,
      `${tag} 检查器宽度应收敛为 340px，实际=${inspInfo.inspRect?.width}`);
  }

  // Dynamically narrow and widen from 980px; verify thumbnails auto-hide and restore without blank gray frames
  if (width === 980) {
    await page.setViewportSize({width: 962, height});
    await page.waitForTimeout(80);
    const mmNarrow = await assertMinimapHealthy(page, '962px 展开检查器(<600px画布)');
    assert.equal(mmNarrow.visible, false, '画布宽度 < 600px 时应自动隐藏 .canvas-minimap');
    await page.setViewportSize({width: 1120, height});
    await page.waitForTimeout(80);
    const mmWide = await assertMinimapHealthy(page, '1120px 展开检查器(>=600px画布)');
    assert.equal(mmWide.visible, true, '1120px 展开检查器画布 >= 600px 时缩略图应可见');
    assert.ok(mmWide.miniNodes > 0);
    await page.setViewportSize({width, height});
    await page.waitForTimeout(80);
  }

  if (width <= 960) await page.locator('.scrim').click({position: {x: 20, y: 20}});
  else await page.getByRole('button', {name: '关闭详情'}).click();

  // Verify zero horizontal overflow and top bar geometry across the remaining 4 views
  for (const view of ['overview', 'charter', 'routines', 'knowledge']) {
    await page.locator(`.nav-tabs button[data-view="${view}"]`).click();
    await page.waitForTimeout(80);
    await assertNoOverflow(page, `${tag} 视图 ${view}`);
    await assertTopbarGeometry(page, `${tag} 视图 ${view}`);
  }

  const calls = await page.evaluate(() => window.calls);
  assertAllowedActions(calls);
  assert.deepEqual(errors, [], `${tag} 存在报错或外链请求`);
  await page.close();
  console.log(`✓ ${tag}（拓扑首屏 + 5 视图 + 顶栏几何 + 检查器 + 缩略图）验收通过`);
}

async function runMobile(browser, shotsDir) {
  const {page, errors} = await setupPage(browser, 390, 844, true);

  await page.waitForSelector('.project-card');
  await assertNoOverflow(page, '390px 首页');
  if (shotsDir) await page.screenshot({animations: 'disabled', path: path.join(shotsDir, '070_mobile_home.png')});

  await page.locator('.project-card').first().click();
  await page.waitForSelector('.agent-card');
  await assertNoOverflow(page, '390px 拓扑默认首屏');
  if (shotsDir) await page.screenshot({animations: 'disabled', path: path.join(shotsDir, '070_mobile_topology.png')});

  // Mobile lightweight list toggle + expand bottom drawer inspector
  await page.locator('button[data-topology-mode="list"]').click();
  await page.waitForSelector('.session-row');
  await assertNoOverflow(page, '390px 拓扑内列表模式');
  await page.locator('.session-row').first().click();
  await page.waitForSelector('.inspector');
  await assertNoOverflow(page, '390px 检查器抽屉');
  await page.locator('.scrim').click({position: {x: 20, y: 20}});

  for (const view of ['overview', 'charter', 'routines', 'knowledge']) {
    await page.locator(`.nav-tabs button[data-view="${view}"]`).click();
    await page.waitForTimeout(80);
    await assertNoOverflow(page, `390px 视图 ${view}`);
  }

  const calls = await page.evaluate(() => window.calls);
  assertAllowedActions(calls);
  assert.deepEqual(errors, [], '390px 手机端存在报错或外链请求');
  await page.close();
  console.log('✓ 390px 手机端全视图零横向溢出验收通过');
}

async function runNullWorkspace(browser) {
  const {page, errors} = await setupPage(browser, 1440, 900, false);
  await page.waitForSelector('.project-card');
  await page.evaluate(() => {
    const orig = window.persona.data.query;
    window.persona.data.query = async (name, params) => {
      const res = await orig(name, params);
      if (name === 'workspace') {
        res.targets = null;
        res.records = null;
        res.jobs = null;
        res.runs = null;
        res.pending = null;
        res.history = null;
        res.routine_presets = null;
        res.ui_prefs = null;
        res.digest = {outcomes: null, active_threads: null, decisions: {high_risk_permissions: null, urgent_blockers: null, ready_to_accept: null, proposals: null}, metrics: {}};
        res.charter = {north_star: '', ready_count: 0, total_count: 0, docs: null};
        res.team = {agents: null, edges: null, coordinator: null, archived_count: 0, has_more: false, metrics: {}};
      }
      return res;
    };
  });
  await page.locator('.project-card').first().click();
  await page.waitForSelector('.leader-control-bar');
  await page.locator('.nav-tabs button[data-view="overview"]').click();
  await page.getByText('当前没有需要你拍板的事项').waitFor();
  for (const view of ['charter', 'routines', 'knowledge', 'topology']) {
    await page.locator(`.nav-tabs button[data-view="${view}"]`).click();
  }
  assert.deepEqual(errors, [], '空值/兼容响应场景下不应出现异常');
  await page.close();
  console.log('✓ 空值与旧版兼容工作区验收通过');
}

(async () => {
  const shotsDir = process.env.BOARD_SHOTS || '';
  if (shotsDir) fs.mkdirSync(shotsDir, {recursive: true});
  const browser = await chromium.launch({
    executablePath: findChromiumExecutable(),
    env: findChromiumEnv()
  });
  try {
    await runNullWorkspace(browser);
    await runDesktop(browser, shotsDir);
    await runEmbeddedDesktop(browser, 820, 900, shotsDir);
    await runEmbeddedDesktop(browser, 980, 900, shotsDir);
    await runMobile(browser, shotsDir);
  } finally {
    await browser.close();
  }
})().catch(e => {
  console.error(e);
  process.exitCode = 1;
});
