import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { TableMappingPanel } from "./TableMappingPanel";
import {
  initialState,
  mergeValidation,
  type TableMapping,
  type TableStepState,
  type TableSuggestion,
} from "./tableStepState";

const t = (key: string) => key;

vi.mock("ra-core", async (importOriginal) => ({
  ...(await importOriginal<typeof import("ra-core")>()),
  useTranslate: () => t,
}));

function mapping(overrides: Partial<TableMapping> = {}): TableMapping {
  return {
    primary_key: ["id"],
    content_columns: ["title", "body"],
    content_all: false,
    timestamp_column: "updated_at",
    metadata_columns: [],
    soft_delete_column: "",
    soft_delete_values: [],
    exclude_columns: [],
    ...overrides,
  };
}

const columns = [
  { name: "id", type: "bigint" },
  { name: "title", type: "text" },
  { name: "body", type: "text" },
  { name: "updated_at", type: "timestamptz" },
];

function suggestion(table: string, overrides: Partial<TableSuggestion> = {}): TableSuggestion {
  return {
    table,
    kind: "table",
    estimated_rows: 120,
    columns,
    mapping: mapping(),
    reasons: [{ field: "primary_key", rule: "R1", confidence: "high", text: "主键来自唯一索引" }],
    status: "ready",
    ...overrides,
  };
}

function Harness({
  state,
  onValidate,
  probed = false,
}: {
  state: TableStepState;
  onValidate: () => void;
  probed?: boolean;
}) {
  const [current, setCurrent] = useState(state);
  return (
    <TableMappingPanel
      state={current}
      onChange={setCurrent}
      source="postgresql · db.test:5432/erp"
      discovery={{ tables: 3, views: 1, blocked: 1 }}
      validating={false}
      validateError={null}
      probed={probed}
      onValidate={onValidate}
      hugeAck={false}
      onHugeAck={() => undefined}
    />
  );
}

const rowOf = (table: string) => document.querySelector(`[data-table="${table}"]`) as HTMLElement;

describe("TableMappingPanel", () => {
  const tables = [
    suggestion("kb_sop_articles"),
    suggestion("kb_links"),
    suggestion("kb_audit_log", {
      columns: [{ name: "payload", type: "jsonb" }],
      mapping: mapping({ primary_key: [], content_columns: ["payload"] }),
      status: "blocked",
    }),
  ];

  it("lists every discovered table and refuses to pre-select one without an identity", async () => {
    render(<Harness state={initialState(tables)} onValidate={vi.fn()} />);

    expect(rowOf("kb_sop_articles")).not.toBeNull();
    expect(rowOf("kb_links").getAttribute("data-selected")).toBe("true");
    expect(rowOf("kb_audit_log").getAttribute("data-selected")).toBe("false");
    // The blocked row explains itself where its checkbox is, instead of vanishing.
    expect(rowOf("kb_audit_log").getAttribute("data-status")).toBe("blocked");
    expect(
      within(rowOf("kb_audit_log")).getByRole("checkbox"),
    ).toBeDisabled();

    // Select-all is tri-state over the pickable rows, and the count says so.
    expect(screen.getByText("connectors.wizard.tables.selected_count")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("checkbox", { name: "connectors.wizard.tables.select_all" }));
    expect(rowOf("kb_sop_articles").getAttribute("data-selected")).toBe("false");
    expect(rowOf("kb_audit_log").getAttribute("data-selected")).toBe("false");
  });

  it("asks about the rows that are selected and not yet answered", async () => {
    const onValidate = vi.fn();
    render(<Harness state={initialState(tables)} onValidate={onValidate} />);

    // No probe yet, so the button escalates the static pass instead of saying "validate".
    const button = screen.getByRole("button", { name: "connectors.wizard.tables.probe_all" });
    expect(button).toBeEnabled();
    await userEvent.click(button);
    expect(onValidate).toHaveBeenCalledTimes(1);

    // Unselecting everything leaves nothing to validate and blocks 下一步.
    await userEvent.click(screen.getByRole("checkbox", { name: "connectors.wizard.tables.select_all" }));
    expect(screen.getByRole("button", { name: "connectors.wizard.tables.probe_all" })).toBeDisabled();
    expect(screen.getByText("connectors.wizard.tables.pick_one")).toBeInTheDocument();
  });

  it("keeps the probe reachable after the automatic static pass", async () => {
    // The wizard validates statically on entering the step, so every row arrives
    // "checked" — and a static check is not a measurement.
    const staticPass = mergeValidation(initialState(tables), {
      ok: true,
      probe: false,
      tables: tables
        .filter((t) => t.status !== "blocked")
        .map((t) => ({ table: t.table, ok: true })),
    });
    const { rerender } = render(<Harness state={staticPass} onValidate={vi.fn()} probed={false} />);

    expect(screen.getByRole("button", { name: "connectors.wizard.tables.probe_all" })).toBeEnabled();

    const probed = mergeValidation(staticPass, {
      ok: true,
      probe: true,
      tables: tables
        .filter((t) => t.status !== "blocked")
        .map((t) => ({ table: t.table, ok: true, probes: [] })),
    });
    rerender(<Harness state={probed} onValidate={vi.fn()} probed />);

    // Nothing left to ask: the same button now reports zero and is disabled.
    expect(screen.getByRole("button", { name: "connectors.wizard.tables.validate_all" })).toBeDisabled();
  });

  it("opens the inline editor and pins each message to its field with its rule code", async () => {
    const state = mergeValidation(initialState(tables), {
      ok: false,
      probe: false,
      tables: [
        {
          table: "kb_links",
          ok: false,
          errors: [
            { table: "kb_links", field: "content_columns", rule: "S2", message: "列 nope 不存在" },
            { table: "kb_links", field: "timestamp_column", rule: "S6", message: "列 updated_at 不是时间类型" },
          ],
        },
      ],
    });
    render(<Harness state={state} onValidate={vi.fn()} />);

    expect(rowOf("kb_links").getAttribute("data-selected")).toBe("true");
    expect(document.querySelector('[data-error-count="2"]')).not.toBeNull();

    await userEvent.click(
      within(rowOf("kb_links")).getByRole("button", { name: "connectors.wizard.tables.edit_row" }),
    );

    const s2 = document.querySelector('[data-rule="S2"]');
    const s6 = document.querySelector('[data-rule="S6"]');
    expect(s2?.textContent).toBe("列 nope 不存在");
    expect(s6?.textContent).toBe("列 updated_at 不是时间类型");
    // The inference reason travels with the row, so "why id?" is answered in place.
    expect(document.querySelector('[data-reason-rule="R1"]')).not.toBeNull();

    // Editing a field invalidates both verdicts rather than leaving them next to a new value.
    const editor = document.querySelector('[data-table-editor="kb_links"]') as HTMLElement;
    expect(editor).not.toBeNull();
    const timestamp = within(editor).getAllByRole("combobox")[0];
    await userEvent.selectOptions(timestamp, "connectors.wizard.tables.no_timestamp");

    expect(document.querySelector('[data-rule="S2"]')).toBeNull();
    expect(document.querySelector('[data-rule="S6"]')).toBeNull();
    expect(document.querySelector('[data-error-count="2"]')).toBeNull();
    expect(rowOf("kb_links").getAttribute("data-selected")).toBe("true");
  });

  it("shows a verdict about the request itself inside the row, not just its count", async () => {
    // S9 refuses a 101-table submission with one problem per table and `field: "tables"`,
    // which no input on the row owns. The badge counted it while the editor stayed empty.
    const state = mergeValidation(initialState(tables), {
      ok: false,
      probe: false,
      tables: [
        {
          table: "kb_links",
          ok: false,
          errors: [
            {
              table: "kb_links",
              field: "tables",
              rule: "S9",
              message: "单连接器最多 100 张表，当前 101 张",
            },
          ],
        },
      ],
    });
    render(<Harness state={state} onValidate={vi.fn()} />);
    expect(document.querySelector('[data-error-count="1"]')).not.toBeNull();

    await userEvent.click(
      within(rowOf("kb_links")).getByRole("button", { name: "connectors.wizard.tables.edit_row" }),
    );
    const editor = document.querySelector('[data-table-editor="kb_links"]') as HTMLElement;
    const block = editor.querySelector('[data-request-errors="1"]');
    expect(block?.querySelector('[data-rule="S9"]')?.textContent).toBe(
      "单连接器最多 100 张表，当前 101 张",
    );
    // It stands above the fields, unclaimed: no input points at it with aria-describedby.
    const described = [...editor.querySelectorAll("[aria-describedby]")].map((node) =>
      node.getAttribute("aria-describedby"),
    );
    expect(described.some((ids) => (ids ?? "").includes("S9"))).toBe(false);
  });

  it("filters the list by name without touching the selection", async () => {
    render(<Harness state={initialState(tables)} onValidate={vi.fn()} />);

    await userEvent.type(
      screen.getByPlaceholderText("connectors.wizard.tables.filter_placeholder"),
      "links",
    );

    expect(rowOf("kb_sop_articles")).toBeNull();
    expect(rowOf("kb_links")).not.toBeNull();
    expect(rowOf("kb_links").getAttribute("data-selected")).toBe("true");
  });

  it("empties the filter on Escape, and only while the cursor is in it", async () => {
    // doc/410 §9.3: `/` focuses the filter, Esc clears it. The dialog's own Escape
    // (close the wizard) must keep working from anywhere else, so this one is scoped
    // to the input it belongs to.
    render(<Harness state={initialState(tables)} onValidate={vi.fn()} />);
    const filter = screen.getByPlaceholderText(
      "connectors.wizard.tables.filter_placeholder",
    ) as HTMLInputElement;

    await userEvent.type(filter, "links");
    expect(rowOf("kb_sop_articles")).toBeNull();

    await userEvent.type(filter, "{Escape}");
    expect(filter.value).toBe("");
    expect(rowOf("kb_sop_articles")).not.toBeNull();
    expect(rowOf("kb_links")).not.toBeNull();
  });

  it("is one Tab stop: the row cursor answers ↑/↓/Home/End, Space and Enter", async () => {
    // doc/410 §9.6: a long table is walkable from the keyboard, not just tabbable.
    const many = Array.from({ length: 50 }, (_, index) => suggestion(`kb_t${String(index + 1).padStart(2, "0")}`));
    render(<Harness state={initialState(many)} onValidate={vi.fn()} />);

    const rows = () => Array.from(document.querySelectorAll("tbody tr[data-table]")) as HTMLElement[];
    // Exactly one row owns the Tab stop, and the checkbox/expand button inside a
    // row leave the Tab order: the row itself answers for them.
    expect(rows().filter((row) => row.getAttribute("tabindex") === "0")).toHaveLength(1);
    expect(rows()[0].getAttribute("tabindex")).toBe("0");
    expect(within(rows()[0]).getByRole("checkbox").getAttribute("tabindex")).toBe("-1");

    rows()[0].focus();
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(rows()[1]);
    expect(rows()[1].getAttribute("tabindex")).toBe("0");
    expect(rows()[0].getAttribute("tabindex")).toBe("-1");

    await userEvent.keyboard("{End}");
    expect(document.activeElement).toBe(rows()[49]);
    await userEvent.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(rows()[49]);
    await userEvent.keyboard("{Home}");
    expect(document.activeElement).toBe(rows()[0]);
    await userEvent.keyboard("{ArrowUp}");
    expect(document.activeElement).toBe(rows()[0]);

    // Space selects the row the cursor is on — the same action as its checkbox.
    expect(rows()[0].getAttribute("data-selected")).toBe("true");
    await userEvent.keyboard(" ");
    expect(rows()[0].getAttribute("data-selected")).toBe("false");

    // Enter opens the mapping and puts the cursor inside it; Escape folds it and
    // hands the cursor back to the row, which is where the operator left it.
    await userEvent.keyboard("{Enter}");
    const editor = rows()[0].nextElementSibling as HTMLElement;
    expect(editor.getAttribute("data-table-editor")).toBe("kb_t01");
    expect(editor.contains(document.activeElement)).toBe(true);
    await userEvent.keyboard("{Escape}");
    expect(document.activeElement).toBe(rows()[0]);
    expect(document.querySelector('[data-table-editor="kb_t01"]')).toBeNull();
  });

  it("names the list and links every field error to the input it belongs to", async () => {
    const state = mergeValidation(initialState(tables), {
      ok: false,
      probe: false,
      tables: [
        {
          table: "kb_links",
          ok: false,
          errors: [{ table: "kb_links", field: "content_columns", rule: "S2", message: "列 nope 不存在" }],
        },
      ],
    });
    render(<Harness state={state} onValidate={vi.fn()} />);

    expect(screen.getByRole("table", { name: "connectors.wizard.tables.list_label" })).toBeInTheDocument();
    expect(document.querySelector("[data-keyboard-hint]")?.textContent).toBe(
      "connectors.wizard.tables.keyboard_hint",
    );

    await userEvent.click(
      within(rowOf("kb_links")).getByRole("button", { name: "connectors.wizard.tables.edit_row" }),
    );

    const editor = document.querySelector('[data-table-editor="kb_links"]') as HTMLElement;
    const content = within(editor).getByDisplayValue("title, body");
    const describedBy = content.getAttribute("aria-describedby") ?? "";
    const ids = describedBy.split(" ").filter(Boolean);
    const texts = ids.map((id) => document.getElementById(id)?.textContent ?? "");
    // The S2 sentence is reached by id rather than by sitting next to the field.
    expect(texts.some((text) => text.includes("列 nope 不存在"))).toBe(true);

    // A field that carries a hint describes both the hint and its problems.
    const primaryKey = within(editor).getByLabelText("connectors.wizard.tables.primary_key");
    const keyIds = (primaryKey.getAttribute("aria-describedby") ?? "").split(" ").filter(Boolean);
    expect(keyIds).toHaveLength(1);
    expect(document.getElementById(keyIds[0])?.textContent).toBe(
      "connectors.wizard.tables.primary_key_hint",
    );

    // The name stays the label alone: hint and error are described by, not part of it.
    expect(screen.getByLabelText("connectors.wizard.tables.content_columns")).toBe(content);
  });

  it("shows the discovery tally and the size estimate the operator has to accept", () => {
    const big = suggestion("kb_events", { estimated_rows: 5_000_001 });
    render(<Harness state={initialState([...tables, big])} onValidate={vi.fn()} />);

    expect(document.querySelector('[data-discovery-tables="3"]')).not.toBeNull();
    expect(document.querySelector('[data-huge-tables="1"]')).not.toBeNull();
    expect(document.querySelector('[data-estimated-docs="5000241"]')).not.toBeNull();
  });
});
