import { describe, expect, it } from "vitest";
import { groupFreshnessSources } from "./freshness-groups";
import type { FreshnessSourceItem } from "./freshness-types";

const row = (sourceKey: string, table: string): FreshnessSourceItem =>
  ({ source_key: sourceKey, name: sourceKey, table }) as FreshnessSourceItem;

describe("groupFreshnessSources", () => {
  it("orders named tables by name and puts the untabled residue last", () => {
    // Deliberately not in name order, and the untabled row comes first in the payload: the
    // fold must not inherit the ledger's order, or a heading lands somewhere new on every
    // refresh while the rows underneath stay the same.
    const groups = groupFreshnessSources([
      row("upload:u1:a.md", ""),
      row("connector:c1:postgresql:db:public.kb_sop_articles:kb_sop_articles__id=1.md", "kb_sop_articles"),
      row("connector:c1:postgresql:db:public.kb_articles:kb_articles__id=7.md", "kb_articles"),
      row("connector:c1:postgresql:db:public.kb_sop_articles:kb_sop_articles__id=2.md", "kb_sop_articles"),
    ]);

    expect(groups.map((group) => group.table)).toEqual(["kb_articles", "kb_sop_articles", ""]);
    expect(groups.map((group) => group.items.length)).toEqual([1, 2, 1]);
    // Rows keep the order the backend sent them in, inside their own group.
    expect(groups[1].items.map((item) => item.source_key)).toEqual([
      "connector:c1:postgresql:db:public.kb_sop_articles:kb_sop_articles__id=1.md",
      "connector:c1:postgresql:db:public.kb_sop_articles:kb_sop_articles__id=2.md",
    ]);
  });

  it("reads the table from the backend's field, never from the display name", () => {
    // The name looks exactly like a table-scoped document and the backend still says there
    // is no table (a v1 key, an upload, a REST path). Deriving one from the name would put
    // the row under a heading no scan can ever confirm.
    const groups = groupFreshnessSources([
      row("connector:c1:postgresql:db:id=7.md", ""),
      row("rest:feed:kb_articles__id=7.md", ""),
    ]);
    expect(groups).toHaveLength(1);
    expect(groups[0].table).toBe("");
    expect(groups[0].items).toHaveLength(2);
  });

  it("returns nothing for nothing, and one group for one table", () => {
    expect(groupFreshnessSources([])).toEqual([]);
    const single = groupFreshnessSources([
      row("k1", "orders"),
      row("k2", "orders"),
    ]);
    expect(single).toHaveLength(1);
    expect(single[0].table).toBe("orders");
    expect(single[0].items).toHaveLength(2);
  });
});
