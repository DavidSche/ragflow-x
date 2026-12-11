import { describe, expect, it } from "vitest";
import {
  MAX_TABLES,
  HUGE_TABLE_ROWS,
  LARGE_TABLE_ROWS,
  TABLE_FIELD_SCOPE,
  advanceBlocker,
  allSelectableSelected,
  applyAllRecommendations,
  applyHomogeneous,
  blocking,
  buildTables,
  editMapping,
  formatColumnList,
  homogeneousTargets,
  hugeTables,
  initialState,
  connectionSpecFields,
  largeTables,
  mergeValidation,
  parseColumnList,
  readValidateResponse,
  resetToSuggestion,
  rowsToValidate,
  setOnlyAttention,
  setQuery,
  summarize,
  toggleAll,
  toggleExpanded,
  toggleSelected,
  visibleRows,
  type TableMapping,
  type TableSuggestion,
} from "./tableStepState";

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

function suggestion(table: string, overrides: Partial<TableSuggestion> = {}): TableSuggestion {
  return {
    table,
    kind: "table",
    estimated_rows: 10,
    columns: [
      { name: "id", type: "bigint" },
      { name: "title", type: "text" },
      { name: "body", type: "text" },
      { name: "updated_at", type: "timestamptz" },
    ],
    mapping: mapping(),
    reasons: [],
    status: "ready",
    ...overrides,
  };
}

const blocked = suggestion("kb_audit_log", {
  columns: [
    { name: "payload", type: "jsonb" },
    { name: "at", type: "timestamptz" },
  ],
  mapping: mapping({ primary_key: [], content_columns: ["payload"] }),
  status: "blocked",
});

describe("tableStepState", () => {
  it("selects every pickable table by default and keeps a blocked one visible but unpicked", () => {
    const state = initialState([suggestion("kb_sop_articles"), suggestion("kb_links"), blocked]);

    expect(state.rows.map((r) => r.selected)).toEqual([true, true, false]);
    expect(state.rows[2].status).toBe("blocked");
    expect(allSelectableSelected(state)).toBe(true);
    expect(summarize(state)).toMatchObject({ selected: 2, selectable: 2, blocked: 1 });
  });

  it("treats select-all as tri-state over the pickable rows only", () => {
    let state = initialState([suggestion("a"), suggestion("b"), blocked]);
    state = toggleAll(state);
    expect(state.rows.map((r) => r.selected)).toEqual([false, false, false]);
    expect(allSelectableSelected(state)).toBe(false);

    state = toggleAll(state);
    expect(state.rows.map((r) => r.selected)).toEqual([true, true, false]);

    // A blocked row cannot be picked by clicking it either.
    state = toggleSelected(state, "kb_audit_log");
    expect(state.rows[2].selected).toBe(false);
  });

  it("keeps an empty selection and a static error as the only things that block 下一步", () => {
    let state = initialState([suggestion("a")]);
    expect(blocking(state)).toBe(false);

    // Unprobed is not blocking: the save path re-checks the probe.
    expect(state.rows[0].checked).toBe(false);
    expect(blocking(state)).toBe(false);

    state = mergeValidation(state, {
      ok: false,
      probe: false,
      tables: [
        {
          table: "a",
          ok: false,
          errors: [{ field: "content_columns", rule: "S2", message: "列 nope 不存在" }],
        },
      ],
    });
    expect(blocking(state)).toBe(true);

    state = toggleSelected(state, "a");
    expect(state.rows[0].selected).toBe(false);
    expect(blocking(state)).toBe(true); // nothing selected at all
  });

  it("refuses 下一步 while the request itself has no answer, even though every row looks ready", () => {
    // The 2026-12-11 hole: a validate round that died at the transport layer leaves the
    // rows exactly as they were, so the screen says "就绪" about tables nothing checked.
    const state = initialState([suggestion("a"), suggestion("b")]);
    expect(advanceBlocker(state)).toBe("");
    expect(advanceBlocker(state, { validating: true })).toBe("validating");
    expect(advanceBlocker(state, { missing: true })).toBe("validate_missing");

    // A running round wins over everything except an empty selection: it is what the
    // footer says right now, and its result is about to replace what is on screen.
    const red = mergeValidation(state, {
      ok: false,
      probe: false,
      tables: [
        {
          table: "a",
          ok: false,
          errors: [{ field: "content_columns", rule: "S2", message: "列 nope 不存在" }],
        },
      ],
    });
    expect(advanceBlocker(red, { validating: true })).toBe("validating");
    // No round running: the failed round still wins, because those red marks are older
    // than the failure — they describe a mapping nobody re-checked.
    expect(advanceBlocker(red, { missing: true })).toBe("validate_missing");
    expect(advanceBlocker(red)).toBe("table_errors");

    // Nothing selected outranks both: it is the one the operator fixes by clicking.
    expect(advanceBlocker(toggleSelected(toggleSelected(state, "a"), "b"), { missing: true })).toBe(
      "no_table",
    );
    expect(blocking(state, { missing: true })).toBe(true);
  });

  it("clears a verdict the moment its mapping changes", () => {
    let state = initialState([suggestion("a")]);
    state = mergeValidation(state, {
      ok: false,
      probe: false,
      tables: [{ table: "a", ok: false, errors: [{ field: "timestamp_column", rule: "S6", message: "类型不对" }] }],
    });
    expect(state.rows[0].errors).toHaveLength(1);

    state = editMapping(state, "a", { timestamp_column: "created_at" });
    expect(state.rows[0].errors).toEqual([]);
    expect(state.rows[0].checked).toBe(false);
    expect(state.rows[0].dirty).toBe(true);
    expect(state.rows[0].mapping.timestamp_column).toBe("created_at");
  });

  it("moves a row out of blocked when an identity column is typed in, and back when it is emptied", () => {
    // doc/410 §3.3: the remedy for "no derivable identity" is "name one". The status
    // is the server's derivation, so the wizard does not re-derive it — it tracks the
    // precondition the server's rules name: a non-empty identity makes the row a
    // candidate (unverified, unprobed, pickable), an empty one puts it back to blocked.
    let state = initialState([suggestion("kb_sop_articles"), blocked]);
    expect(summarize(state)).toMatchObject({ selectable: 1, blocked: 1, selected: 1 });

    state = editMapping(state, "kb_audit_log", { primary_key: ["ticket_ref"] });
    expect(state.rows[1].status).toBe("unverified");
    expect(state.rows[1].probed).toBe(false);
    expect(state.rows[1].dirty).toBe(true);
    // Still not checked on the operator's behalf: a hand-typed identity has to be
    // chosen for this submit, and the row only becomes pickable now.
    expect(state.rows[1].selected).toBe(false);
    expect(summarize(state)).toMatchObject({ selectable: 2, blocked: 0, selected: 1 });

    state = toggleSelected(state, "kb_audit_log");
    expect(state.rows[1].selected).toBe(true);

    // Emptying it again is not "keep the selection and let the server complain":
    // the row goes back to blocked and drops out of the submit set (server `40341`).
    state = editMapping(state, "kb_audit_log", { primary_key: ["  "] });
    expect(state.rows[1].status).toBe("blocked");
    expect(state.rows[1].selected).toBe(false);
    expect(buildTables(state).map((row) => row.table)).toEqual(["kb_sop_articles"]);
  });

  it("puts a repaired row back to blocked when the recommendation it restores has no identity", () => {
    let state = initialState([blocked]);
    state = editMapping(state, "kb_audit_log", { primary_key: ["ticket_ref"] });
    state = toggleSelected(state, "kb_audit_log");
    expect(state.rows[0].status).toBe("unverified");

    state = resetToSuggestion(state, "kb_audit_log");
    expect(state.rows[0].status).toBe("blocked");
    expect(state.rows[0].selected).toBe(false);
    expect(state.rows[0].dirty).toBe(false);
  });

  it("leaves hand-edited rows alone when everything is filled from the recommendation", () => {
    let state = initialState([suggestion("a"), suggestion("b")]);
    state = editMapping(state, "b", { content_columns: ["title"] });

    const result = applyAllRecommendations(state);
    expect(result.changed).toBe(1);
    expect(result.state.rows[0].dirty).toBe(false);
    expect(result.state.rows[1].mapping.content_columns).toEqual(["title"]);

    // Reset is the explicit way back for the row the operator did edit.
    const reset = resetToSuggestion(result.state, "b");
    expect(reset.rows[1].mapping.content_columns).toEqual(["title", "body"]);
    expect(reset.rows[1].dirty).toBe(false);
  });

  it("applies a mapping only to selected tables with an identical column set", () => {
    const twin = suggestion("kb_links", {
      columns: [
        { name: "body", type: "text" },
        { name: "id", type: "bigint" },
        { name: "title", type: "text" },
        { name: "updated_at", type: "timestamptz" },
      ],
    });
    const different = suggestion("kb_blobs", {
      columns: [
        { name: "id", type: "bigint" },
        { name: "sha", type: "text" },
      ],
    });
    let state = initialState([suggestion("a"), twin, different]);
    state = toggleSelected(state, "kb_blobs"); // selected but not homogeneous
    state = editMapping(state, "a", { metadata_columns: ["title"], content_columns: ["body"] });

    const result = applyHomogeneous(state, "a");
    expect(homogeneousTargets(state, "a")).toEqual(["kb_links"]);
    expect(result.applied).toEqual(["kb_links"]);
    expect(result.state.rows[1].mapping.content_columns).toEqual(["body"]);
    expect(result.state.rows[1].dirty).toBe(true);
    expect(result.state.rows[2].mapping.content_columns).toEqual(["title", "body"]);
    // The source row is not rewritten onto itself.
    expect(result.state.rows[0].mapping.metadata_columns).toEqual(["title"]);
  });

  it("filters by table name and by the rows that still want a human", () => {
    let state = initialState([
      suggestion("kb_sop_articles"),
      suggestion("kb_links", { status: "review" }),
      suggestion("kb_nostamp", { status: "unverified" }),
      blocked,
    ]);

    state = setOnlyAttention(state, true);
    expect(visibleRows(state).map((r) => r.table)).toEqual([
      "kb_links",
      "kb_nostamp",
      "kb_audit_log",
    ]);

    state = setQuery(state, "LINKS");
    expect(visibleRows(state).map((r) => r.table)).toEqual(["kb_links"]);

    state = setOnlyAttention(state, false);
    state = setQuery(state, "");
    expect(visibleRows(state)).toHaveLength(4);
  });

  it("only asks the server about rows that are selected and not already answered", () => {
    let state = initialState([suggestion("a"), suggestion("b")]);
    expect(rowsToValidate(state).map((r) => r.table)).toEqual(["a", "b"]);

    state = mergeValidation(state, { ok: true, probe: false, tables: [{ table: "a", ok: true }] });
    expect(rowsToValidate(state).map((r) => r.table)).toEqual(["b"]);

    state = editMapping(state, "a", { primary_key: ["title"] });
    expect(rowsToValidate(state).map((r) => r.table)).toEqual(["a", "b"]);
  });

  it("lets a probe re-ask the rows the automatic static pass already answered", () => {
    let state = initialState([suggestion("a"), suggestion("b")]);
    state = mergeValidation(state, {
      ok: true,
      probe: false,
      tables: [
        { table: "a", ok: true },
        { table: "b", ok: true },
      ],
    });

    // A static verdict is not a measurement, so nothing is "done" for a probe.
    expect(rowsToValidate(state).map((r) => r.table)).toEqual([]);
    expect(rowsToValidate(state, { probe: true }).map((r) => r.table)).toEqual(["a", "b"]);

    state = mergeValidation(state, { ok: true, probe: true, tables: [{ table: "a", ok: true }] });
    expect(state.rows.map((r) => r.probed)).toEqual([true, false]);
    expect(rowsToValidate(state, { probe: true }).map((r) => r.table)).toEqual(["b"]);

    // An edit invalidates the probe verdict with the static one, verdict list included.
    state = editMapping(state, "a", { primary_key: ["title"] });
    expect(state.rows[0].probed).toBe(false);
    expect(state.rows[0].probes).toEqual([]);
    expect(rowsToValidate(state, { probe: true }).map((r) => r.table)).toEqual(["a", "b"]);
  });

  it("drops stale probe lines when a mapping is reset or copied", () => {
    let state = initialState([suggestion("a"), suggestion("b")]);
    state = mergeValidation(state, {
      ok: true,
      probe: true,
      tables: [
        {
          table: "a",
          ok: true,
          probes: [{ field: "primary_key", verdict: "proven", examined_rows: 10 }],
        },
        {
          table: "b",
          ok: true,
          probes: [{ field: "primary_key", verdict: "proven", examined_rows: 10 }],
        },
      ],
    });
    state = applyHomogeneous(state, "a").state;
    expect(state.rows[1].probes).toEqual([]);
    expect(state.rows[1].probed).toBe(false);

    state = resetToSuggestion(state, "a");
    expect(state.rows[0].probes).toEqual([]);
    expect(state.rows[0].probed).toBe(false);
    expect(state.rows[0].checked).toBe(false);
  });

  it("summarizes size, pending work and what will be submitted", () => {
    let state = initialState([
      suggestion("kb_sop_articles", { estimated_rows: 10 }),
      suggestion("kb_big", { estimated_rows: LARGE_TABLE_ROWS + 1 }),
      suggestion("kb_unknown", { estimated_rows: 0 }),
      blocked,
    ]);
    state = toggleSelected(state, "kb_unknown");

    const summary = summarize(state);
    expect(summary).toMatchObject({
      selected: 2,
      estimatedDocs: LARGE_TABLE_ROWS + 11,
      estimateComplete: true,
      pending: 2,
    });
    expect(largeTables(state).map((r) => r.table)).toEqual(["kb_big"]);
    expect(hugeTables(state)).toEqual([]);

    state = toggleSelected(state, "kb_unknown");
    expect(summarize(state).estimateComplete).toBe(false);

    expect(buildTables(state)).toEqual([
      { table: "kb_sop_articles", ...mapping() },
      { table: "kb_big", ...mapping() },
      { table: "kb_unknown", ...mapping() },
    ]);
    expect(buildTables(state)[0]).not.toBe(state.rows[0].mapping);
  });

  it("takes the verdicts out of a 400 as well, which is the only reason its rows can speak", () => {
    const rows = [
      {
        table: "kb_articles",
        ok: false,
        errors: [
          {
            table: "kb_articles",
            field: "tables",
            rule: "S9",
            message: "单连接器最多 100 张表，当前 101 张",
          },
        ],
      },
    ];
    // doc/410 §7.4 / connector_validate.go: the 400 carries the same result in `data`.
    const limited = readValidateResponse({
      status: 400,
      payload: { code: 40344, message: "connector table count exceeds the limit", data: { ok: false, probe: false, tables: rows } },
    });
    expect(limited.result?.tables).toHaveLength(1);
    expect(limited.failure).toEqual({
      code: 40344,
      message: "connector table count exceeds the limit",
      tableLimit: true,
    });
    // …and merging it is what puts the Chinese row on screen.
    const merged = mergeValidation(initialState([suggestion("kb_articles")]), limited.result!);
    expect(merged.rows[0].errors[0].message).toBe("单连接器最多 100 张表，当前 101 张");
    expect(merged.rows[0].checked).toBe(true);
    expect(blocking(merged)).toBe(true);

    // A 200 is the same reading with no failure.
    const ok = readValidateResponse({
      status: 200,
      payload: { code: 0, data: { ok: true, probe: false, tables: rows } },
    });
    expect(ok.failure).toBeNull();
    expect(ok.result?.tables).toHaveLength(1);

    // Failures without a result shape must not clear the verdicts already on screen.
    const unreachable = readValidateResponse({
      status: 400,
      payload: { code: 40333, message: "invalid connector spec: host is empty" },
    });
    expect(unreachable.result).toBeNull();
    expect(unreachable.failure).toEqual({
      code: 40333,
      message: "invalid connector spec: host is empty",
      tableLimit: false,
    });
    expect(readValidateResponse({ status: 502 }).result).toBeNull();
  });

  it("takes the connection half of the spec from the provider's own scopes", () => {
    // doc/410 §9.2: the backend's `scope` decides, so a provider that adds a per-table
    // field does not need a matching change in the browser.
    const fields = [
      { key: "host" },
      { key: "port", scope: "connection" },
      { key: "table", scope: TABLE_FIELD_SCOPE },
      { key: "primary_key", scope: TABLE_FIELD_SCOPE },
      { key: "page_size" },
    ];
    expect(connectionSpecFields(fields).map((f) => f.key)).toEqual(["host", "port", "page_size"]);
    // A source with no scope at all keeps every field, so a provider that predates this
    // flag still renders a complete connection step.
    const unscoped: Array<{ key: string; scope?: string }> = [{ key: "root" }];
    expect(connectionSpecFields(unscoped)).toEqual(unscoped);
    expect(MAX_TABLES).toBe(100);
    expect(HUGE_TABLE_ROWS).toBeGreaterThan(LARGE_TABLE_ROWS);
  });

  it("reads and writes comma-separated field values the way the rest of the wizard does", () => {
    expect(parseColumnList(" id , updated_at ,, ")).toEqual(["id", "updated_at"]);
    expect(parseColumnList("")).toEqual([]);
    expect(formatColumnList(["title", "body"])).toBe("title, body");
    expect(formatColumnList(undefined)).toBe("");
  });

  it("expands exactly the row it was asked about", () => {
    let state = initialState([suggestion("a"), suggestion("b")]);
    state = toggleExpanded(state, "b");
    expect(state.rows.map((r) => r.expanded)).toEqual([false, true]);
  });
});
