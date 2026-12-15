// ScenarioID: SC-AGENT-CANVAS-01 (doc/399 §8.1 G12)
import { describe, expect, it } from "vitest";
import { canvasViewportClass, defaultViewportClassName } from "./AgentCanvas";

describe("AgentCanvas viewport height", () => {
  it("follows the viewport between a usable floor and a ceiling", () => {
    // 520px was both too tall for a short laptop window and too short for a tall
    // monitor; the graph area now tracks the viewport instead of a magic number.
    expect(defaultViewportClassName).toContain("clamp(420px,58dvh,720px)");
    expect(defaultViewportClassName).not.toContain("h-[520px]");
  });

  it("lets a caller that sized the canvas itself win", () => {
    expect(canvasViewportClass("h-full min-h-[400px]")).toBe("h-full min-h-[400px]");
    expect(canvasViewportClass()).toBe(defaultViewportClassName);
    expect(canvasViewportClass("")).toBe(defaultViewportClassName);
  });
});
