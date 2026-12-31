// ScenarioID: SC-WORKBENCH-001
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { AnswerChartBlock, parseChartSpec } from "./AnswerChartBlock";

describe("AnswerChartBlock schema", () => {
  it("accepts a declarative chart spec", () => {
    const parsed = parseChartSpec(JSON.stringify({ type: "line", title: "趋势", labels: ["a"], series: [{ data: [1] }] }));
    expect(parsed.ok).toBe(true);
  });

  it("rejects unknown fields, SVG payloads and mismatched series", () => {
    expect(parseChartSpec(JSON.stringify({ type: "bar", labels: ["a"], series: [{ data: [1] }], script: "x" })).ok).toBe(false);
    expect(parseChartSpec("<svg></svg>").ok).toBe(false);
    expect(parseChartSpec(JSON.stringify({ type: "bar", labels: ["a", "b"], series: [{ data: [1] }] })).ok).toBe(false);
    expect(parseChartSpec(JSON.stringify({ type: "pie", labels: ["a"], series: [{ data: [1] }, { data: [2] }] })).ok).toBe(false);
    expect(parseChartSpec(JSON.stringify({ type: "radar", labels: ["a"], series: [{ data: [1] }] })).ok).toBe(false);
  });

  it("shows the raw payload with an error instead of rendering invalid input", () => {
    render(<AnswerChartBlock code='{"type":"bar","labels":[],"series":[],"extra":1}' />);
    expect(screen.getByText(/图表配置无效/)).toBeInTheDocument();
  });
});
