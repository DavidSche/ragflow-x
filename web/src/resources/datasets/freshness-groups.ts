/**
 * freshness-groups.ts – the rows of `GET /datasets/:id/freshness/sources`, folded by table
 * (doc/410 §9.4: 「`freshness/sources` 增加 `table` 字段，列表按表分组折叠」).
 *
 * The fold is deliberately narrow: it decides which heading a row sits under and nothing
 * else. Every row is kept verbatim, in the order the backend sent it, because the panel's
 * whole contract is that it repeats readings rather than deriving them.
 *
 * Four rules, each with a test:
 *
 * 1. **The table comes from the backend** (`item.table`, parsed from the source key), never
 *    from the display name. A v1 key and a REST key both have a name and no table;
 *    reading `kb_articles__id=7.md` as table `kb_articles` would invent a grouping for a
 *    source that has none, and the new key format is exactly what makes the two provable.
 * 2. **Named tables are ordered by name**, so a page keeps its order across refreshes; the
 *    ledger order underneath is not stable enough to hang headings on.
 * 3. **The untabled group is last**, and it is a real group — a group called `""` would be
 *    a heading that says nothing. It is the residue: v1 single-table bindings, REST
 *    sources, uploads.
 * 4. **The panel shows headings only when there is more than one group.** A dataset fed by
 *    one binding, or by uploads alone, reads exactly as it did before this file existed.
 */
import type { FreshnessSourceItem } from "./freshness-types";

export interface FreshnessSourceGroup {
  /** The table as the backend read it out of the source key; `""` for the untabled group. */
  table: string;
  items: FreshnessSourceItem[];
}

/**
 * Folds rows into groups: named tables by name, then the untabled residue (if any).
 * Returns `[]` for no rows, and a single group when every row shares one table — the caller
 * decides whether one group is worth a heading.
 */
export function groupFreshnessSources(items: FreshnessSourceItem[]): FreshnessSourceGroup[] {
  const byTable = new Map<string, FreshnessSourceItem[]>();
  for (const item of items) {
    const table = item.table ?? "";
    const bucket = byTable.get(table);
    if (bucket) {
      bucket.push(item);
    } else {
      byTable.set(table, [item]);
    }
  }

  const groups = Array.from(byTable.entries())
    .filter(([table]) => table !== "")
    .sort(([left], [right]) => (left < right ? -1 : left > right ? 1 : 0))
    .map(([table, rows]) => ({ table, items: rows }));

  const untabled = byTable.get("");
  if (untabled) {
    groups.push({ table: "", items: untabled });
  }
  return groups;
}
