/**
 * Pure TypeScript/ArkTS rendering & layout helpers for UI v14's 5 native primitives:
 * `cell_strip`, `matrix_grid`, `diagram`, `formula`, `control_bar`.
 *
 * Zero ArkUI imports so HarmonyOS host unit tests verify every evaluation, clamping,
 * SVG-path allowlist command, and Canvas draw primitive directly.
 */

import {
  resolveBindableBoolean,
  resolveBindableColor,
  resolveBindableNumber,
  resolveBindableString,
  resolveBindableTone
} from './ViewExpr.ts';

export const DIAGRAM_ALLOWED_KINDS: readonly string[] = ['rect', 'circle', 'line', 'path', 'text', 'group'];
const DIAGRAM_KIND_SET: Set<string> = new Set<string>(DIAGRAM_ALLOWED_KINDS);
const DIAGRAM_MAX_NODES: number = 128;
const DIAGRAM_MAX_DEPTH: number = 8;
const DIAGRAM_MAX_PATH_LEN: number = 4096;

export interface ResolvedCellItem {
  readonly id: string;
  readonly label: string;
  readonly value: string;
  readonly tone: string;
  readonly color: string;
  readonly active: boolean;
  readonly widthRatio: number;
}

export interface ResolvedCellStrip {
  readonly title: string;
  readonly caption: string;
  readonly cells: ResolvedCellItem[];
}

export interface ResolvedMatrixGrid {
  readonly title: string;
  readonly columns: number;
  readonly rowLabels: string[];
  readonly colLabels: string[];
  readonly cells: ResolvedCellItem[];
}

export interface ResolvedDiagramNode {
  readonly kind: string;
  readonly x: number;
  readonly y: number;
  readonly x2: number;
  readonly y2: number;
  readonly w: number;
  readonly h: number;
  readonly r: number;
  readonly rx: number;
  readonly d: string;
  readonly text: string;
  readonly textAnchor: string;
  readonly fillTone: string;
  readonly fillColor: string;
  readonly fillOpacity: number;
  readonly strokeTone: string;
  readonly strokeColor: string;
  readonly strokeWidth: number;
  readonly strokeDasharray: number[];
  readonly fontSize: number;
  readonly fontWeight: string;
  readonly fontFamily: string;
  readonly opacity: number;
  readonly children: ResolvedDiagramNode[];
}

export interface ResolvedDiagram {
  readonly title: string;
  readonly alt: string;
  readonly viewBoxX: number;
  readonly viewBoxY: number;
  readonly viewBoxW: number;
  readonly viewBoxH: number;
  readonly aspectRatio: number;
  readonly nodes: ResolvedDiagramNode[];
}

export interface ResolvedFormulaTerm {
  readonly kind: string;
  readonly text: string;
  readonly sub: string;
  readonly sup: string;
  readonly tone: string;
  readonly color: string;
  readonly num: ResolvedFormulaTerm[];
  readonly den: ResolvedFormulaTerm[];
  readonly children: ResolvedFormulaTerm[];
}

export interface ResolvedFormula {
  readonly title: string;
  readonly caption: string;
  readonly terms: ResolvedFormulaTerm[];
}

export interface ResolvedControlBarOption {
  readonly label: string;
  readonly value: string | number | boolean;
}

export interface ResolvedControlBar {
  readonly kind: 'pills' | 'slider';
  readonly label: string;
  readonly bind: string;
  readonly options: ResolvedControlBarOption[];
  readonly min: number;
  readonly max: number;
  readonly step: number;
  readonly unit: string;
}

export interface SvgPathCommand {
  readonly cmd: string;
  readonly args: number[];
}

export interface SvgPathSegment {
  readonly op: 'moveTo' | 'lineTo' | 'quadraticCurveTo' | 'bezierCurveTo' | 'closePath';
  readonly args: number[];
}

export interface MetricValueParts {
  readonly main: string;
  readonly sep: string;
  readonly unit: string;
}

export interface V35Palette {
  readonly page: string;
  readonly card: string;
  readonly inset: string;
  readonly ink: string;
  readonly inkInverse: string;
  readonly inkSecondary: string;
  readonly inkTertiary: string;
  readonly slateIndigo: string;
  readonly slateFormula: string;
  readonly slateTileInk: string;
  readonly ochreSand: string;
  readonly ochreFormula: string;
  readonly tealSage: string;
  readonly tealFormula: string;
  readonly tealFormulaWash: string;
  readonly terracotta: string;
  readonly iris: string;
}

export interface V14MatrixTileColors {
  readonly backgroundHex: string;
  readonly labelHex: string;
  readonly valueHex: string;
}

export interface V14FormulaTermColors {
  readonly inkHex: string;
  readonly washHex: string;
}

export const V35_PALETTE_LIGHT: V35Palette = {
  page: '#FFFFFF',
  card: '#F6F6F4',
  inset: '#ECECE8',
  ink: '#18181B',
  inkInverse: '#FFFFFF',
  inkSecondary: '#6E6E75',
  inkTertiary: '#9A9AA2',
  slateIndigo: '#3B6399',
  slateFormula: '#33578A',
  slateTileInk: '#355786',
  ochreSand: '#C98A55',
  ochreFormula: '#9F6634',
  tealSage: '#397867',
  tealFormula: '#2D6455',
  tealFormulaWash: 'rgba(57,120,103,0.09)',
  terracotta: '#BF6550',
  iris: '#6D62A6'
};

export const V35_PALETTE_DARK: V35Palette = {
  page: '#0F0F11',
  card: '#18181B',
  inset: '#222226',
  ink: '#F0F0F2',
  inkInverse: '#111113',
  inkSecondary: '#A1A1AA',
  inkTertiary: '#6C6C74',
  slateIndigo: '#729AD1',
  slateFormula: '#84A8DC',
  slateTileInk: '#98B8E3',
  ochreSand: '#D89F6E',
  ochreFormula: '#E2B287',
  tealSage: '#5DA590',
  tealFormula: '#7AC0AB',
  tealFormulaWash: 'rgba(93,165,144,0.13)',
  terracotta: '#DC8671',
  iris: '#9C92D4'
};

export function resolveV35Palette(dark: boolean): V35Palette {
  return dark ? V35_PALETTE_DARK : V35_PALETTE_LIGHT;
}

const METRIC_UNIT_SPACE_RE: RegExp = /^([+-]?\d[\d,.]*)(\s+)([A-Za-z/%][A-Za-z0-9/%._-]*|\/\s*\d+)$/;
const METRIC_UNIT_PCT_RE: RegExp = /^([+-]?\d[\d,.]*)(%)$/;

/** Splits numeric metric values from units (e.g. "30.87 FLOP/B", "19.8%") for baseline-aligned, non-truncating display. */
export function splitMetricValueUnit(raw: string): MetricValueParts | undefined {
  const trimmed = (raw || '').trim();
  if (!trimmed) return undefined;
  const m1 = METRIC_UNIT_SPACE_RE.exec(trimmed);
  if (m1) {
    return { main: m1[1], sep: m1[2], unit: m1[3] };
  }
  const m2 = METRIC_UNIT_PCT_RE.exec(trimmed);
  if (m2) {
    return { main: m2[1], sep: '', unit: m2[2] };
  }
  return undefined;
}

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function asArray(value: Object | null | undefined): Object[] {
  return Array.isArray(value) ? value as Object[] : [];
}

function textVal(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v as string : fallback;
}

function numVal(rec: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = rec[key];
  return typeof v === 'number' && Number.isFinite(v as number) ? v as number : fallback;
}

/** v3.5 90/8/2 semantic hex colors for ArkUI Canvas / primitive rendering. */
export function resolveV14SemanticHex(tone: string, color: string, dark: boolean): string {
  const p = resolveV35Palette(dark);
  if (tone === 'positive') return p.tealSage;
  if (tone === 'caution') return p.ochreSand;
  if (tone === 'danger') return p.terracotta;
  if (tone === 'accent') return p.slateIndigo;
  if (tone === 'neutral') return p.inkSecondary;

  if (color === 'blue') return p.slateIndigo;
  if (color === 'green' || color === 'teal' || color === 'cyan') return p.tealSage;
  if (color === 'amber' || color === 'orange') return p.ochreSand;
  if (color === 'red' || color === 'pink') return p.terracotta;
  if (color === 'purple' || color === 'indigo') return p.iris;
  if (color === 'gray') return p.inkTertiary;
  return p.inkSecondary;
}

export function resolveV14CanvasStrokeHex(dark: boolean): string {
  return resolveV35Palette(dark).inkTertiary;
}

export function resolveV14CanvasInkHex(dark: boolean): string {
  return resolveV35Palette(dark).ink;
}

export function resolveV14SemanticWashHex(tone: string, color: string, dark: boolean): string {
  if (tone === 'positive' || color === 'green' || color === 'teal' || color === 'cyan') {
    return dark ? 'rgba(93,165,144,0.13)' : 'rgba(57,120,103,0.09)';
  }
  if (tone === 'caution' || color === 'amber' || color === 'orange') {
    return dark ? 'rgba(216,159,110,0.16)' : 'rgba(201,138,85,0.12)';
  }
  if (tone === 'danger' || color === 'red' || color === 'pink') {
    return dark ? 'rgba(220,134,113,0.16)' : 'rgba(191,101,80,0.12)';
  }
  if (tone === 'accent' || color === 'blue') {
    return dark ? 'rgba(114,154,209,0.16)' : 'rgba(59,99,153,0.12)';
  }
  if (color === 'purple' || color === 'indigo') {
    return dark ? 'rgba(156,146,212,0.16)' : 'rgba(109,98,166,0.12)';
  }
  return dark ? 'rgba(255,255,255,0.055)' : 'rgba(24,24,27,0.045)';
}

/** v3.5 cell_strip segment color: Seg 1 Muted Slate-Indigo, Seg 2 Warm Ochre-Sand (KV Cache), Seg 3+ Teal/Iris. */
export function resolveV14StripSegmentHex(
  index: number,
  tone: string,
  color: string,
  dark: boolean
): string {
  const p = resolveV35Palette(dark);
  if (tone || color) {
    if (color === 'blue' || tone === 'accent') return p.slateIndigo;
    if (color === 'amber' || color === 'orange' || tone === 'caution') return p.ochreSand;
    if (color === 'green' || color === 'teal' || color === 'cyan' || tone === 'positive') return p.tealSage;
    if (color === 'red' || color === 'pink' || tone === 'danger') return p.terracotta;
    if (color === 'purple' || color === 'indigo') return p.iris;
    if (color === 'gray' || tone === 'neutral') return p.inkTertiary;
  }
  if (index === 0) return p.slateIndigo;
  if (index === 1) return p.ochreSand;
  if (index === 2) return p.tealSage;
  return p.iris;
}

/**
 * v3.5 borderless flat tonal matrix_grid tile colors:
 * - Active tiles: Muted Slate-Indigo wash (8.5%-14.5% light / 12%-20% dark), readout #355786 / #98B8E3.
 * - Idle tiles: subtle borderless neutral wash with tertiary ink.
 */
export function resolveV14MatrixTileColors(
  active: boolean,
  index: number,
  total: number,
  dark: boolean
): V14MatrixTileColors {
  const p = resolveV35Palette(dark);
  if (!active) {
    return {
      backgroundHex: dark ? 'rgba(255,255,255,0.028)' : 'rgba(24,24,27,0.025)',
      labelHex: p.inkTertiary,
      valueHex: p.inkTertiary
    };
  }
  const denom = Math.max(1, total - 1);
  const ratio = Math.max(0, Math.min(1, index / denom));
  if (dark) {
    const alpha = 0.12 + ratio * 0.08; // 12%..20%
    return {
      backgroundHex: 'rgba(114,154,209,' + alpha.toFixed(3) + ')',
      labelHex: p.ink,
      valueHex: p.slateTileInk
    };
  }
  const alpha = 0.085 + ratio * 0.06; // 8.5%..14.5%
  return {
    backgroundHex: 'rgba(59,99,153,' + alpha.toFixed(3) + ')',
    labelHex: p.ink,
    valueHex: p.slateTileInk
  };
}

/**
 * v3.5 frameless editorial formula term colors:
 * - Numerator: Slate-Indigo formula ink (#33578A / #84A8DC), zero box
 * - Denominator: Ochre-Sand formula ink (#9F6634 / #E2B287), zero box
 * - Result: Botanical Teal-Sage formula ink (#2D6455 / #7AC0AB) on subtle 9%/13% borderless wash
 */
export function resolveV14FormulaTermColors(
  role: 'numerator' | 'denominator' | 'result' | 'inline',
  tone: string,
  color: string,
  dark: boolean
): V14FormulaTermColors {
  const p = resolveV35Palette(dark);
  if (role === 'result') {
    if (tone === 'danger' || color === 'red') {
      return {
        inkHex: p.terracotta,
        washHex: dark ? 'rgba(220,134,113,0.13)' : 'rgba(191,101,80,0.09)'
      };
    }
    return {
      inkHex: p.tealFormula,
      washHex: p.tealFormulaWash
    };
  }
  if (role === 'numerator') {
    if (color === 'amber' || color === 'orange' || tone === 'caution') {
      return { inkHex: p.ochreFormula, washHex: '' };
    }
    return { inkHex: p.slateFormula, washHex: '' };
  }
  if (role === 'denominator') {
    if (color === 'blue' || tone === 'accent') {
      return { inkHex: p.slateFormula, washHex: '' };
    }
    return { inkHex: p.ochreFormula, washHex: '' };
  }
  if (color === 'blue' || tone === 'accent') return { inkHex: p.slateFormula, washHex: '' };
  if (color === 'amber' || color === 'orange' || tone === 'caution') return { inkHex: p.ochreFormula, washHex: '' };
  if (color === 'green' || color === 'teal' || tone === 'positive') return { inkHex: p.tealFormula, washHex: '' };
  if (color === 'red' || tone === 'danger') return { inkHex: p.terracotta, washHex: '' };
  return { inkHex: p.ink, washHex: '' };
}

/**
 * v3.5 Canvas diagram paint resolution:
 * - Roofline fill bar (`rect` with blue/green/teal/positive/caution/accent): Muted Botanical Teal-Sage (#397867 / #5DA590)
 * - Roofline ridge tick (`line` with red/danger): Muted Terracotta (#BF6550 / #DC8671)
 * - Plain `Ridge 156` caption (`text` with gray/red): tertiary ink or Muted Terracotta (NO pink pill)
 */
export function resolveV14DiagramPaintHex(
  nodeKind: string,
  tone: string,
  color: string,
  dark: boolean
): string {
  const p = resolveV35Palette(dark);
  if (color === 'red' || tone === 'danger') return p.terracotta;
  if (color === 'gray' || tone === 'neutral') return p.inkTertiary;
  if (nodeKind === 'rect' && (
    color === 'blue' || color === 'green' || color === 'teal' ||
    tone === 'positive' || tone === 'caution' || tone === 'accent'
  )) {
    return p.tealSage;
  }
  return resolveV14SemanticHex(tone, color, dark);
}

function resolveCellItem(raw: Object, index: number, model: Record<string, Object>): ResolvedCellItem {
  const rec = asRecord(raw) || {};
  const id = textVal(rec, 'id', 'cell-' + String(index));
  const label = resolveBindableString(rec['label'], model, '');
  const value = resolveBindableString(rec['value'], model, '');
  const tone = resolveBindableTone(rec['tone'], model, '');
  const color = resolveBindableColor(rec['color'], model, '');
  const active = resolveBindableBoolean(rec['active'], model, false);
  const rawRatio = resolveBindableNumber(rec['width_ratio'], model, 0);
  const widthRatio = rawRatio > 0 ? Math.max(0.05, Math.min(1, rawRatio)) : 0;
  return {
    id: id,
    label: label,
    value: value,
    tone: tone,
    color: color,
    active: active,
    widthRatio: widthRatio
  };
}

export function resolveCellStrip(item: Record<string, Object>, model: Record<string, Object>): ResolvedCellStrip {
  const rawCells = asArray(item['cells']).slice(0, 64);
  const cells: ResolvedCellItem[] = [];
  for (let i = 0; i < rawCells.length; i++) {
    cells.push(resolveCellItem(rawCells[i], i, model));
  }
  return {
    title: resolveBindableString(item['title'], model, ''),
    caption: resolveBindableString(item['caption'], model, ''),
    cells: cells
  };
}

export function resolveMatrixGrid(item: Record<string, Object>, model: Record<string, Object>): ResolvedMatrixGrid {
  const rawCols = Math.trunc(numVal(item, 'columns', 1));
  const columns = Math.max(1, Math.min(16, rawCols));
  const rowLabels: string[] = [];
  const rawRowLabels = asArray(item['row_labels']).slice(0, 16);
  for (let i = 0; i < rawRowLabels.length; i++) {
    rowLabels.push(resolveBindableString(rawRowLabels[i], model, ''));
  }
  const colLabels: string[] = [];
  const rawColLabels = asArray(item['col_labels']).slice(0, 16);
  for (let i = 0; i < rawColLabels.length; i++) {
    colLabels.push(resolveBindableString(rawColLabels[i], model, ''));
  }
  const rawCells = asArray(item['cells']).slice(0, 256);
  const cells: ResolvedCellItem[] = [];
  for (let i = 0; i < rawCells.length; i++) {
    cells.push(resolveCellItem(rawCells[i], i, model));
  }
  return {
    title: resolveBindableString(item['title'], model, ''),
    columns: columns,
    rowLabels: rowLabels,
    colLabels: colLabels,
    cells: cells
  };
}

function parseStrokeDasharray(raw: string): number[] {
  const trimmed = (raw || '').trim();
  if (!trimmed || trimmed.length > 32 || !/^[0-9.,\s]+$/.test(trimmed)) return [];
  const parts = trimmed.split(/[\s,]+/);
  const out: number[] = [];
  for (let i = 0; i < parts.length && out.length < 8; i++) {
    const n = Number(parts[i]);
    if (Number.isFinite(n) && n >= 0 && n <= 64) out.push(n);
  }
  return out;
}

function resolveDiagramNodeList(
  rawNodes: Object[],
  model: Record<string, Object>,
  depth: number,
  counter: { count: number }
): ResolvedDiagramNode[] {
  if (depth > DIAGRAM_MAX_DEPTH) return [];
  const out: ResolvedDiagramNode[] = [];
  for (let i = 0; i < rawNodes.length && counter.count < DIAGRAM_MAX_NODES; i++) {
    const rec = asRecord(rawNodes[i]);
    if (!rec) continue;
    const kind = textVal(rec, 'kind');
    if (!DIAGRAM_KIND_SET.has(kind)) continue;
    counter.count++;
    const rawD = textVal(rec, 'd');
    const safeD = rawD.length <= DIAGRAM_MAX_PATH_LEN ? rawD : '';
    const anchor = textVal(rec, 'text_anchor', 'start');
    const safeAnchor = anchor === 'middle' || anchor === 'end' ? anchor : 'start';
    const rawOpacity = resolveBindableNumber(rec['opacity'], model, 1);
    const opacity = Math.max(0, Math.min(1, rawOpacity));
    const rawFillOpacity = resolveBindableNumber(rec['fill_opacity'], model, 1);
    const fillOpacity = Math.max(0, Math.min(1, rawFillOpacity));
    const rawStrokeW = resolveBindableNumber(rec['stroke_width'], model, 1.5);
    const strokeWidth = Math.max(0, Math.min(32, rawStrokeW));
    const strokeDasharray = parseStrokeDasharray(textVal(rec, 'stroke_dasharray', ''));
    const rawFontSize = resolveBindableNumber(rec['font_size'], model, 10.5);
    const fontSize = Math.max(8, Math.min(20, rawFontSize));
    const rawWeight = rec['font_weight'];
    const weightStr = rawWeight !== undefined && rawWeight !== null ? String(rawWeight) : '';
    const fontWeight = (weightStr === '400' || weightStr === '500' || weightStr === '600' ||
      weightStr === 'normal' || weightStr === 'medium' || weightStr === 'semibold') ? weightStr : 'normal';
    const fontFamily = textVal(rec, 'font_family', '') === 'mono' ? 'monospace' : 'sans-serif';
    const children = kind === 'group'
      ? resolveDiagramNodeList(asArray(rec['children']).slice(0, 64), model, depth + 1, counter)
      : [];
    out.push({
      kind: kind,
      x: resolveBindableNumber(rec['x'], model, 0),
      y: resolveBindableNumber(rec['y'], model, 0),
      x2: resolveBindableNumber(rec['x2'], model, 0),
      y2: resolveBindableNumber(rec['y2'], model, 0),
      w: Math.max(0, resolveBindableNumber(rec['w'], model, 0)),
      h: Math.max(0, resolveBindableNumber(rec['h'], model, 0)),
      r: Math.max(0, resolveBindableNumber(rec['r'], model, 0)),
      rx: Math.max(0, resolveBindableNumber(rec['rx'], model, 0)),
      d: safeD,
      text: resolveBindableString(rec['text'], model, ''),
      textAnchor: safeAnchor,
      fillTone: resolveBindableTone(rec['fill_tone'], model, ''),
      fillColor: resolveBindableColor(rec['fill_color'], model, ''),
      fillOpacity: fillOpacity,
      strokeTone: resolveBindableTone(rec['stroke_tone'], model, ''),
      strokeColor: resolveBindableColor(rec['stroke_color'], model, ''),
      strokeWidth: strokeWidth,
      strokeDasharray: strokeDasharray,
      fontSize: fontSize,
      fontWeight: fontWeight,
      fontFamily: fontFamily,
      opacity: opacity,
      children: children
    });
  }
  return out;
}

export function resolveDiagram(item: Record<string, Object>, model: Record<string, Object>): ResolvedDiagram {
  const vb = asArray(item['view_box']);
  const x = vb.length === 4 && typeof vb[0] === 'number' && Number.isFinite(vb[0] as number) ? vb[0] as number : 0;
  const y = vb.length === 4 && typeof vb[1] === 'number' && Number.isFinite(vb[1] as number) ? vb[1] as number : 0;
  const rawW = vb.length === 4 && typeof vb[2] === 'number' && Number.isFinite(vb[2] as number) ? vb[2] as number : 320;
  const rawH = vb.length === 4 && typeof vb[3] === 'number' && Number.isFinite(vb[3] as number) ? vb[3] as number : 120;
  const w = rawW > 0 ? rawW : 320;
  const h = rawH > 0 ? rawH : 120;
  const aspect = textVal(item, 'aspect', '');
  let aspectRatio = w / h;
  if (aspect === 'square') aspectRatio = 1;
  else if (aspect === 'wide') aspectRatio = Math.max(16 / 9, w / h);
  else if (aspect === 'portrait') aspectRatio = 3 / 4;
  else if (aspect === 'landscape') aspectRatio = 4 / 3;
  const counter = { count: 0 };
  const nodes = resolveDiagramNodeList(asArray(item['nodes']).slice(0, DIAGRAM_MAX_NODES), model, 1, counter);
  return {
    title: resolveBindableString(item['title'], model, ''),
    alt: textVal(item, 'alt', ''),
    viewBoxX: x,
    viewBoxY: y,
    viewBoxW: w,
    viewBoxH: h,
    aspectRatio: Math.max(0.5, Math.min(6, aspectRatio)),
    nodes: nodes
  };
}

const SAFE_SVG_PATH_RE: RegExp = /^[MmLlHhVvCcSsQqTtAaZz0-9eE.,+\-\s]+$/;
const SVG_PATH_COMMANDS: string = 'MmLlHhVvCcSsQqTtAaZz';

interface ParsedSvgNumber {
  readonly value: number;
  readonly next: number;
}

function isSvgSeparator(ch: string): boolean {
  return ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n' || ch === '\f' || ch === ',';
}

function isAsciiDigit(ch: string): boolean {
  return ch >= '0' && ch <= '9';
}

function readSvgNumber(d: string, start: number): ParsedSvgNumber | undefined {
  const len = d.length;
  let i = start;
  if (i < len && (d[i] === '+' || d[i] === '-')) i++;
  let digits = 0;
  while (i < len && isAsciiDigit(d[i])) {
    i++;
    digits++;
  }
  if (i < len && d[i] === '.') {
    i++;
    while (i < len && isAsciiDigit(d[i])) {
      i++;
      digits++;
    }
  }
  if (digits === 0) return undefined;
  if (i < len && (d[i] === 'e' || d[i] === 'E')) {
    i++;
    if (i < len && (d[i] === '+' || d[i] === '-')) i++;
    let expDigits = 0;
    while (i < len && isAsciiDigit(d[i])) {
      i++;
      expDigits++;
    }
    if (expDigits === 0) return undefined;
  }
  const value = Number(d.slice(start, i));
  if (!Number.isFinite(value)) return undefined;
  return { value: value, next: i };
}

/**
 * Parses SVG 1.1 path `d` commands (`M/m`, `L/l`, `H/h`, `V/v`, `C/c`, `S/s`, `Q/q`, `T/t`, `A/a`, `Z/z`)
 * strictly (including compact single-bit `A`/`a` arc flags) for deterministic ArkUI Canvas 2D drawing.
 * Returns `[]` if `d` contains disallowed characters or malformed syntax.
 */
export function parseSafeSvgPath(d: string): SvgPathCommand[] {
  if (!d || d.length > DIAGRAM_MAX_PATH_LEN || !SAFE_SVG_PATH_RE.test(d)) return [];
  const commands: SvgPathCommand[] = [];
  const len = d.length;
  let currentCmd = '';
  let currentArgs: number[] = [];
  let i = 0;
  while (i < len) {
    while (i < len && isSvgSeparator(d[i])) i++;
    if (i >= len) break;
    const ch = d[i];
    if (SVG_PATH_COMMANDS.indexOf(ch) >= 0) {
      if (currentCmd) {
        commands.push({ cmd: currentCmd, args: currentArgs });
      }
      currentCmd = ch;
      currentArgs = [];
      i++;
      continue;
    }
    if (!currentCmd || currentCmd === 'Z' || currentCmd === 'z') return [];
    if ((currentCmd === 'A' || currentCmd === 'a') && (currentArgs.length % 7 === 3 || currentArgs.length % 7 === 4)) {
      if (ch !== '0' && ch !== '1') return [];
      currentArgs.push(ch === '1' ? 1 : 0);
      i++;
      continue;
    }
    const parsed = readSvgNumber(d, i);
    if (!parsed) return [];
    currentArgs.push(parsed.value);
    i = parsed.next;
  }
  if (currentCmd) {
    commands.push({ cmd: currentCmd, args: currentArgs });
  }
  return commands;
}

function svgVectorAngle(ux: number, uy: number, vx: number, vy: number): number {
  const dot = ux * vx + uy * vy;
  const denom = Math.sqrt((ux * ux + uy * uy) * (vx * vx + vy * vy));
  const ratio = denom > 0 ? Math.max(-1, Math.min(1, dot / denom)) : 1;
  const sign = (ux * vy - uy * vx) < 0 ? -1 : 1;
  return sign * Math.acos(ratio);
}

/**
 * Converts an SVG 1.1 elliptical arc (`A`/`a`) into cubic Bezier Canvas 2D segments
 * per W3C SVG 1.1 Implementation Notes F.6.5/F.6.6 (or `lineTo` when a radius is 0).
 */
function appendSvgArcSegments(
  x1: number,
  y1: number,
  rawRx: number,
  rawRy: number,
  phiDeg: number,
  largeArc: boolean,
  sweep: boolean,
  x2: number,
  y2: number,
  out: SvgPathSegment[]
): void {
  if (x1 === x2 && y1 === y2) return;
  let rx = Math.abs(rawRx);
  let ry = Math.abs(rawRy);
  if (rx === 0 || ry === 0) {
    out.push({ op: 'lineTo', args: [x2, y2] });
    return;
  }
  const phi = (phiDeg % 360) * Math.PI / 180;
  const cosPhi = Math.cos(phi);
  const sinPhi = Math.sin(phi);
  const dx2 = (x1 - x2) / 2;
  const dy2 = (y1 - y2) / 2;
  const x1p = cosPhi * dx2 + sinPhi * dy2;
  const y1p = -sinPhi * dx2 + cosPhi * dy2;

  const x1pSq = x1p * x1p;
  const y1pSq = y1p * y1p;
  const rxSq0 = rx * rx;
  const rySq0 = ry * ry;
  if (!Number.isFinite(rxSq0) || !Number.isFinite(rySq0) || !Number.isFinite(x1pSq) || !Number.isFinite(y1pSq)) {
    out.push({ op: 'lineTo', args: [x2, y2] });
    return;
  }
  const lambda = x1pSq / rxSq0 + y1pSq / rySq0;
  if (lambda > 1) {
    const scale = Math.sqrt(lambda);
    rx *= scale;
    ry *= scale;
  }

  const rxSq = rx * rx;
  const rySq = ry * ry;
  const prodSq = rxSq * rySq;
  const den = rxSq * y1pSq + rySq * x1pSq;
  if (den === 0 || !Number.isFinite(prodSq) || !Number.isFinite(den)) {
    out.push({ op: 'lineTo', args: [x2, y2] });
    return;
  }
  const num = Math.max(0, prodSq - rxSq * y1pSq - rySq * x1pSq);
  const coef = (largeArc === sweep ? -1 : 1) * Math.sqrt(num / den);
  const cxp = coef * (rx * y1p) / ry;
  const cyp = coef * -(ry * x1p) / rx;

  const arcCx = cosPhi * cxp - sinPhi * cyp + (x1 + x2) / 2;
  const arcCy = sinPhi * cxp + cosPhi * cyp + (y1 + y2) / 2;

  const ux = (x1p - cxp) / rx;
  const uy = (y1p - cyp) / ry;
  const vx = (-x1p - cxp) / rx;
  const vy = (-y1p - cyp) / ry;
  const theta1 = svgVectorAngle(1, 0, ux, uy);
  let dTheta = svgVectorAngle(ux, uy, vx, vy);
  if (!sweep && dTheta > 0) dTheta -= 2 * Math.PI;
  else if (sweep && dTheta < 0) dTheta += 2 * Math.PI;

  const segs = Math.max(1, Math.min(4, Math.ceil(Math.abs(dTheta) / (Math.PI / 2))));
  const delta = dTheta / segs;
  const alpha = (4 / 3) * Math.tan(delta / 4);
  for (let s = 0; s < segs; s++) {
    const t1 = theta1 + s * delta;
    const t2 = t1 + delta;
    const cos1 = Math.cos(t1);
    const sin1 = Math.sin(t1);
    const cos2 = Math.cos(t2);
    const sin2 = Math.sin(t2);
    const e1x = cos1 - alpha * sin1;
    const e1y = sin1 + alpha * cos1;
    const e2x = cos2 + alpha * sin2;
    const e2y = sin2 - alpha * cos2;
    const c1x = cosPhi * (rx * e1x) - sinPhi * (ry * e1y) + arcCx;
    const c1y = sinPhi * (rx * e1x) + cosPhi * (ry * e1y) + arcCy;
    const c2x = cosPhi * (rx * e2x) - sinPhi * (ry * e2y) + arcCx;
    const c2y = sinPhi * (rx * e2x) + cosPhi * (ry * e2y) + arcCy;
    const endX = s === segs - 1 ? x2 : cosPhi * (rx * cos2) - sinPhi * (ry * sin2) + arcCx;
    const endY = s === segs - 1 ? y2 : sinPhi * (rx * cos2) + cosPhi * (ry * sin2) + arcCy;
    if (Number.isFinite(c1x) && Number.isFinite(c1y) && Number.isFinite(c2x) && Number.isFinite(c2y) &&
      Number.isFinite(endX) && Number.isFinite(endY)) {
      out.push({ op: 'bezierCurveTo', args: [c1x, c1y, c2x, c2y, endX, endY] });
    }
  }
}

/**
 * Expands parsed SVG path commands into absolute Canvas 2D path operations per the SVG Path spec:
 * - `M`/`m`: first coordinate pair emits `moveTo`; subsequent pairs emit implicit `L`/`l` (`lineTo`).
 * - `L`/`l`: consumes all coordinate pairs (2 args per step).
 * - `H`/`h` and `V`/`v`: consumes each coordinate individually (1 arg per step).
 * - `Q`/`q` and `T`/`t`: quadratic and smooth reflected quadratic curves (4 / 2 args per step).
 * - `C`/`c` and `S`/`s`: cubic and smooth reflected cubic Bezier curves (6 / 4 args per step).
 * - `A`/`a`: elliptical arcs expanded into cubic Bezier segments (7 args per step).
 * - `Z`/`z`: emits `closePath` and resets the current point to the active subpath start.
 */
export function expandSvgPathSegments(commands: SvgPathCommand[]): SvgPathSegment[] {
  const out: SvgPathSegment[] = [];
  let cx = 0;
  let cy = 0;
  let sx = 0;
  let sy = 0;
  let lastCtrlX = 0;
  let lastCtrlY = 0;
  let lastCmd = '';
  for (let i = 0; i < commands.length; i++) {
    const c = commands[i];
    const a = c.args;
    if ((c.cmd === 'M' || c.cmd === 'm') && a.length >= 2) {
      const rel = c.cmd === 'm';
      cx = rel ? cx + a[0] : a[0];
      cy = rel ? cy + a[1] : a[1];
      sx = cx;
      sy = cy;
      out.push({ op: 'moveTo', args: [cx, cy] });
      lastCmd = c.cmd;
      for (let k = 2; k + 1 < a.length; k += 2) {
        cx = rel ? cx + a[k] : a[k];
        cy = rel ? cy + a[k + 1] : a[k + 1];
        out.push({ op: 'lineTo', args: [cx, cy] });
        lastCmd = rel ? 'l' : 'L';
      }
    } else if ((c.cmd === 'L' || c.cmd === 'l') && a.length >= 2) {
      const rel = c.cmd === 'l';
      for (let k = 0; k + 1 < a.length; k += 2) {
        cx = rel ? cx + a[k] : a[k];
        cy = rel ? cy + a[k + 1] : a[k + 1];
        out.push({ op: 'lineTo', args: [cx, cy] });
        lastCmd = c.cmd;
      }
    } else if ((c.cmd === 'H' || c.cmd === 'h') && a.length >= 1) {
      const rel = c.cmd === 'h';
      for (let k = 0; k < a.length; k++) {
        cx = rel ? cx + a[k] : a[k];
        out.push({ op: 'lineTo', args: [cx, cy] });
        lastCmd = c.cmd;
      }
    } else if ((c.cmd === 'V' || c.cmd === 'v') && a.length >= 1) {
      const rel = c.cmd === 'v';
      for (let k = 0; k < a.length; k++) {
        cy = rel ? cy + a[k] : a[k];
        out.push({ op: 'lineTo', args: [cx, cy] });
        lastCmd = c.cmd;
      }
    } else if ((c.cmd === 'Q' || c.cmd === 'q') && a.length >= 4) {
      const rel = c.cmd === 'q';
      for (let k = 0; k + 3 < a.length; k += 4) {
        const qx = rel ? cx + a[k] : a[k];
        const qy = rel ? cy + a[k + 1] : a[k + 1];
        cx = rel ? cx + a[k + 2] : a[k + 2];
        cy = rel ? cy + a[k + 3] : a[k + 3];
        out.push({ op: 'quadraticCurveTo', args: [qx, qy, cx, cy] });
        lastCtrlX = qx;
        lastCtrlY = qy;
        lastCmd = c.cmd;
      }
    } else if ((c.cmd === 'T' || c.cmd === 't') && a.length >= 2) {
      const rel = c.cmd === 't';
      for (let k = 0; k + 1 < a.length; k += 2) {
        const hasPrevQuad = lastCmd === 'Q' || lastCmd === 'q' || lastCmd === 'T' || lastCmd === 't';
        const qx = hasPrevQuad ? 2 * cx - lastCtrlX : cx;
        const qy = hasPrevQuad ? 2 * cy - lastCtrlY : cy;
        cx = rel ? cx + a[k] : a[k];
        cy = rel ? cy + a[k + 1] : a[k + 1];
        out.push({ op: 'quadraticCurveTo', args: [qx, qy, cx, cy] });
        lastCtrlX = qx;
        lastCtrlY = qy;
        lastCmd = c.cmd;
      }
    } else if ((c.cmd === 'C' || c.cmd === 'c') && a.length >= 6) {
      const rel = c.cmd === 'c';
      for (let k = 0; k + 5 < a.length; k += 6) {
        const x1 = rel ? cx + a[k] : a[k];
        const y1 = rel ? cy + a[k + 1] : a[k + 1];
        const x2 = rel ? cx + a[k + 2] : a[k + 2];
        const y2 = rel ? cy + a[k + 3] : a[k + 3];
        cx = rel ? cx + a[k + 4] : a[k + 4];
        cy = rel ? cy + a[k + 5] : a[k + 5];
        out.push({ op: 'bezierCurveTo', args: [x1, y1, x2, y2, cx, cy] });
        lastCtrlX = x2;
        lastCtrlY = y2;
        lastCmd = c.cmd;
      }
    } else if ((c.cmd === 'S' || c.cmd === 's') && a.length >= 4) {
      const rel = c.cmd === 's';
      for (let k = 0; k + 3 < a.length; k += 4) {
        const hasPrevCubic = lastCmd === 'C' || lastCmd === 'c' || lastCmd === 'S' || lastCmd === 's';
        const x1 = hasPrevCubic ? 2 * cx - lastCtrlX : cx;
        const y1 = hasPrevCubic ? 2 * cy - lastCtrlY : cy;
        const x2 = rel ? cx + a[k] : a[k];
        const y2 = rel ? cy + a[k + 1] : a[k + 1];
        cx = rel ? cx + a[k + 2] : a[k + 2];
        cy = rel ? cy + a[k + 3] : a[k + 3];
        out.push({ op: 'bezierCurveTo', args: [x1, y1, x2, y2, cx, cy] });
        lastCtrlX = x2;
        lastCtrlY = y2;
        lastCmd = c.cmd;
      }
    } else if ((c.cmd === 'A' || c.cmd === 'a') && a.length >= 7) {
      const rel = c.cmd === 'a';
      for (let k = 0; k + 6 < a.length; k += 7) {
        const nx = rel ? cx + a[k + 5] : a[k + 5];
        const ny = rel ? cy + a[k + 6] : a[k + 6];
        appendSvgArcSegments(cx, cy, a[k], a[k + 1], a[k + 2], a[k + 3] !== 0, a[k + 4] !== 0, nx, ny, out);
        cx = nx;
        cy = ny;
        lastCmd = c.cmd;
      }
    } else if (c.cmd === 'Z' || c.cmd === 'z') {
      out.push({ op: 'closePath', args: [] });
      cx = sx;
      cy = sy;
      lastCmd = c.cmd;
    } else {
      lastCmd = '';
    }
  }
  return out;
}

const FORMULA_ALLOWED_KINDS: Set<string> = new Set<string>(['symbol', 'op', 'value', 'fraction', 'group']);

function resolveFormulaTerms(rawTerms: Object[], model: Record<string, Object>, depth: number): ResolvedFormulaTerm[] {
  if (depth > 6) return [];
  const out: ResolvedFormulaTerm[] = [];
  for (let i = 0; i < rawTerms.length; i++) {
    const rec = asRecord(rawTerms[i]);
    if (!rec) continue;
    const kind = textVal(rec, 'kind');
    if (!FORMULA_ALLOWED_KINDS.has(kind)) continue;
    out.push({
      kind: kind,
      text: resolveBindableString(rec['text'], model, ''),
      sub: resolveBindableString(rec['sub'], model, ''),
      sup: resolveBindableString(rec['sup'], model, ''),
      tone: resolveBindableTone(rec['tone'], model, ''),
      color: resolveBindableColor(rec['color'], model, ''),
      num: kind === 'fraction' ? resolveFormulaTerms(asArray(rec['num']).slice(0, 16), model, depth + 1) : [],
      den: kind === 'fraction' ? resolveFormulaTerms(asArray(rec['den']).slice(0, 16), model, depth + 1) : [],
      children: kind === 'group' ? resolveFormulaTerms(asArray(rec['children']).slice(0, 16), model, depth + 1) : []
    });
  }
  return out;
}

export function resolveFormula(item: Record<string, Object>, model: Record<string, Object>): ResolvedFormula {
  return {
    title: resolveBindableString(item['title'], model, ''),
    caption: resolveBindableString(item['caption'], model, ''),
    terms: resolveFormulaTerms(asArray(item['terms']).slice(0, 32), model, 1)
  };
}

export function resolveControlBar(item: Record<string, Object>): ResolvedControlBar | undefined {
  const kind = textVal(item, 'kind');
  const bind = textVal(item, 'bind');
  if (!bind || (kind !== 'pills' && kind !== 'slider')) return undefined;
  const rawOptions = asArray(item['options']).slice(0, 8);
  const options: ResolvedControlBarOption[] = [];
  for (let i = 0; i < rawOptions.length; i++) {
    const rec = asRecord(rawOptions[i]);
    if (!rec) continue;
    const label = textVal(rec, 'label');
    const rawVal = rec['value'];
    if (!label) continue;
    if (typeof rawVal === 'string' || typeof rawVal === 'boolean' ||
      (typeof rawVal === 'number' && Number.isFinite(rawVal as number))) {
      options.push({ label: label, value: rawVal as string | number | boolean });
    }
  }
  const min = numVal(item, 'min', 0);
  const max = numVal(item, 'max', 100);
  const rawStep = numVal(item, 'step', 1);
  const step = rawStep > 0 ? rawStep : 1;
  return {
    kind: kind as 'pills' | 'slider',
    label: textVal(item, 'label', ''),
    bind: bind,
    options: options,
    min: min,
    max: max > min ? max : min + step,
    step: step,
    unit: textVal(item, 'unit', '')
  };
}
