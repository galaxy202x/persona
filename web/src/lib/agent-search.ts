// ⌘K's search over Agent sessions (#6589): the Agents list's own field went, and Search chats finds what it found. Loaded
// with the first query typed (views/shell/overlays/Palette.tsx), as lib/assistant-search.ts is: off the first screen and the idle tier
// (src/startup-preload.ts); the list itself only reads the query it is given.
import { baseName, sessionTitle } from "./format";
import { machineWithHub } from "./mesh";
import {
  buildEvidenceSnippet,
  compileSearchAsCode,
  DEFAULT_DIMENSION_FILTERS,
  NO_FACETS,
  parseSearchQuery,
  scopeHaystacks,
  sessionProjectName,
  type EvalContext,
  type EvidenceSnippet,
} from "./agent-chatlist-filter";
import type { Session } from "./types";
import { spaceLabel } from "./space-name";

const words = (query: string) => query.trim().split(/\s+/).filter(Boolean);

/** How many operators a query has (`machine:`, `project:`, `is:pinned`, `since:`…): with one it speaks of Agent sessions. */
export function conditionCount(query: string): number {
  return words(query).length - parseSearchQuery(query).terms.length;
}
export const hasSearchOperators = (query: string): boolean => conditionCount(query) > 0;

// ⌘K's Filter menu (#6589) writes its choices into the query as these operators, so what is chosen stays text to read
// and change, and "Filter Agents list" carries it to the list. A value with a space has no operator spelling.
export { buildAgentFacets } from "./agent-chatlist-filter";
export const conditionValue = (value: string): boolean => value !== "" && !/\s/.test(value);

// The parser's operator aliases (agent-chatlist-filter.ts), shared by the menu's reads, toggles and drops.
const CANONICAL_KEY: Record<string, string> = {
  machine: "machine",
  host: "machine",
  project: "project",
  repo: "project",
  cwd: "project",
  path: "project",
  harness: "harness",
  agent: "harness",
  launcher: "harness",
  model: "model",
  state: "state",
  status: "state",
  since: "since",
  after: "since",
  updated: "since",
  is: "is",
};
const canonicalKey = (key: string) => CANONICAL_KEY[key.toLowerCase()] ?? key.toLowerCase();

function parseConditionToken(token: string): { key: string; value: string } | undefined {
  const parsed = parseSearchQuery(token);
  if (parsed.terms.length > 0) return undefined;
  const value = token.slice(token.indexOf(":") + 1);
  if (parsed.machines.length) return { key: "machine", value };
  if (parsed.projects.length) return { key: "project", value };
  if (parsed.harnesses.length) return { key: "harness", value };
  if (parsed.models.length) return { key: "model", value };
  if (parsed.states.length) return { key: "state", value: parsed.states[0] };
  if (parsed.since) return { key: "since", value: parsed.since };
  if (parsed.pinned) return { key: "is", value: "pinned" };
  if (parsed.hasErrors) return { key: "is", value: "error" };
  if (parsed.archived) return { key: "is", value: "archived" };
  return undefined;
}

/** The values the query holds for an operator, as typed (`machine:box` → "box" for "machine"). */
export function conditionValues(query: string, key: string): string[] {
  const want = canonicalKey(key);
  return words(query)
    .map(parseConditionToken)
    .filter((cond): cond is { key: string; value: string } => cond?.key === want)
    .map((cond) => cond.value);
}

/** The query with `key:value` added, or taken out where it was; `only`: the one value its operator has (`since:`). */
export function toggleCondition(query: string, key: string, value: string, only = false): string {
  const target = parseConditionToken(`${key}:${value}`) ?? { key: canonicalKey(key), value };
  const targetLow = target.value.toLowerCase();
  const matches = (w: string) => {
    const cond = parseConditionToken(w);
    return cond !== undefined && cond.key === target.key && cond.value.toLowerCase() === targetLow;
  };
  const all = words(query);
  const had = all.some(matches);
  const kept = all.filter((w) => !matches(w) && !(only && parseConditionToken(w)?.key === target.key));
  return [...kept, ...(had ? [] : [`${key}:${value}`])].join(" ");
}

/** The query without an operator's values, or without every operator (the words stay). */
export function dropConditions(query: string, key?: string): string {
  if (!key) return parseSearchQuery(query).terms.join(" ");
  const drop = canonicalKey(key);
  return words(query).filter((w) => parseConditionToken(w)?.key !== drop).join(" ");
}

/** How ⌘K ranks an Agent session (#6589). */
export interface AgentSearchHit {
  /** 0: no match. 100 the name starts with what was typed, 80 contains it, 60 every word is in the name, the project or
   *  the computer (with the space, tab and folder), 40 every word is somewhere the list's Full text reads (the last line,
   *  what was asked, the branch, the model, an error), 30 operators alone, 1 nothing typed. */
  score: number;
  /** Found by what is inside it (40): the line that matched, the match apart. */
  snippet?: EvidenceSnippet;
}

/** ⌘K's match for an Agent session: the list's operators narrow (plain words never filter, #4397), then what was typed
 *  ranks the name first, then the project and computer, then the rest (`AgentSearchHit.score`). */
export function agentSearchHit(s: Session, query: string, ctx: EvalContext, preferTab = false): AgentSearchHit {
  const parsed = parseSearchQuery(query);
  const tokens = words(query);
  const operators = tokens.filter((w) => !parsed.terms.includes(w)).join(" ");
  if (operators) {
    const plan = compileSearchAsCode(operators, { ...DEFAULT_DIMENSION_FILTERS, query: operators }, NO_FACETS);
    if (!plan.predicates.every((p) => p(s, ctx))) return { score: 0 };
  }
  const terms = parsed.terms.map((w) => w.toLowerCase());
  if (terms.length === 0) return { score: operators ? 30 : 1 };
  const text = parsed.text.toLowerCase();
  const title = sessionTitle(s, preferTab).toLowerCase();
  if (title.startsWith(text)) return { score: 100 };
  if (title.includes(text)) return { score: 80 };
  const place = [title, s.title, sessionProjectName(s), machineWithHub(s.machine_id, ctx.machines), s.machine_id, spaceLabel(s), s.slot_name, baseName(s.cwd)]
    .filter(Boolean)
    .join(" ")
    .toLowerCase();
  if (terms.every((w) => place.includes(w))) return { score: 60 };
  const inside = scopeHaystacks(s, "all", ctx).map((h) => h.text).join("\n").toLowerCase();
  if (!terms.every((w) => place.includes(w) || inside.includes(w))) return { score: 0 };
  return { score: 40, snippet: buildEvidenceSnippet(s, parsed.text, "all", ctx) ?? undefined };
}
