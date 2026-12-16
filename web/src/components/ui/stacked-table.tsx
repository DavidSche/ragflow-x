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
  /** Cell classes (mono ids, limits, ...), applied on both layouts. */
  className?: string;
  /**
   * Right-align both the header and the cell.
   *
   * The actions column is the reason: its buttons are pushed right by the caller's
   * own flex container, so without this the header alone would jump left the
   * moment the table is written through the shell.
   */
  align?: "right";
  /**
   * Drop this column below `md`. Only for a column whose value a phone cannot
   * act on anyway; anything an operator needs on the go must stay.
   */
  mobileHidden?: boolean;
}

/**
 * The totals row a dense table prints under its data, keyed by column.
 *
 * It is a `footer` rather than one extra `Row`: a total is not a record (it has no
 * id, no actions, and its cells are computed from the whole set), so folding it
 * into `rows` would make `rowKey` lie and hand every row-level callback a
 * pseudo-record.
 */
export interface StackedTableFooter {
  cells: Record<string, ReactNode>;
  className?: string;
}

interface StackedTableProps<Row> {
  columns: StackedTableColumn<Row>[];
  rows: Row[];
  rowKey: (row: Row) => string;
  /**
   * Attributes for a record's `<tr>` — `data-testid`, `data-version`, `data-online`.
   * They must sit on the row itself, and the caller cannot reach that element
   * through this API, so a table that carries them would have to be re-written
   * by hand to be stacked.
   */
  rowProps?: (row: Row) => Record<string, string>;
  /**
   * A row that opens something: the whole record is the target (`TrialRunList`
   * navigates to the run's detail page). The card below `md` has to stay clickable
   * too, or the same row is a link on a desktop and dead weight on a phone.
   */
  onRowClick?: (row: Row) => void;
  footer?: StackedTableFooter;
  /**
   * Minimum table width from `md` up, e.g. `md:min-w-[900px]`: a wide table is
   * allowed to scroll sideways on a desktop, never on a phone.
   */
  minWidth?: string;
  /** Prefix for the per-cell label testid (`<testId>-mobile-label`). */
  testId: string;
  className?: string;
}

/** One cell, wide or stacked: the label exists only below `md`, from the same `t()`. */
function StackedCell<Row>({
  column,
  testId,
  children,
}: {
  column: StackedTableColumn<Row>;
  testId: string;
  children: ReactNode;
}) {
  return (
    <td
      className={cn(
        "px-2 py-2 max-md:flex max-md:items-start max-md:justify-between max-md:gap-3",
        "max-md:whitespace-normal max-md:px-0 max-md:py-0.5",
        column.mobileHidden && "max-md:hidden",
        column.align === "right" && "text-right",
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
      <span className="max-md:text-right">{children}</span>
    </td>
  );
}

const STACKED_ROW = "max-md:mb-2 max-md:block max-md:rounded-md max-md:border max-md:px-2 max-md:py-1";

/**
 * doc/399 §8.1 (G11). A dense attribution table used to keep its full width on a
 * phone, so the only way to read a row was to drag the whole page sideways. Below
 * `md` this renders each row as a stacked block whose cells carry their header
 * text as a label; from `md` up it is the same `<table>` it always was, header row
 * and all. One DOM, one set of values, two layouts — the alternative (a separate
 * card list) duplicates every formatter and lets the two drift.
 *
 * `rowProps` and `footer` (doc/419 row 10/23) are here because two of the tables
 * waiting to adopt this shell already carry per-row attributes and a totals row:
 * without them those two would have stayed hand-written, and stacking logic would
 * grow a second copy per page.
 */
export function StackedTable<Row>({
  columns,
  rows,
  rowKey,
  rowProps,
  onRowClick,
  footer,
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
                className={cn(
                  "px-2 py-2 font-medium",
                  column.mobileHidden && "max-md:hidden",
                  column.align === "right" && "text-right",
                )}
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
              className={cn("border-b last:border-0", STACKED_ROW, onRowClick && "cursor-pointer")}
              onClick={onRowClick ? () => onRowClick(row) : undefined}
              {...rowProps?.(row)}
            >
              {columns.map((column) => (
                <StackedCell key={column.key} column={column} testId={testId}>
                  {column.render(row)}
                </StackedCell>
              ))}
            </tr>
          ))}
        </tbody>
        {footer ? (
          <tfoot>
            <tr className={cn("border-t bg-muted/40", STACKED_ROW, footer.className)}>
              {columns.map((column) => (
                <StackedCell key={column.key} column={column} testId={testId}>
                  {footer.cells[column.key] ?? null}
                </StackedCell>
              ))}
            </tr>
          </tfoot>
        ) : null}
      </table>
    </div>
  );
}
