---
name: project-hub
description: 项目工作台：沙箱零崩溃主管对话抽屉 + 全局演进脉络拓扑 + 双层因果与语义推断短名词 + 飞书妙记自动同步防超时 + 主管会话默认置顶的项目推进与成果审阅工作台。
---

# 项目工作台 0.9.0

定位为 **双层权限分层 + 全局演进拓扑 + 强因果/语义推断双层表达** 的项目推进与成果审阅工作台：纯本地可逆的非破坏性整理免审批直写（不再打扰用户手机），所有高危、破坏性或跨边界操作仍由 Persona Hub 强审批守底。

## 双层权限路由规范（重要）

1. **先只读摸清全貌**：始终先调用 `projecthub_overview`，确认项目、成果、待拍板事项、演进拓扑与现有配置，避免盲目写入；分析功能冷热时传 `include_usage="true"`。
2. **纯本地非破坏性整理 → 优先走免审批 `projecthub` MCP 服务器（`mcp__projecthub__*`）**：
   - `project-hub mcp` 进程**物理不持任何 Hub Token、不调用 Hub API**，仅持跨进程文件锁原子读写本地 `state.json` / `usage.json`，写入后扩展进程自动热感知并刷新工作台画面。
   - **仅限以下 5 个白名单工具**：
     - **`canvas_link`**：批量更新/清除画布已有会话的演进关系与中文标题（`items` 为 1–32 项数组，每项必填 `machine`、`session`，可选 `title`、`parent_key`、`strength`、`relation`、`label`、`basis` 及多上游合流 `links` 数组，传 `parent_key: ""` 或 `links: []` 清除）；全图无环校验、绝不改业务活跃时间 `UpdatedAt`、绝不删节点、绝不触碰 Agent。
       - **`strength`（关系强弱）**：`causal`（确凿因果，实线粗箭头）或 `inferred`（语义推断/上下文关联，细虚线空心箭头）。
       - **`relation`（语义子类型）**：`blocks`、`spawns`、`rework`、`handoff`、`review`、`note_ref`、`context`、`timeline`。
       - **推荐业务短名词（`label`）**：
         - 确凿因果（`causal`）：`前置阻塞`、`前置解锁`、`方案落地`、`拆解执行`、`缺陷返工`、`接力续跑`、`互查复核`、`合并收口`。
         - 语义推断（`inferred`）：`结论触发`、`验证支撑`、`路线转向`、`口径更正`、`范围扩充`、`同题延续`。
       - **`basis`**：一句大白话依据（如「前置任务完成后解锁」「上次执行失败后返工重做」「由排查结论触发后续改造」）。
       - **`links`（多上游合流数组，最多 16 条）**：每项 `{"from": "machine/session", "strength": "causal|inferred", "relation": "...", "label": "...", "basis": "..."}`。
     - **`local_project`**：创建或更新本地项目非破坏性档案（`action` 仅允许 `create`/`update`，`status` 仅允许 `active`/`paused`，支持 `name`/`goal`/`note`/`charter`/5 项原则路径/`dirs`/`keywords`/`linked_kb_projects`/`people`/`machine`/`leader`/`policy`/`redlines` 等）；**物理拒止** `archive`/`delete`/`remove`/`locked`/`autonomous`，已锁定项目禁止修改 `goal`/`redlines`。
     - **`local_record`**：新增或以 `replace` 可逆替代工作台本地沉淀（`decisions`/`metrics`/`facts`/`pinned`/`explainers`/`stage`）；**物理拒止**反写原生知识库或删除记录。
     - **`local_target`**：新增或批量 `targets`（最多 16 项）upsert 可测指标；**物理拒止**删除指标；`command` 仅记录提示不执行。
     - **`local_prefs`**：保存工作台本地视图偏好（`last_subview`/`topology_mode`/`canvas_filter`/`canvas_zoom`）到独立 `usage.json`，绝不触碰 `state.json`。
   - 注：Claude 助手在 CLI 运行时会自动挂载 `projecthub` MCP 服务器；若在未挂载外部 `mcp_servers` 的环境（如 Agent SDK 运行时或宿主机尚未配置 `~/bin/project-hub` 软链），可按需回退到对应的 `projecthub_*` 强审批工具。
3. **高危、破坏性或跨边界操作 → 必须走 Hub 强审批 `projecthub_*` 工具**：
   - 启动/追加指令/打回/中断/移除 Agent、归档项目、切换 `locked`/`autonomous`、删除指标或例行维护、操作方向主管（`spawn_leader` 默认尝试在 Persona 侧边栏置顶，可传 `pin="false"` 关闭）、反写原生知识库等，**一律经 Hub 弹出手机确认卡**。
   - 高危权限确认卡必须在 Persona 原生界面由用户本人处理，严禁代批。

## 7 个 Hub 托管 MCP 工具（只读 + 强审批守底）

- **`projecthub_overview`**（只读）：列出项目卡片或查看单项目紧凑总览（默认 `< 16 KiB`，按需传 `include_catalog` / `include_history` / `include_charter_body` / `include_usage`）。
- **`projecthub_project`**（强审批写）：用于 `archive` 归档、变更 `locked`/`autonomous` 边界、`delete_target` 删除指标，或无本地 `projecthub` MCP 时的兜底创建/更新。
- **`projecthub_record`**（强审批写）：无本地 `projecthub` MCP 时的沉淀写入兜底。
- **`projecthub_autopilot`**（强审批写）：管理原生方向主管（`configure`/`spawn_leader`/`nudge_leader`/`sync_leader`，`spawn_leader` 默认尝试置顶主管会话并诚实汇报置顶结果）与例行维护（`save_job`/`toggle_job`/`run_job`/`delete_job`，6 个内置 `preset`）。
- **`projecthub_team`**（强审批写）：执行 `launch_agent`、`send`、`accept`、`reject`、`halt`、`wait`、`unwait`、`remove_agent` 及普通问答 `resolve_interaction`；纯画布连线优先改用免审批 `canvas_link`。
- **`projecthub_kb_preview`**（只读）：反写前核对原生知识库目标、字段差异与 `revision`。
- **`projecthub_kb_sync`**（高敏强审批写）：单独获批后按 `revision` 执行 `apply`、`undo` 或 `put_doc`。

## 宿主机升级后一次性启用免审批 `project-hub mcp`

安装并启用 `project-hub 0.9.0` 后，`personad extension install` 会按版本号落盘在 `~/.persona/extensions/installed/project-hub/<version>/bin/project-hub-linux-amd64`。Persona 节点会在 `PATH` 或 `~/bin` 中查找 `project-hub`（并用 `project-hub --help` 校验包含 `mcp`）。在宿主机执行一次软链即可生效（后续大/小版本升级时同步刷新该软链指向新版本号目录，或改用环境变量 `PERSONA_PROJECT_HUB_BIN` 指定绝对路径）：

```bash
mkdir -p ~/bin && \
  ln -sf ~/.persona/extensions/installed/project-hub/0.9.0/bin/project-hub-linux-amd64 ~/bin/project-hub && \
  ~/bin/project-hub --help
```

数据目录无需手传 `--data`，默认按 `--data` → `PERSONA_PROJECT_HUB_DATA` → `~/.config/persona-project-hub/data-dir` → `$PERSONA_HOME/extensions/data/project-hub` / `~/.persona/extensions/data/project-hub` 自动发现并与沙箱扩展通过 `flock` 共享读写。

## 安全与交付要求

严禁绕过审批、外发消息、上线、删除用户数据或擅自修改锁定目标；高危权限卡仅原生处理；自验汇报须附实测命令、实际输出与未验证项。
