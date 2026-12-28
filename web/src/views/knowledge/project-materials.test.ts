import { describe, expect, it } from "vitest";
import { briefLines } from "./project-materials";

describe("briefLines decision filtering", () => {
  it("skips English inactive headings and nested subheadings until the next active section", () => {
    const doc = [
      "# Decisions",
      "",
      "## Superseded",
      "### 2026-01 Legacy storage",
      "- Store hub state in local JSON files",
      "",
      "## Archived",
      "- Run nightly manual exports",
      "",
      "## Withdrawn",
      "- Ship custom WebSocket framing",
      "",
      "## Deprecated",
      "- Poll every 3 seconds",
      "",
      "## Proposed",
      "- Evaluate edge caching later",
      "",
      "## Pending Confirmation",
      "- Confirm vendor pricing tier",
      "",
      "## Historical Decisions",
      "- Prototype with single-node SQLite",
      "",
      "## Active Decisions",
      "- Keep server state in Postgres",
      "- Stream live updates over SSE",
      "- Retain local file-based KB index",
    ].join("\n");

    expect(briefLines(doc, true)).toEqual([
      "Keep server state in Postgres",
      "Stream live updates over SSE",
    ]);
  });

  it("skips Chinese inactive headings and resumes on the next valid heading", () => {
    const doc = [
      "# 决策记录", // i18n-ignore: synthetic CJK DECISIONS.md fixture
      "## 已替代", // i18n-ignore
      "- 旧版轮询方案", // i18n-ignore
      "## 已废弃", // i18n-ignore
      "- 临时本地缓存文件", // i18n-ignore
      "## 已撤回", // i18n-ignore
      "- 自动全量共享工作目录", // i18n-ignore
      "## 历史决策", // i18n-ignore
      "- 初版原型仅支持单端", // i18n-ignore
      "## 待确认", // i18n-ignore
      "- 是否引入外部检索服务", // i18n-ignore
      "## 当前决策", // i18n-ignore
      "- 统一由中枢管理会话状态", // i18n-ignore
      "- 按需读取方向工作区原文", // i18n-ignore
      "- 第三条有效决策不超出两条上限", // i18n-ignore
    ].join("\n");

    expect(briefLines(doc, true)).toEqual([
      "统一由中枢管理会话状态", // i18n-ignore
      "按需读取方向工作区原文", // i18n-ignore
    ]);
  });

  it("skips struck-through entries and explicit English/CJK non-active markers while keeping order", () => {
    const doc = [
      "## Decisions",
      "- ~~Use local JSON state~~",
      "- <del>Use polling fallback</del>",
      "- [superseded] Maintain separate mobile state",
      "- [withdrawn] Auto-share entire directory",
      "- [deprecated] Legacy v1 sync route",
      "- [archived] 2025 sprint cadence",
      "- [proposed] Switch build runner",
      "- [pending] Approve external plugin",
      "- Use SQLite (status: superseded)",
      "- **Proposed**: Try dual-write cache",
      "- D-01: Use manual refresh — withdrawn",
      "- `[deprecated]` Old token format",
      "- Use legacy adapter",
      "  - Status: superseded by direct client",
      "- 【已替代】旧版目录映射规则", // i18n-ignore
      "- 使用临时桥接脚本（已废弃）", // i18n-ignore
      "- 方案 A - 已撤回", // i18n-ignore
      "- 历史归档流程 · 已归档", // i18n-ignore
      "- 待确认：是否调整周报模板", // i18n-ignore
      "- 方案 B（已被方案 C 替代）", // i18n-ignore
      "- Keep Postgres as the single source of truth",
      "- Expose direction workspace brief ahead of auto profile",
      "- Third active decision stays below the two-item cap",
    ].join("\n");

    expect(briefLines(doc, true)).toEqual([
      "Keep Postgres as the single source of truth",
      "Expose direction workspace brief ahead of auto profile",
    ]);
  });

  it("does not filter active decisions that mention deprecating, archiving, drafts, or literal tildes", () => {
    const doc = [
      "## Active",
      "- Deprecate v1 API after migration completes",
      "- Archive completed recordings after 90 days",
      "- Keep `~~raw~~` and foo~~bar~~baz literals intact",
    ].join("\n");

    expect(briefLines(doc, true)).toEqual([
      "Deprecate v1 API after migration completes",
      "Archive completed recordings after 90 days",
    ]);

    const cjkDoc = [
      "## 当前决策", // i18n-ignore
      "- 已归档的日志仍保留只读检索", // i18n-ignore
      "- 保留草稿自动保存能力", // i18n-ignore
    ].join("\n");

    expect(briefLines(cjkDoc, true)).toEqual([
      "已归档的日志仍保留只读检索", // i18n-ignore
      "保留草稿自动保存能力", // i18n-ignore
    ]);
  });

  it("returns an empty array without falling back to stale items or background prose when all decisions are filtered", () => {
    const onlyStaleWithProse = [
      "## Decisions",
      "Background context for this direction.",
      "- ~~Use local JSON state~~",
      "- [superseded] Keep old sync loop",
      "- [proposed] Try alternate cache",
      "- 待确认：是否切换数据源", // i18n-ignore
    ].join("\n");

    expect(briefLines(onlyStaleWithProse, true)).toEqual([]);

    const onlyInactiveSections = [
      "## Superseded",
      "Old prose decision.",
      "- Old bullet decision",
      "## 待确认", // i18n-ignore
      "- 尚未拍板的草稿", // i18n-ignore
    ].join("\n");

    expect(briefLines(onlyInactiveSections, true)).toEqual([]);
  });

  it("ignores fenced code blocks when extracting decisions and preserves non-decision overview extraction", () => {
    const fenced = [
      "## Decisions",
      "```markdown",
      "## Superseded",
      "- Not a real decision",
      "```",
      "- Keep real decision after code fence",
    ].join("\n");

    expect(briefLines(fenced, true)).toEqual(["Keep real decision after code fence"]);
    expect(briefLines("# Current\n\n**Shipping** milestone 2\n[Files](./FILES.md)", false)).toEqual([
      "Shipping milestone 2",
    ]);
  });
});
