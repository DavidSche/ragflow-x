import { beforeEach, describe, expect, it, vi } from "vitest";

import {
  DEFAULT_BRAND_NAME,
  getBranding,
  loadBranding,
  resetBranding,
} from "./branding";

const { getMock } = vi.hoisted(() => ({ getMock: vi.fn() }));

vi.mock("./api", () => ({ api: { get: getMock } }));
vi.mock("./optional-error", () => ({ optionalWarning: () => {} }));

const ok = (name: string, logo: string) =>
  Promise.resolve({ data: { code: 0, data: { name, logo } } });

describe("branding store", () => {
  beforeEach(() => {
    getMock.mockReset();
    resetBranding();
  });

  it("defaults to the built-in name until branding loads", () => {
    expect(getBranding()).toEqual({ name: DEFAULT_BRAND_NAME, logo: "" });
  });

  it("applies the caller tenant branding from /branding/public", async () => {
    getMock.mockImplementation(() => ok("山东数据集团", "/api/v1/static/logos/a.png"));
    await loadBranding();
    expect(getBranding()).toEqual({ name: "山东数据集团", logo: "/api/v1/static/logos/a.png" });
    expect(getMock).toHaveBeenCalledTimes(1);
    expect(getMock.mock.calls[0][0]).toBe("/branding/public");
  });

  it("keeps the default when the public branding endpoint answers non-zero", async () => {
    getMock.mockImplementation(() =>
      Promise.resolve({ data: { code: 40003, data: undefined } }),
    );
    await loadBranding();
    expect(getBranding()).toEqual({ name: DEFAULT_BRAND_NAME, logo: "" });
  });

  it("keeps the default when the endpoint fails", async () => {
    getMock.mockImplementation(() => Promise.reject(new Error("boom")));
    await loadBranding();
    expect(getBranding()).toEqual({ name: DEFAULT_BRAND_NAME, logo: "" });
  });

  it("treats an empty configured name as unset", async () => {
    getMock.mockImplementation(() => ok("", ""));
    await loadBranding();
    expect(getBranding()).toEqual({ name: DEFAULT_BRAND_NAME, logo: "" });
  });

  it("shares one request between concurrent callers", async () => {
    getMock.mockImplementation(() => ok("并发品牌", ""));
    await Promise.all([loadBranding(), loadBranding()]);
    expect(getMock).toHaveBeenCalledTimes(1);
    expect(getBranding().name).toBe("并发品牌");
  });
});
