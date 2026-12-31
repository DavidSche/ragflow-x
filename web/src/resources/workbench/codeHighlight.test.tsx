// ScenarioID: SC-WORKBENCH-001
import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { highlightCode, normalizeHighlightLanguage } from "./codeHighlight";

describe("codeHighlight", () => {
  it("normalizes only whitelisted aliases", () => {
    expect(normalizeHighlightLanguage("TS")).toBe("typescript");
    expect(normalizeHighlightLanguage("sh")).toBe("bash");
    expect(normalizeHighlightLanguage("brainfuck")).toBeNull();
  });

  it("returns null for languages outside the whitelist", () => {
    expect(highlightCode("x", "brainfuck")).toBeNull();
  });

  it("parses tokens into spans without arbitrary markup", () => {
    const nodes = highlightCode("const x = '<img src=x onerror=alert(1)>';", "js");
    expect(nodes).not.toBeNull();
    const { container } = render(<pre>{nodes}</pre>);
    expect(container.querySelector("img")).toBeNull();
    expect(container.textContent).toContain("<img");
    expect(container.querySelector("span[class]")).not.toBeNull();
  });
});
