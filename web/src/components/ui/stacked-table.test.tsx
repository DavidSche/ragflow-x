// ScenarioID: SC-GATEWAY-002 (doc/399 §8.1 G11)
import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { StackedTable } from "./stacked-table";

interface Row {
  id: string;
  name: string;
  count: number;
  internal: string;
}

const rows: Row[] = [
  { id: "a", name: "alpha", count: 2, internal: "x" },
  { id: "b", name: "beta", count: 7, internal: "y" },
];

const columns = [
  { key: "name", label: "usage.model", render: (row: Row) => row.name },
  { key: "count", label: "usage.requests", className: "tabular-nums", render: (row: Row) => row.count },
  { key: "internal", label: "usage.key", mobileHidden: true, render: (row: Row) => row.internal },
];

describe("StackedTable", () => {
  it("keeps the wide table and gives every narrow cell its own label", () => {
    const { container } = render(
      <StackedTable testId="stack" rows={rows} rowKey={(row) => row.id} columns={columns} minWidth="md:min-w-[900px]" />,
    );

    // Wide layout: a real header row, so a desktop reader keeps a table.
    const head = container.querySelector("thead");
    expect(head?.className).toContain("max-md:hidden");
    expect(within(head as HTMLElement).getAllByRole("columnheader")).toHaveLength(3);

    // Narrow layout: the header is gone, so each of the two visible columns
    // repeats its label inside the cell — one vocabulary for both layouts.
    const labels = screen.getAllByTestId("stack-mobile-label");
    expect(labels.map((label) => label.textContent)).toEqual([
      "usage.model", "usage.requests", "usage.model", "usage.requests",
    ]);
    for (const label of labels) {
      expect(label.className).toContain("max-md:block");
      expect(label.className).toContain("hidden");
    }

    // A phone must not have to drag the page sideways: the table only asks for
    // its minimum width from `md` up, and the scroll container matches.
    const table = container.querySelector("table");
    expect(table?.className).toContain("md:min-w-[900px]");
    expect(table?.className).not.toContain("min-w-[900px] text-sm");
    expect(container.firstElementChild?.className).toContain("md:overflow-x-auto");
  });

  it("drops a column a phone cannot act on and stacks each row as a block", () => {
    const { container } = render(
      <StackedTable testId="stack" rows={rows} rowKey={(row) => row.id} columns={columns} />,
    );

    const bodyRows = container.querySelectorAll("tbody tr");
    expect(bodyRows).toHaveLength(2);
    for (const row of bodyRows) {
      expect(row.className).toContain("max-md:block");
      // The hidden column is still in the DOM for the wide layout — `max-md:hidden`
      // removes it from the narrow one only, which keeps one source of truth.
      expect(row.children).toHaveLength(3);
      expect((row.children[2] as HTMLElement).className).toContain("max-md:hidden");
      expect(screen.queryAllByText("x")).toHaveLength(1);
    }

    // Values still render where they were: stacking is a layout change, not a
    // data change.
    expect(screen.getByText("alpha")).toBeInTheDocument();
    expect(screen.getByText("7")).toBeInTheDocument();
  });

  it("applies a column's cell classes on both layouts", () => {
    const { container } = render(
      <StackedTable testId="stack" rows={rows} rowKey={(row) => row.id} columns={columns} />,
    );
    const numericCell = container.querySelectorAll("tbody tr")[0].children[1] as HTMLElement;
    expect(numericCell.className).toContain("tabular-nums");
    expect(numericCell.className).toContain("max-md:justify-between");
  });

  it("puts a record's own attributes on its row, not on a cell", () => {
    const { container } = render(
      <StackedTable
        testId="stack"
        rows={rows}
        rowKey={(row) => row.id}
        columns={columns}
        rowProps={(row) => ({ "data-testid": "row", "data-id": row.id })}
      />,
    );
    const row = container.querySelectorAll("tbody tr")[0] as HTMLElement;
    expect(row.dataset.id).toBe("a");
    expect(row.getAttribute("data-testid")).toBe("row");
    expect(row.className).toContain("max-md:block");
  });

  it("stacks the totals footer like a record, keyed by column", () => {
    const { container } = render(
      <StackedTable
        testId="stack"
        rows={rows}
        rowKey={(row) => row.id}
        columns={columns}
        footer={{ cells: { name: "total", count: 9 } }}
      />,
    );
    const footerRow = container.querySelector("tfoot tr") as HTMLElement;
    expect(footerRow.className).toContain("max-md:block");
    expect(footerRow.className).toContain("bg-muted/40");
    // Keyed by column, not by position: a footer written as an array would silently
    // shift under a column added later.
    expect(footerRow.children[0].textContent).toBe("usage.modeltotal");
    expect(footerRow.children[1].textContent).toBe("usage.requests9");
    expect(footerRow.children[2].textContent).toBe("");
  });

  it("right-aligns a column whose values are already pushed right", () => {
    const { container } = render(
      <StackedTable
        testId="stack"
        rows={rows}
        rowKey={(row) => row.id}
        columns={[
          ...columns,
          { key: "act", label: "actions", align: "right" as const, render: () => "run" },
        ]}
      />,
    );
    const header = container.querySelectorAll("thead th")[3] as HTMLElement;
    const cell = container.querySelectorAll("tbody tr")[0].children[3] as HTMLElement;
    expect(header.className).toContain("text-right");
    expect(cell.className).toContain("text-right");
    // The alignment is a property of the column, not of a cell class the caller
    // repeats on every row.
    const other = container.querySelectorAll("thead th")[0] as HTMLElement;
    expect(other.className).not.toContain("text-right");
  });

  it("keeps a click-to-open row clickable once it is a card", () => {
    const opened: string[] = [];
    const { container } = render(
      <StackedTable
        testId="stack"
        rows={rows}
        rowKey={(row) => row.id}
        columns={columns}
        onRowClick={(row) => opened.push(row.id)}
      />,
    );
    const row = container.querySelectorAll("tbody tr")[1] as HTMLElement;
    expect(row.className).toContain("cursor-pointer");
    row.click();
    expect(opened).toEqual(["b"]);

    // The totals row is not a record, so it must not inherit the callback.
    const plain = render(
      <StackedTable testId="stack" rows={rows} rowKey={(row) => row.id} columns={columns} />,
    );
    const plainRow = plain.container.querySelectorAll("tbody tr")[0] as HTMLElement;
    expect(plainRow.className).not.toContain("cursor-pointer");
    expect(plainRow.onclick).toBeNull();
  });

  it("puts a record's detail under it as one full-width row, and nothing while closed", () => {
    const { container } = render(
      <StackedTable
        testId="stack"
        rows={rows}
        rowKey={(row) => row.id}
        columns={columns}
        renderDetail={(row) => (row.id === "b" ? `${row.name} breakdown` : null)}
      />,
    );

    // Closed records contribute no row at all: the open state belongs to the page,
    // and a shell that always printed an empty `<tr>` would double every list.
    const detailRows = container.querySelectorAll("tbody tr[data-testid='stack-detail']");
    expect(detailRows).toHaveLength(1);
    const detail = detailRows[0] as HTMLElement;
    expect(detail.textContent).toBe("beta breakdown");
    // One row for the whole table width, and it stacks like the card above it —
    // otherwise eight colSpan cells have nowhere to go on a phone.
    expect(detail.children).toHaveLength(1);
    expect((detail.children[0] as HTMLElement).getAttribute("colspan")).toBe("3");
    expect(detail.className).toContain("max-md:block");
    expect((detail.children[0] as HTMLElement).className).toContain("max-md:block");
    // It sits under its own record, not under the last one.
    const order = Array.from(container.querySelectorAll("tbody tr")).map((row) => row.getAttribute("data-testid"));
    expect(order).toEqual([null, null, "stack-detail"]);
  });

  it("prints no label for a control column whose header is empty on both layouts", () => {
    const { container } = render(
      <StackedTable
        testId="stack"
        rows={rows}
        rowKey={(row) => row.id}
        columns={[
          { key: "pick", render: () => "tick" },
          { key: "name", label: "usage.model", render: (row: Row) => row.name },
        ]}
      />,
    );
    // One label per record, not one per cell: a blank label would read as an empty
    // field on every card and inflate any count taken of the stacked layout.
    const labels = screen.getAllByTestId("stack-mobile-label");
    expect(labels).toHaveLength(2);
    expect(labels.map((label) => label.textContent)).toEqual(["usage.model", "usage.model"]);
    const firstCell = container.querySelectorAll("tbody tr")[0].children[0] as HTMLElement;
    expect(firstCell.textContent).toBe("tick");
    expect(within(firstCell).queryAllByTestId("stack-mobile-label")).toHaveLength(0);
    // The wide layout keeps its own empty `<th>` — there is no name to print.
    expect(container.querySelectorAll("thead th")[0].textContent).toBe("");
  });

  it("applies a row class to every record and to nothing else", () => {
    const { container } = render(
      <StackedTable
        testId="stack"
        rows={rows}
        rowKey={(row) => row.id}
        columns={columns}
        rowClassName="align-top"
        renderDetail={(row) => (row.id === "b" ? "detail" : null)}
        footer={{ cells: { name: "total" } }}
      />,
    );
    // Both record rows, so a tall cell (the sync panel's diff block) does not push
    // the short ones to the middle of the row.
    const records = Array.from(container.querySelectorAll("tbody tr:not([data-testid='stack-detail'])"));
    expect(records).toHaveLength(2);
    for (const record of records) expect(record.className).toContain("align-top");
    // The detail and the totals row are not records: one is what the record opens,
    // the other is computed from the whole set.
    expect(container.querySelector("tr[data-testid='stack-detail']")?.className).not.toContain("align-top");
    expect(container.querySelector("tfoot tr")?.className).not.toContain("align-top");
  });
});
