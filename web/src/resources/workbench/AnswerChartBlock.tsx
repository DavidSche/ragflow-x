/**
 * Declarative JSON chart block for assistant answers.
 *
 * The fence body is data only: a strict whitelist schema admits bar/line/area/
 * pie charts with bounded labels and numeric series. No code, SVG or HTML is
 * evaluated or injected. Invalid or oversized specs fall back to a readable
 * error with the original source.
 */
import { Component, type ErrorInfo, type ReactNode } from "react";
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  Legend,
  Line,
  LineChart,
  Pie,
  PieChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";

export type ChartKind = "bar" | "line" | "area" | "pie";

export interface ChartSeries {
  name?: string;
  data: number[];
}

export interface ChartSpec {
  type: ChartKind;
  title?: string;
  labels: string[];
  series: ChartSeries[];
}

const MAX_TITLE = 120;
const MAX_LABEL = 80;
const MAX_LABELS = 40;
const MAX_SERIES = 6;
const MAX_NAME = 60;
const TOP_KEYS = new Set(["type", "title", "labels", "datasets", "series"]);
const SERIES_KEYS = new Set(["name", "data"]);

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function rejectUnknownKeys(value: Record<string, unknown>, allowed: Set<string>, where: string): string | null {
  for (const key of Object.keys(value)) {
    if (!allowed.has(key)) return `${where} 包含不允许的字段 "${key}"`;
  }
  return null;
}

export function parseChartSpec(raw: string): { ok: true; spec: ChartSpec } | { ok: false; error: string } {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return { ok: false, error: "图表配置不是合法的 JSON" };
  }
  if (!isRecord(parsed)) return { ok: false, error: "图表配置必须是 JSON 对象" };
  const unknown = rejectUnknownKeys(parsed, TOP_KEYS, "图表配置");
  if (unknown) return { ok: false, error: unknown };
  if (parsed.datasets !== undefined && parsed.series !== undefined) {
    return { ok: false, error: "图表配置不能同时包含 datasets 与 series" };
  }
  const type = parsed.type;
  if (type !== "bar" && type !== "line" && type !== "area" && type !== "pie") {
    return { ok: false, error: "图表类型只允许 bar、line、area 或 pie" };
  }
  let title: string | undefined;
  if (parsed.title !== undefined) {
    if (typeof parsed.title !== "string") return { ok: false, error: "图表标题必须是字符串" };
    if (parsed.title.length > MAX_TITLE) return { ok: false, error: `图表标题不能超过 ${MAX_TITLE} 个字符` };
    title = parsed.title;
  }
  if (!Array.isArray(parsed.labels) || parsed.labels.length === 0) {
    return { ok: false, error: "labels 必须是非空字符串数组" };
  }
  if (parsed.labels.length > MAX_LABELS) {
    return { ok: false, error: `labels 不能超过 ${MAX_LABELS} 项` };
  }
  const labels: string[] = [];
  for (const label of parsed.labels) {
    if (typeof label !== "string") return { ok: false, error: "labels 只能包含字符串" };
    if (label.length > MAX_LABEL) return { ok: false, error: `label 不能超过 ${MAX_LABEL} 个字符` };
    labels.push(label);
  }
  const rawSeries = parsed.series ?? parsed.datasets;
  if (!Array.isArray(rawSeries) || rawSeries.length === 0) {
    return { ok: false, error: "图表至少需要一个数据系列" };
  }
  if (rawSeries.length > MAX_SERIES) {
    return { ok: false, error: `数据系列不能超过 ${MAX_SERIES} 个` };
  }
  const series: ChartSeries[] = [];
  for (let index = 0; index < rawSeries.length; index++) {
    const item = rawSeries[index];
    if (!isRecord(item)) return { ok: false, error: `第 ${index + 1} 个数据系列必须是对象` };
    const seriesUnknown = rejectUnknownKeys(item, SERIES_KEYS, `第 ${index + 1} 个数据系列`);
    if (seriesUnknown) return { ok: false, error: seriesUnknown };
    let name: string | undefined;
    if (item.name !== undefined) {
      if (typeof item.name !== "string") return { ok: false, error: "系列名称必须是字符串" };
      if (item.name.length > MAX_NAME) return { ok: false, error: `系列名称不能超过 ${MAX_NAME} 个字符` };
      name = item.name;
    }
    if (!Array.isArray(item.data)) return { ok: false, error: `第 ${index + 1} 个数据系列缺少数值数组 data` };
    if (item.data.length !== labels.length) {
      return { ok: false, error: `第 ${index + 1} 个数据系列的长度必须与 labels 一致` };
    }
    const data: number[] = [];
    for (const point of item.data) {
      if (typeof point !== "number" || !Number.isFinite(point)) {
        return { ok: false, error: "data 只能包含有限数值" };
      }
      data.push(point);
    }
    series.push({ name, data });
  }
  if (type === "pie" && series.length !== 1) {
    return { ok: false, error: "pie 图表只支持一个数据系列" };
  }
  return { ok: true, spec: { type, title, labels, series } };
}

class ChartErrorBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() {
    return { failed: true };
  }
  componentDidCatch(_error: Error, _info: ErrorInfo) {
    // Rendering failure is handled by the fallback below; no logging of chart
    // payloads, which may contain answer data.
  }
  render() {
    if (this.state.failed) {
      return <p className="text-xs text-destructive">图表渲染失败</p>;
    }
    return this.props.children;
  }
}

const COLORS = ["#2563eb", "#16a34a", "#d97706", "#dc2626", "#7c3aed", "#0891b2"];

function ChartView({ spec }: { spec: ChartSpec }) {
  const rows = spec.labels.map((label, index) => {
    const row: Record<string, string | number> = { label };
    spec.series.forEach((item, seriesIndex) => {
      row[`s${seriesIndex}`] = item.data[index];
    });
    return row;
  });
  const seriesName = (item: ChartSeries, index: number) => item.name || `系列 ${index + 1}`;

  if (spec.type === "pie") {
    const data = spec.labels.map((name, index) => ({ name, value: spec.series[0].data[index] }));
    return (
      <ResponsiveContainer width="100%" height={260}>
        <PieChart>
          <Pie data={data} dataKey="value" nameKey="name" outerRadius={90} label />
          <Tooltip />
          <Legend />
        </PieChart>
      </ResponsiveContainer>
    );
  }

  if (spec.type === "line" || spec.type === "area") {
    const Chart = spec.type === "line" ? LineChart : AreaChart;
    return (
      <ResponsiveContainer width="100%" height={260}>
        <Chart data={rows}>
          <CartesianGrid strokeDasharray="3 3" />
          <XAxis dataKey="label" />
          <YAxis />
          <Tooltip />
          <Legend />
          {spec.series.map((item, index) =>
            spec.type === "line" ? (
              <Line key={index} type="monotone" dataKey={`s${index}`} name={seriesName(item, index)} stroke={COLORS[index % COLORS.length]} />
            ) : (
              <Area key={index} type="monotone" dataKey={`s${index}`} name={seriesName(item, index)} stroke={COLORS[index % COLORS.length]} fill={COLORS[index % COLORS.length]} fillOpacity={0.2} />
            ),
          )}
        </Chart>
      </ResponsiveContainer>
    );
  }

  return (
    <ResponsiveContainer width="100%" height={260}>
      <BarChart data={rows}>
        <CartesianGrid strokeDasharray="3 3" />
        <XAxis dataKey="label" />
        <YAxis />
        <Tooltip />
        <Legend />
        {spec.series.map((item, index) => (
          <Bar key={index} dataKey={`s${index}`} name={seriesName(item, index)} fill={COLORS[index % COLORS.length]} />
        ))}
      </BarChart>
    </ResponsiveContainer>
  );
}

export function AnswerChartBlock({ code }: { code: string }) {
  const parsed = parseChartSpec(code);
  if (!parsed.ok) {
    return (
      <div className="my-2 overflow-x-auto rounded-md border bg-muted/40 p-3">
        <p className="text-xs text-destructive">图表配置无效：{parsed.error}</p>
        <pre className="mt-2 whitespace-pre-wrap text-xs">{code}</pre>
      </div>
    );
  }
  return (
    <figure className="my-2 rounded-md border bg-background p-2">
      {parsed.spec.title ? <figcaption className="mb-1 text-sm font-medium">{parsed.spec.title}</figcaption> : null}
      <ChartErrorBoundary>
        <ChartView spec={parsed.spec} />
      </ChartErrorBoundary>
    </figure>
  );
}
