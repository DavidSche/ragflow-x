import { describe, expect, it } from "vitest";

import { applyDocumentLang, documentLang } from "./documentLang";

describe("documentLang", () => {
  it("uses the ra-core locale id as the BCP47 tag", () => {
    expect(documentLang("zh")).toBe("zh");
    expect(documentLang("en")).toBe("en");
  });

  it("normalises case and surrounding space", () => {
    expect(documentLang(" EN ")).toBe("en");
  });

  it("returns null for an empty locale", () => {
    expect(documentLang("")).toBeNull();
    expect(documentLang("   ")).toBeNull();
  });
});

describe("applyDocumentLang", () => {
  it("writes the active locale onto the root element", () => {
    const host = { lang: "zh" };

    applyDocumentLang("en", host);

    expect(host.lang).toBe("en");
  });

  it("leaves the element alone when the locale is empty", () => {
    const host = { lang: "zh" };

    applyDocumentLang("", host);

    expect(host.lang).toBe("zh");
  });

  it("is idempotent for the already-applied locale", () => {
    const host = { lang: "en" };
    let writes = 0;
    const tracked = {
      get lang() {
        return host.lang;
      },
      set lang(value: string) {
        writes += 1;
        host.lang = value;
      },
    };

    applyDocumentLang("en", tracked);

    expect(writes).toBe(0);
  });
});
