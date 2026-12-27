// The data model of a page or card: checking it, what an action sets in it, and filling items in from it. Only what opens
// such a page or card needs this. The expressions themselves are in view-expr.ts, which the extension views load at idle.
import { TONES } from "./extension-tone";
import { colorOf } from "./extension-ui-colors";
import type { UITone } from "./extension-ui-slots";
import type { UIColor } from "./extension-ui-v6";
import {
  DATA_MODEL_ARRAY_MOST, DATA_MODEL_BYTES_MOST, DATA_MODEL_KEYS_MOST, DATA_MODEL_STRING_MOST,
  evalBindableBoolean, evalExpr, exprString, isExprCall, isForbiddenProtoKey, isPlainObject, nowMs, runeLength, toNumber, utf8Bytes,
  type DataModelMap,
} from "./view-expr";

export const DATA_MODEL_DEPTH_MOST = 4;

export const SET_ACTION_KEYS_MOST = 16;

// ── Bounded DataModel validation ──────────────────────────────────────────

export function validateDataModel(model: unknown): { ok: true } | { ok: false; error: string } {
  if (model === null || model === undefined) return { ok: true };
  if (!isPlainObject(model)) return { ok: false, error: "model: must be a JSON object" };
  let serialized: string;
  try {
    serialized = JSON.stringify(model);
  } catch {
    return { ok: false, error: "model: not JSON-serializable" };
  }
  if (utf8Bytes(serialized) > DATA_MODEL_BYTES_MOST) {
    return { ok: false, error: `model: serialized size exceeds ${DATA_MODEL_BYTES_MOST} bytes` };
  }
  const counter = { keys: 0 };
  const err = checkDataModelObject(model, 1, counter);
  return err ? { ok: false, error: err } : { ok: true };
}

function checkDataModelObject(obj: Record<string, unknown>, depth: number, counter: { keys: number }): string | null {
  if (depth > DATA_MODEL_DEPTH_MOST) return `model: nesting depth exceeds ${DATA_MODEL_DEPTH_MOST}`;
  for (const k of Object.keys(obj)) {
    if (!k || runeLength(k) > 128) return `model: key "${k}" must be 1..128 characters`;
    if (isForbiddenProtoKey(k)) return `model: forbidden prototype-chain key "${k}"`;
    counter.keys += 1;
    if (counter.keys > DATA_MODEL_KEYS_MOST) return `model: total keys exceed ${DATA_MODEL_KEYS_MOST}`;
    const err = checkDataModelValue(obj[k], depth, counter);
    if (err) return err;
  }
  return null;
}

function checkDataModelValue(v: unknown, parentDepth: number, counter: { keys: number }): string | null {
  if (v === null || typeof v === "boolean") return null;
  if (typeof v === "string") {
    if (runeLength(v) > DATA_MODEL_STRING_MOST) return `model: leaf string exceeds ${DATA_MODEL_STRING_MOST} characters`;
    return null;
  }
  if (typeof v === "number") {
    if (!Number.isFinite(v)) return "model: non-finite number";
    return null;
  }
  if (Array.isArray(v)) {
    if (parentDepth + 1 > DATA_MODEL_DEPTH_MOST) return `model: array nesting depth exceeds ${DATA_MODEL_DEPTH_MOST}`;
    if (v.length > DATA_MODEL_ARRAY_MOST) return `model: array length ${v.length} exceeds ${DATA_MODEL_ARRAY_MOST}`;
    for (const elem of v) {
      const err = checkDataModelValue(elem, parentDepth + 1, counter);
      if (err) return err;
    }
    return null;
  }
  if (isPlainObject(v)) {
    return checkDataModelObject(v, parentDepth + 1, counter);
  }
  return `model: unsupported value type ${typeof v}`;
}

// ── Typed Bindable* helpers ───────────────────────────────────────────────

export function evalBindableString(v: unknown, model: DataModelMap, fallback = ""): string {
  if (typeof v === "string") return v;
  if (!isExprCall(v)) return fallback;
  const res = evalExpr(v, model);
  if (!res.ok || res.value === null || res.value === undefined) return fallback;
  return exprString(res.value);
}

export function evalBindableNumber(v: unknown, model: DataModelMap, fallback = 0): number {
  if (typeof v === "number" && Number.isFinite(v)) return v;
  if (!isExprCall(v)) return fallback;
  const res = evalExpr(v, model);
  if (!res.ok) return fallback;
  const n = toNumber(res.value);
  return n !== null ? n : fallback;
}

export function evalBindableTone(v: unknown, model: DataModelMap): UITone | undefined {
  const raw = typeof v === "string" ? v : isExprCall(v) ? evalBindableString(v, model, "") : "";
  return TONES.includes(raw) ? (raw as UITone) : undefined;
}

export function evalBindableColor(v: unknown, model: DataModelMap): UIColor | undefined {
  const raw = typeof v === "string" ? v : isExprCall(v) ? evalBindableString(v, model, "") : "";
  return colorOf(raw);
}

/**
 * Applies an `Action.set` mutation map locally against `model` (zero Hub roundtrip).
 * Returns the validated next model, or the original model if validation fails.
 */
export function applySetAction(
  model: DataModelMap,
  setTarget: Record<string, unknown>,
): { ok: true; model: DataModelMap } | { ok: false; model: DataModelMap; error: string } {
  const entries = Object.entries(setTarget);
  if (entries.length < 1 || entries.length > SET_ACTION_KEYS_MOST) {
    return { ok: false, model, error: `set: key count must be 1..${SET_ACTION_KEYS_MOST}` };
  }
  const next: DataModelMap = { ...model };
  for (const [key, expr] of entries) {
    if (!key || isForbiddenProtoKey(key)) {
      return { ok: false, model, error: `set: forbidden key "${key}"` };
    }
    const res = evalExpr(expr, model);
    if (!res.ok) {
      return { ok: false, model, error: res.error ?? "set: eval failed" };
    }
    next[key] = res.value;
  }
  const checked = validateDataModel(next);
  if (!checked.ok) {
    return { ok: false, model, error: checked.error };
  }
  return { ok: true, model: next };
}

/** Evaluates `Action.values` (where values may be plain strings or `$expr` BindableString nodes). */
export function evaluateActionValues(
  rawValues: Record<string, unknown> | undefined,
  model: DataModelMap,
): Record<string, string> {
  if (!rawValues) return {};
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(rawValues)) {
    if (isForbiddenProtoKey(k)) continue;
    if (typeof v === "string") out[k] = v;
    else if (isExprCall(v)) out[k] = evalBindableString(v, model, "");
  }
  return out;
}

/**
 * Resolves all `Bindable*` `$expr` fields on a raw component item (both existing UI v1–v13 items
 * like `stat_grid`, `text`, `metric`, `progress`, `row`, `button`, and UI v14 primitives
 * `cell_strip`, `matrix_grid`, `diagram`, `formula`, `control_bar`) against the live `model`.
 */
export function resolveItemBindings(raw: Record<string, unknown>, model: DataModelMap): Record<string, unknown> {
  if (!isPlainObject(raw)) return raw;
  const out: Record<string, unknown> = { ...raw };

  // Common string/number/tone/color bindable fields across existing components
  for (const field of ["text", "label", "value", "detail", "title", "subtitle", "caption", "alt"] as const) {
    if (isExprCall(raw[field])) out[field] = evalBindableString(raw[field], model, "");
  }
  if (isExprCall(raw.ratio)) out.ratio = evalBindableNumber(raw.ratio, model, 0);
  if (isExprCall(raw.tone)) out.tone = evalBindableTone(raw.tone, model) ?? "neutral";
  if (isExprCall(raw.color)) out.color = evalBindableColor(raw.color, model);

  if (isPlainObject(raw.badge)) {
    out.badge = resolveBadgeBindings(raw.badge, model);
  }
  if (raw.type === "table" && Array.isArray(raw.cell_styles)) {
    out.cell_styles = raw.cell_styles.map((style) => (
      isPlainObject(style) && isPlainObject(style.badge)
        ? { ...style, badge: resolveBadgeBindings(style.badge, model) }
        : style
    ));
  }

  if (raw.type === "stat_grid" && Array.isArray(raw.stats)) {
    out.stats = raw.stats.map((st) => {
      if (!isPlainObject(st)) return st;
      return {
        ...st,
        label: evalBindableString(st.label, model, ""),
        value: evalBindableString(st.value, model, ""),
        ...(st.detail !== undefined ? { detail: evalBindableString(st.detail, model, "") } : {}),
        ...(st.tone !== undefined ? { tone: evalBindableTone(st.tone, model) } : {}),
      };
    });
  }

  if ((raw.type === "cell_strip" || raw.type === "matrix_grid") && Array.isArray(raw.cells)) {
    out.cells = raw.cells.map((cell) => resolveCellItem(cell, model));
    if (Array.isArray(raw.row_labels)) {
      out.row_labels = raw.row_labels.map((l) => evalBindableString(l, model, ""));
    }
    if (Array.isArray(raw.col_labels)) {
      out.col_labels = raw.col_labels.map((l) => evalBindableString(l, model, ""));
    }
  }

  if (raw.type === "diagram" && Array.isArray(raw.nodes)) {
    out.nodes = raw.nodes.map((n) => resolveDiagramNode(n, model, 0));
  }

  if (raw.type === "formula" && Array.isArray(raw.terms)) {
    out.terms = raw.terms.map((term) => resolveFormulaTerm(term, model, 0));
  }

  return out;
}

function resolveBadgeBindings(badge: Record<string, unknown>, model: DataModelMap): Record<string, unknown> {
  return {
    ...badge,
    ...(isExprCall(badge.text) ? { text: evalBindableString(badge.text, model, "") } : {}),
    ...(isExprCall(badge.tone) ? { tone: evalBindableTone(badge.tone, model) } : {}),
    ...(isExprCall(badge.color) ? { color: evalBindableColor(badge.color, model) } : {}),
  };
}

function resolveCellItem(raw: unknown, model: DataModelMap): Record<string, unknown> {
  if (!isPlainObject(raw)) return {};
  return {
    ...raw,
    label: evalBindableString(raw.label, model, ""),
    ...(raw.value !== undefined ? { value: evalBindableString(raw.value, model, "") } : {}),
    ...(raw.tone !== undefined ? { tone: evalBindableTone(raw.tone, model) } : {}),
    ...(raw.color !== undefined ? { color: evalBindableColor(raw.color, model) } : {}),
    ...(raw.active !== undefined ? { active: evalBindableBoolean(raw.active, model, false) } : {}),
    ...(raw.width_ratio !== undefined ? { width_ratio: evalBindableNumber(raw.width_ratio, model, 1) } : {}),
  };
}

function resolveDiagramNode(raw: unknown, model: DataModelMap, depth: number): Record<string, unknown> {
  if (!isPlainObject(raw) || depth > 8) return {};
  const out: Record<string, unknown> = { ...raw };
  for (const numField of ["x", "y", "x2", "y2", "w", "h", "r", "rx", "stroke_width", "opacity"] as const) {
    if (raw[numField] !== undefined) out[numField] = evalBindableNumber(raw[numField], model, 0);
  }
  if (raw.text !== undefined) out.text = evalBindableString(raw.text, model, "");
  if (raw.fill_tone !== undefined) out.fill_tone = evalBindableTone(raw.fill_tone, model);
  if (raw.fill_color !== undefined) out.fill_color = evalBindableColor(raw.fill_color, model);
  if (raw.stroke_tone !== undefined) out.stroke_tone = evalBindableTone(raw.stroke_tone, model);
  if (raw.stroke_color !== undefined) out.stroke_color = evalBindableColor(raw.stroke_color, model);
  if (Array.isArray(raw.children)) {
    out.children = raw.children.map((c) => resolveDiagramNode(c, model, depth + 1));
  }
  return out;
}

function resolveFormulaTerm(raw: unknown, model: DataModelMap, depth: number): Record<string, unknown> {
  if (!isPlainObject(raw) || depth > 8) return {};
  const out: Record<string, unknown> = { ...raw };
  if (raw.text !== undefined) out.text = evalBindableString(raw.text, model, "");
  if (raw.sub !== undefined) out.sub = evalBindableString(raw.sub, model, "");
  if (raw.sup !== undefined) out.sup = evalBindableString(raw.sup, model, "");
  if (raw.tone !== undefined) out.tone = evalBindableTone(raw.tone, model);
  if (raw.color !== undefined) out.color = evalBindableColor(raw.color, model);
  if (Array.isArray(raw.num)) out.num = raw.num.map((t) => resolveFormulaTerm(t, model, depth + 1));
  if (Array.isArray(raw.den)) out.den = raw.den.map((t) => resolveFormulaTerm(t, model, depth + 1));
  if (Array.isArray(raw.children)) out.children = raw.children.map((t) => resolveFormulaTerm(t, model, depth + 1));
  return out;
}

/**
 * Resolves all `Bindable*` `$expr` bindings on a raw page object (`{ sections, ... }`) against `model`,
 * measuring total evaluation time in milliseconds.
 */
export function resolvePageBindings(
  rawPage: Record<string, unknown>,
  model: DataModelMap,
): { resolved: Record<string, unknown>; elapsedMs: number } {
  const started = nowMs();
  if (!Array.isArray(rawPage.sections)) {
    return { resolved: rawPage, elapsedMs: 0 };
  }
  const sections = rawPage.sections.map((sec) => {
    if (!isPlainObject(sec) || !Array.isArray(sec.items)) return sec;
    return {
      ...sec,
      items: sec.items.map((it) => (isPlainObject(it) ? resolveItemBindings(it, model) : it)),
    };
  });
  return {
    resolved: { ...rawPage, sections },
    elapsedMs: Math.max(0, nowMs() - started),
  };
}
