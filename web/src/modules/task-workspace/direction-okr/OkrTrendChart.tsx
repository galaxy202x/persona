// Minimal SVG trend line for measured OKR values. It uses only Persona semantic tokens and never invents points
// for missing observations.
import { useMemo, useState } from "react";
import { t } from "../../../i18n";
import type { OkrMetricSpec } from "../api";
import { formatOkrValue, type OkrTrendPoint } from "./okr-model";

export interface OkrTrendChartProps {
  metric: OkrMetricSpec;
  points: readonly OkrTrendPoint[];
  stale?: boolean;
}

const VIEW_W = 760;
const VIEW_H = 196;
const PAD_L = 58;
const PAD_R = 22;
const PAD_T = 22;
const PAD_B = 28;
const PLOT_W = VIEW_W - PAD_L - PAD_R;
const PLOT_H = VIEW_H - PAD_T - PAD_B;

export function OkrTrendChart({ metric, points, stale = false }: OkrTrendChartProps) {
  const [activeId, setActiveId] = useState<string | null>(null);

  const geometry = useMemo(() => {
    if (points.length === 0) return null;
    const values = points.map((point) => point.value);
    let minVal = Math.min(...values);
    let maxVal = Math.max(...values);
    if (Math.abs(maxVal - minVal) < 1e-6) {
      const pad = Math.max(1, Math.abs(minVal) * 0.15);
      minVal -= pad;
      maxVal += pad;
    } else {
      const margin = (maxVal - minVal) * 0.12;
      minVal -= margin;
      maxVal += margin;
    }
    const toX = (index: number) =>
      points.length <= 1 ? PAD_L + PLOT_W / 2 : PAD_L + (index / (points.length - 1)) * PLOT_W;
    const toY = (value: number) => PAD_T + ((maxVal - value) / (maxVal - minVal)) * PLOT_H;
    const coords = points.map((point, index) => ({ point, x: toX(index), y: toY(point.value) }));
    const line = coords.map((c, index) => `${index === 0 ? "M" : "L"}${c.x.toFixed(2)},${c.y.toFixed(2)}`).join(" ");
    const area = `${line} L${coords[coords.length - 1]!.x.toFixed(2)},${(PAD_T + PLOT_H).toFixed(2)} L${coords[0]!.x.toFixed(2)},${(PAD_T + PLOT_H).toFixed(2)} Z`;
    const yTicks = [0, 0.25, 0.5, 0.75, 1].map((ratio) => {
      const value = maxVal - (maxVal - minVal) * ratio;
      return { y: toY(value), label: formatOkrValue(value, metric.unit) };
    });
    return { coords, line, area, yTicks };
  }, [points, metric.unit]);

  if (!geometry) {
    return (
      <div className="tw-okr-chart-empty" data-testid="tw-okr-trend-empty">
        {t("task-workspace.okr_chart_no_points")}
      </div>
    );
  }

  const active = geometry.coords.find((coordinate) => coordinate.point.id === activeId) ?? null;

  return (
    <div className="tw-okr-chart-wrap" data-stale={stale ? "true" : "false"} data-testid="tw-okr-trend-chart">
      <svg
        className="tw-okr-chart-svg"
        viewBox={`0 0 ${VIEW_W} ${VIEW_H}`}
        role="img"
        aria-label={t("task-workspace.okr_chart_label", { title: metric.title })}
      >
        {geometry.yTicks.map((tick, index) => (
          <g key={index}>
            <line className="tw-okr-chart-grid" x1={PAD_L} x2={VIEW_W - PAD_R} y1={tick.y} y2={tick.y} />
            <text className="tw-okr-chart-axis" x={PAD_L - 8} y={tick.y + 4} textAnchor="end">
              {tick.label}
            </text>
          </g>
        ))}
        <path className="tw-okr-chart-area" d={geometry.area} />
        <path className="tw-okr-chart-line" d={geometry.line} fill="none" />
        {geometry.coords.map((coordinate) => (
          <circle
            key={coordinate.point.id}
            className="tw-okr-chart-dot"
            cx={coordinate.x}
            cy={coordinate.y}
            r={3.5}
            tabIndex={0}
            onMouseEnter={() => setActiveId(coordinate.point.id)}
            onMouseLeave={() => setActiveId(null)}
            onFocus={() => setActiveId(coordinate.point.id)}
            onBlur={() => setActiveId(null)}
            aria-label={`${coordinate.point.label}: ${formatOkrValue(coordinate.point.value, metric.unit)}`}
          />
        ))}
        {active && (
          <text className="tw-okr-chart-axis" x={active.x} y={Math.max(PAD_T, active.y - 10)} textAnchor="middle">
            {formatOkrValue(active.point.value, metric.unit)}
          </text>
        )}
      </svg>
    </div>
  );
}
