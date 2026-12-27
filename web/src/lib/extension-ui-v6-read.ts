// Decode controls, actions and tiles in declarative views received from the Hub.
import { readAction } from "./extension-ui-read";
import { isObject } from "./is-object";
import type { UITone } from "./extension-ui-slots";
import type { UIRowAction, UIRowControl, UISpark, UITile } from "./extension-ui-v6";

/** A control the web can draw (a known kind, a name and an action); undefined otherwise. */
export function readControl(raw: unknown): UIRowControl | undefined {
  if (!isObject(raw) || typeof raw.name !== "string" || !raw.name || !["switch", "slider", "stepper"].includes(String(raw.kind))) return undefined;
  const action = readAction(raw.action);
  if (!action) return undefined;
  const num = (k: string) => (typeof raw[k] === "number" && Number.isFinite(raw[k]) ? (raw[k] as number) : undefined);
  const c: UIRowControl = { kind: raw.kind as string, name: raw.name, action };
  if (typeof raw.on === "boolean") c.on = raw.on;
  for (const k of ["value", "min", "max", "step"] as const) if (num(k) !== undefined) c[k] = num(k);
  if (typeof raw.unit === "string" && raw.unit) c.unit = raw.unit;
  if (typeof raw.display === "string" && raw.display) c.display = raw.display;
  if (raw.disabled === true) c.disabled = true;
  if (c.kind === "slider" && !(typeof c.min === "number" && typeof c.max === "number" && c.min < c.max)) return undefined;
  return c;
}

/** A row's (or a tile's) extra actions: those with a title and an action, four at most. */
export function readRowActions(raw: unknown): UIRowAction[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const out = raw.flatMap((a) => {
    if (!isObject(a) || typeof a.title !== "string" || !a.title) return [];
    const action = readAction(a.action);
    if (!action) return [];
    return [{ title: a.title, action, ...(typeof a.icon === "string" ? { icon: a.icon } : {}), ...(a.role === "destructive" ? { role: "destructive" } : {}), ...(a.swipe === true ? { swipe: true } : {}) }];
  });
  // a destructive one last, as every app orders them
  out.sort((a, b) => Number(a.role === "destructive") - Number(b.role === "destructive"));
  return out.length ? out.slice(0, 4) : undefined;
}

/** A spark with at least two finite values; undefined otherwise. */
export function readSpark(raw: unknown): UISpark | undefined {
  if (!isObject(raw) || !Array.isArray(raw.values)) return undefined;
  const values = raw.values.filter((v): v is number => typeof v === "number" && Number.isFinite(v)).slice(0, 60);
  if (values.length < 2) return undefined;
  return { values, ...(typeof raw.color === "string" ? { color: raw.color } : {}), ...(typeof raw.tone === "string" ? { tone: raw.tone as UITone } : {}), ...(raw.fill === true ? { fill: true } : {}) };
}

function readTile(raw: unknown): UITile[] {
  if (!isObject(raw) || typeof raw.title !== "string" || !raw.title) return [];
  const t = { ...(raw as unknown as UITile) };
  t.action = readAction(raw.action);
  if (!t.action) delete t.action;
  const control = readControl(raw.control);
  // a tile's control is a switch only (the hub checks it; the web draws nothing else there)
  if (control?.kind === "switch") t.control = control;
  else delete t.control;
  const actions = readRowActions(raw.actions);
  if (actions) t.actions = actions;
  else delete t.actions;
  const spark = readSpark(raw.spark);
  if (spark) t.spark = spark;
  else delete t.spark;
  // a gauge with a finite ratio, or the tile is drawn without one; where it is drawn (lazily) the ratio is held to 0–1,
  // and a unit or a color that is not a known word is left out, so this first-screen reader stays small
  if (!isObject(t.gauge) || !Number.isFinite(t.gauge.ratio)) delete t.gauge;
  return [t];
}

/** The UI version 6 parts of an item, read in place: what does not read is dropped, never drawn half. */
export function readV6(out: Record<string, unknown>, raw: Record<string, unknown>) {
  if ("control" in raw) {
    const c = readControl(raw.control);
    if (c) out.control = c;
    else delete out.control;
  }
  if ("actions" in raw) {
    const a = readRowActions(raw.actions);
    if (a) out.actions = a;
    else delete out.actions;
  }
  if ("spark" in raw) {
    const s = readSpark(raw.spark);
    if (s) out.spark = s;
    else delete out.spark;
  }
  if (Array.isArray(raw.stats)) out.stats = raw.stats.map((st) => (isObject(st) && "spark" in st ? { ...st, spark: readSpark(st.spark) } : st));
  if (Array.isArray(raw.tiles)) out.tiles = raw.tiles.flatMap(readTile).slice(0, raw.type === "carousel" ? 20 : 60);
}
