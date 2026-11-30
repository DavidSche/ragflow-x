import { describe, expect, it } from "vitest";
import { ageBucket } from "./deployment-age";

describe("ageBucket", () => {
  it("keeps seconds under a minute", () => {
    expect(ageBucket(0)).toEqual({ unit: "seconds", n: 0 });
    expect(ageBucket(17)).toEqual({ unit: "seconds", n: 17 });
    expect(ageBucket(59)).toEqual({ unit: "seconds", n: 59 });
  });

  it("switches unit exactly at the boundary, never a step late", () => {
    expect(ageBucket(60)).toEqual({ unit: "minutes", n: 1 });
    expect(ageBucket(3599)).toEqual({ unit: "minutes", n: 59 });
    expect(ageBucket(3600)).toEqual({ unit: "hours", n: 1 });
    expect(ageBucket(86399)).toEqual({ unit: "hours", n: 23 });
    expect(ageBucket(86400)).toEqual({ unit: "days", n: 1 });
  });

  it("renders clock skew as zero instead of a negative age", () => {
    expect(ageBucket(-30)).toEqual({ unit: "seconds", n: 0 });
  });

  it("survives a nonsense number", () => {
    expect(ageBucket(Number.NaN)).toEqual({ unit: "seconds", n: 0 });
  });
});
