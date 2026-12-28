import { plainMarkdown } from "../../lib/plain-markdown";

export type Material = { path: string; title: string; date: string; type: string };
export type MaterialGroup = { name: string; files: Material[] };

// Only recognize local snapshots from the generated FILES.md. Unknown formats stay accessible via the original index.
export function materialGroups(index: string): MaterialGroup[] {
  const groups: MaterialGroup[] = [];
  let group: MaterialGroup | undefined;
  for (const line of index.split(/\r?\n/)) {
    if (line.startsWith("## ")) {
      group = { name: line.slice(3).trim(), files: [] };
      groups.push(group);
      continue;
    }
    const link = /^- \[(.+?)\]\(\.\/(topics\/[\w-]+\/files\/[\p{L}\p{N}_-][\p{L}\p{N}_.-]*)\)\s*(.*)$/u.exec(line);
    if (!group || !link) continue;
    const [, title, path, meta] = link;
    const type = /\.([a-z0-9]{1,8})$/i.exec(path)?.[1]?.toUpperCase() ?? "";
    group.files.push({ title, path, type, date: /\b\d{4}-\d\d-\d\d\b/.exec(meta)?.[0] ?? "" });
  }
  return groups.filter((g) => g.files.length);
}

const INACTIVE_EN_STATUS =
  "superseded|withdrawn|deprecated|archived|proposed|pending|unconfirmed|draft|obsolete|retired|rejected|revoked|abandoned|cancelled|canceled|inactive|tbd";
// i18n-ignore: CJK status markers parsed from user-authored DECISIONS.md
const INACTIVE_ZH_STATUS = "已替代|已被替代|已取代|已废弃|已撤回|已归档|已失效|已作废|已取消|已否决|已拒绝|已淘汰|待确认|待拍板|待定|未确认";
// i18n-ignore: CJK section/draft markers parsed from user-authored DECISIONS.md
const INACTIVE_ZH_DRAFT = "草稿|草案|提议|拟议";

const INACTIVE_HEADING_RE = new RegExp(
  // i18n-ignore: CJK heading markers parsed from user-authored DECISIONS.md
  `(?:\\b(?:${INACTIVE_EN_STATUS}|archive|drafts|proposals|historical|outdated|past\\s+decisions?|old\\s+decisions?)\\b|(?:${INACTIVE_ZH_STATUS}|${INACTIVE_ZH_DRAFT}|历史决策|历史归档|废弃决策|归档决策|失效决策))`,
  "i",
);
// i18n-ignore: bare CJK inactive section titles parsed from user-authored DECISIONS.md
const INACTIVE_BARE_ZH_HEADING_RE = /^(?:废弃|归档|撤回|失效|作废)$/;

const INLINE_CODE_RE = /(`+)([\s\S]*?[^`])\1(?!`)/g;
const STRIKETHROUGH_RE = /(?:^|[^\w])~~(?=\S)[^\n]*?\S~~(?!\w)/;
const HTML_STRIKE_RE = /<(?:del|s)\b[^>]*>[\s\S]*?<\/(?:del|s)>/i;

const BRACKET_STATUS_RE = new RegExp(
  // i18n-ignore: CJK bracketed status markers parsed from user-authored DECISIONS.md
  `[\\[\\(（【]\\s*[*_\`]*(?:(?:status|state)[*_\`]*\\s*[:=]\\s*|状态[*_\`]*\\s*[:：=]\\s*)?[*_\`]*(?:(?:${INACTIVE_EN_STATUS})\\b|(?:${INACTIVE_ZH_STATUS}|${INACTIVE_ZH_DRAFT}))`,
  "i",
);
const STATUS_KV_RE = new RegExp(
  // i18n-ignore: CJK status key-value markers parsed from user-authored DECISIONS.md
  `(?:^|[\\s(|,;—–·\\-（【\\[])[*_\`]*(?:(?:status|state)[*_\`]*\\s*[:=]\\s*[*_\`]*(?:${INACTIVE_EN_STATUS})\\b|状态[*_\`]*\\s*[:：=]\\s*[*_\`]*(?:${INACTIVE_ZH_STATUS}|${INACTIVE_ZH_DRAFT}))`,
  "i",
);
const LEAD_META_RE = /^(?:[*_`]*\s*(?:\d{4}-\d{2}-\d{2}|(?:ADR|DEC|D)-?\d+)\s*[*_`]*\s*[:：—–·\-]\s*)+/i;
const PREFIX_STATUS_RE = new RegExp(
  // i18n-ignore: CJK status markers parsed from user-authored DECISIONS.md
  `^(?:[*_\`]*(?:${INACTIVE_EN_STATUS})[*_\`]*(?:\\s*[:：—–\\-|·]|\\s+by\\b|\\s*$)|\`(?:${INACTIVE_EN_STATUS})\`\\s|[*_\`]*(?:${INACTIVE_ZH_STATUS}|${INACTIVE_ZH_DRAFT})[*_\`]*(?:\\s*[:：—–\\-|·]|$))`,
  "i",
);
const TRAILING_EN_STATUS_RE = new RegExp(
  // i18n-ignore: CJK punctuation parsed from user-authored DECISIONS.md
  `(?:—|–|\\s-\\s|\\||·|,|;)\\s*[*_\`]*(?:${INACTIVE_EN_STATUS})[*_\`]*(?:\\s+(?:by\\b[^,;]*|confirmation|approval|review|decision))?\\s*[.。]?$`,
  "i",
);
const INLINE_ZH_STATUS_RE = new RegExp(
  // i18n-ignore: CJK status phrases parsed from user-authored DECISIONS.md
  `(?:(?:^|[\\s,，;；:：—–\\-|·（(【\\[])(?:${INACTIVE_ZH_STATUS}|已被[^\\n，。；]{1,12}替代)(?!的)|(?:${INACTIVE_ZH_STATUS}|已被[^\\n，。；]{1,12}替代)[.。!！)）\\]】]*$)`,
);

function isInactiveDecisionHeading(heading: string): boolean {
  const plain = plainMarkdown(heading).replace(/^(?:\d+[.)]\s*)/, "").trim();
  return INACTIVE_HEADING_RE.test(plain) || INACTIVE_BARE_ZH_HEADING_RE.test(plain);
}

function isInactiveDecisionLine(line: string): boolean {
  const body = line.replace(/^[-*]\s+/, "").trim();
  if (!body) return false;
  const withoutCode = body.replace(INLINE_CODE_RE, " ");
  if (STRIKETHROUGH_RE.test(withoutCode) || HTML_STRIKE_RE.test(withoutCode)) return true;
  if (BRACKET_STATUS_RE.test(body) || STATUS_KV_RE.test(body)) return true;
  const withoutLead = body.replace(LEAD_META_RE, "");
  if (PREFIX_STATUS_RE.test(withoutLead) || TRAILING_EN_STATUS_RE.test(body)) return true;
  return INLINE_ZH_STATUS_RE.test(withoutLead);
}

function formatExcerpts(lines: string[]): string[] {
  return lines.map((line) => plainMarkdown(line.slice(0, 500))).filter(Boolean).slice(0, 2);
}

function decisionBriefLines(text: string): string[] {
  let inFence = false;
  let skippedHeadingLevel: number | null = null;
  let sawDecisionItem = false;
  let bullets: { indent: number; text: string; inactive: boolean }[] = [];
  let prose: string[] = [];
  let currentBullet: { indent: number; text: string; inactive: boolean } | null = null;

  for (const rawLine of text.split(/\r?\n/)) {
    const trimmed = rawLine.trim();
    if (/^(?:`{3,}|~{3,})/.test(trimmed)) {
      inFence = !inFence;
      currentBullet = null;
      continue;
    }
    if (inFence) continue;
    if (!trimmed) {
      currentBullet = null;
      continue;
    }

    const heading = /^(#{1,6})\s+(.+?)\s*#*$/.exec(trimmed);
    if (heading) {
      currentBullet = null;
      const level = heading[1].length;
      if (skippedHeadingLevel !== null && level > skippedHeadingLevel) continue;
      skippedHeadingLevel = isInactiveDecisionHeading(heading[2]) ? level : null;
      continue;
    }

    if (skippedHeadingLevel !== null) {
      if (/^[-*]\s+/.test(trimmed)) sawDecisionItem = true;
      continue;
    }

    if (/^(?:#|\||\[|---)/.test(trimmed)) {
      currentBullet = null;
      continue;
    }

    const indent = rawLine.length - rawLine.trimStart().length;
    if (currentBullet && indent > currentBullet.indent) {
      if (isInactiveDecisionLine(trimmed)) currentBullet.inactive = true;
      continue;
    }
    currentBullet = null;

    if (/^[-*]\s+/.test(trimmed)) {
      sawDecisionItem = true;
      currentBullet = { indent, text: trimmed, inactive: isInactiveDecisionLine(trimmed) };
      bullets = bullets.concat(currentBullet);
      continue;
    }

    if (!isInactiveDecisionLine(trimmed)) prose = prose.concat(trimmed);
  }

  const activeBullets = bullets.filter((bullet) => !bullet.inactive).map((bullet) => bullet.text);
  return formatExcerpts(sawDecisionItem ? activeBullets : prose);
}

// Show excerpts in their original order. Avoid treating Markdown headings or navigation as decisions.
export function briefLines(text: string, decisions: boolean): string[] {
  if (decisions) return decisionBriefLines(text);
  const lines = text.split(/\r?\n/).map((s) => s.trim()).filter((s) => s && !/^(#|\||\[|---|```)/.test(s));
  const items = lines.filter((s) => /^[-*] /.test(s));
  const summary = lines.filter((s) => !/^[-*] /.test(s));
  const chosen = summary.length ? summary : items;
  return formatExcerpts(chosen);
}
