import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

/**
 * One column of a `StackedTable`: the same label is the wide-screen header and
 * the narrow-screen cell label, read from one `t()` call so the two vocabularies
 * cannot drift.
 */
export interface StackedTableColumn<Row> {
  /** Stable identity for the column (React key + label testid). */
  key: string;
  label: ReactNode;
  render: (row: Row) => ReactNode;
  /** Cell classes (mono ids, right-aligned numbers, ...), applied on both layouts. */
  className?: string;
  /**
   * Drop this column below `md`. Only for a column whose value a phone cannot
   * act on anyway; anything an operator needs on the go must stay.
   */
  mobileHidden?: boolean;
}

interface StackedTableProps<Row> {
  columns: StackedTableColumn<Row>[];
  rows: Row[];
  rowKey: (row: Row) => string;
  /**
   * Minimum table width from `md` up, e.g. `md:min-w-[900px]`: a wide table is
   * allowed to scroll sideways on a desktop, never on a phone.
   */
  minWidth?: string;
  /** Prefix for the per-cell label testid (`<testId>-mobile-label`). */
  testId: string;
  className?: string;
}

/**
 * doc/399 §8.1 (G11). A dense attribution table used to keep its full width on a
 * phone, so the only way to read a row was to drag the whole page sideways. Below
 * `md` this renders each row as a stacked block whose cells carry their header
 * text as a label; from `md` up it is the same `<table>` it always was, header row
 * and all. One DOM, one set of values, two layouts — the alternative (a separate
 * card list) duplicates every formatter and lets the two drift.
 */
export function StackedTable<Row>({
  columns,
  rows,
  rowKey,
  minWidth,
  testId,
  className,
}: StackedTableProps<Row>) {
  return (
    <div className="mt-3 md:overflow-x-auto">
      <table className={cn("w-full text-sm", minWidth, className)}>
        <thead className="max-md:hidden">
          <tr className="border-b text-left text-xs uppercase text-muted-foreground">
            {columns.map((column) => (
              <th
                key={column.key}
                className={cn("px-2 py-2 font-medium", column.mobileHidden && "max-md:hidden")}
                scope="col"
              >
                {column.label}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr
              key={rowKey(row)}
              className="border-b last:border-0 max-md:mb-2 max-md:block max-md:rounded-md max-md:border max-md:px-2 max-md:py-1"
            >
              {columns.map((column) => (
                <td
                  key={column.key}
                  className={cn(
                    "px-2 py-2 max-md:flex max-md:items-start max-md:justify-between max-md:gap-3",
                    "max-md:whitespace-normal max-md:px-0 max-md:py-0.5",
                    column.mobileHidden && "max-md:hidden",
                    column.className,
                  )}
                >
                  {/* A column dropped on phones has nothing to label there. */}
                  {column.mobileHidden ? null : (
                    <span
                      data-testid={`${testId}-mobile-label`}
                      className="hidden shrink-0 text-xs font-medium text-muted-foreground max-md:block"
                    >
                      {column.label}
                    </span>
                  )}
                  <span className="max-md:text-right">{column.render(row)}</span>
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
