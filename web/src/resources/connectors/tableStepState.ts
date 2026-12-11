/**
 * The wizard's third step, as data (doc/410 §9.2).
 *
 * Everything about "which tables are picked, which ones need a look, and what
 * gets submitted" lives here as pure functions, because it is the only piece of
 * this UI with rules that can be wrong in a way the screen does not show:
 * select-all must not count a table nobody can pick, "apply the recommendation"
 * must not quietly overwrite the two rows the operator edited by hand, and
 * "copy this mapping to look-alike tables" must not touch a table whose column
 * names merely look similar. A React component would hide all three behind a
 * click, and a rule hidden behind a click is a rule nobody tests.
 */

/** One table's mapping, in the field names `spec` already uses (doc/410 §8.1). */
export interface TableMapping {
  primary_key: string[];
  content_columns: string[];
  content_all: boolean;
  timestamp_column: string;
  metadata_columns: string[];
  soft_delete_column: string;
  soft_delete_values: string[];
  exclude_columns: string[];
}

export interface ColumnInfo {
  name: string;
  type: string;
}

export interface SuggestionReason {
  field: string;
  rule: string;
  confidence: string;
  text: string;
}

/** `status` is one of ready | review | unverified | blocked (server-derived). */
export type TableSuggestionStatus = "ready" | "review" | "unverified" | "blocked";

/** One row of `POST /connectors/tables/suggest`. */
export interface TableSuggestion {
  table: string;
  kind: string;
  estimated_rows?: number;
  columns: ColumnInfo[];
  mapping: TableMapping;
  reasons: SuggestionReason[];
  status: TableSuggestionStatus;
}

/** One field-level problem from `POST /connectors/tables/validate` (§7.1). */
export interface MappingProblem {
  table?: string;
  field: string;
  rule: string;
  message: string;
}

/** One measured probe conclusion: proven | sampled | not_checked (§7.2). */
export interface ProbeCheck {
  field: string;
  verdict: string;
  examined_rows: number;
  duplicates?: string[];
  null_rows?: number;
  note?: string;
}

export interface ValidatedTable {
  table: string;
  ok: boolean;
  estimated_rows?: number;
  primary_key?: string[];
  warnings?: string[];
  errors?: MappingProblem[];
  probes?: ProbeCheck[];
}

export interface ValidateResult {
  ok: boolean;
  probe: boolean;
  tables: ValidatedTable[];
  summary?: Record<string, number>;
}

/** One table in the step: the suggestion it started from, and where it is now. */
export interface TableRow {
  table: string;
  kind: string;
  columns: ColumnInfo[];
  estimatedRows: number;
  status: TableSuggestionStatus;
  reasons: SuggestionReason[];
  /** The mapping the server recommended; never mutated, so "按推荐" can restore it. */
  suggested: TableMapping;
  /** The mapping that will be submitted. */
  mapping: TableMapping;
  selected: boolean;
  /** Edited since the last verdict, so the shown verdict no longer describes it. */
  dirty: boolean;
  /** Worse-first list for the row header: "需确认 2 处". */
  errors: MappingProblem[];
  probes: ProbeCheck[];
  /** True once this mapping has a verdict from the server (static or probed). */
  checked: boolean;
  /** The verdict came from a real probe, not just the static rules. */
  probed: boolean;
  expanded: boolean;
}

export interface TableStepState {
  rows: TableRow[];
  query: string;
  onlyAttention: boolean;
}

/** Size hints (doc/410 §9.3): warn at 50k, ask again at 5M. */
export const LARGE_TABLE_ROWS = 50_000;
export const HUGE_TABLE_ROWS = 5_000_000;

/** One connector may hold this many tables; the server refuses more with 40344. */
export const MAX_TABLES = 100;

/** doc/410 §9.2: the scope value the provider metadata uses for a per-table field. */
export const TABLE_FIELD_SCOPE = "table";

/**
 * The connection half of a provider's spec fields, for the connection step.
 *
 * The split is the backend's answer (`FieldSpec.scope`), not a list kept here: a
 * constant in the browser would be a second opinion about which field is per-table,
 * and the two would drift the first time a provider adds a field. An unset scope
 * means connection-scoped — that is the provider contract's default (doc/410 §9.2).
 */
export function connectionSpecFields<T extends { scope?: string }>(fields: T[]): T[] {
  return fields.filter((f) => f.scope !== TABLE_FIELD_SCOPE);
}

function cloneMapping(m: TableMapping): TableMapping {
  return {
    primary_key: [...(m.primary_key ?? [])],
    content_columns: [...(m.content_columns ?? [])],
    content_all: Boolean(m.content_all),
    timestamp_column: m.timestamp_column ?? "",
    metadata_columns: [...(m.metadata_columns ?? [])],
    soft_delete_column: m.soft_delete_column ?? "",
    soft_delete_values: [...(m.soft_delete_values ?? [])],
    exclude_columns: [...(m.exclude_columns ?? [])],
  };
}

/** Splits a comma-separated field the way the rest of the wizard reads lists. */
export function parseColumnList(value: string): string[] {
  return value
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part.length > 0);
}

export function formatColumnList(values: string[] | undefined): string {
  return (values ?? []).join(", ");
}

/** "has an identity" as the server reads it: at least one non-blank column name. */
function hasIdentityColumns(mapping: TableMapping): boolean {
  return mapping.primary_key.some((column) => column.trim().length > 0);
}

/**
 * Default selection: everything the operator can actually pick.
 *
 * `blocked` means "no identity column could be derived", so selecting it by
 * default would let a first submit fail on a table nobody chose to look at. It
 * stays visible — hiding it would make the source look smaller than it is — and
 * P5's "待纳入" entry is where it gets an identity.
 */
export function initialState(tables: TableSuggestion[]): TableStepState {
  return {
    rows: tables.map((t) => ({
      table: t.table,
      kind: t.kind || "table",
      columns: t.columns ?? [],
      estimatedRows: t.estimated_rows ?? 0,
      status: t.status ?? "unverified",
      reasons: t.reasons ?? [],
      suggested: cloneMapping(t.mapping),
      mapping: cloneMapping(t.mapping),
      selected: (t.status ?? "unverified") !== "blocked",
      dirty: false,
      errors: [],
      probes: [],
      checked: false,
      probed: false,
      expanded: false,
    })),
    query: "",
    onlyAttention: false,
  };
}

function mapRow(state: TableStepState, table: string, fn: (row: TableRow) => TableRow): TableStepState {
  return { ...state, rows: state.rows.map((row) => (row.table === table ? fn(row) : row)) };
}

export function setQuery(state: TableStepState, query: string): TableStepState {
  return { ...state, query };
}

export function setOnlyAttention(state: TableStepState, onlyAttention: boolean): TableStepState {
  return { ...state, onlyAttention };
}

export function toggleSelected(state: TableStepState, table: string): TableStepState {
  return mapRow(state, table, (row) =>
    row.status === "blocked" ? row : { ...row, selected: !row.selected },
  );
}

export function selectableRows(state: TableStepState): TableRow[] {
  return state.rows.filter((row) => row.status !== "blocked");
}

export function allSelectableSelected(state: TableStepState): boolean {
  const selectable = selectableRows(state);
  return selectable.length > 0 && selectable.every((row) => row.selected);
}

export function someSelectableSelected(state: TableStepState): boolean {
  return selectableRows(state).some((row) => row.selected);
}

/**
 * Select-all is tri-state over the pickable rows: "已选 6/8" must be able to read
 * 8/8, and a source whose only tables are blocked must not read as "everything
 * selected" while the submit is empty.
 */
export function toggleAll(state: TableStepState): TableStepState {
  const select = !allSelectableSelected(state);
  return {
    ...state,
    rows: state.rows.map((row) => (row.status === "blocked" ? row : { ...row, selected: select })),
  };
}

/**
 * An edit invalidates the shown verdict: keeping a green "主键唯一性 已通过" next to a
 * field the operator just changed is the one lie this step must never tell.
 *
 * The identity field is also what moves a row out of `blocked` (doc/410 §3.3: the
 * remedy for "no derivable identity" is "指定身份列"). The status itself is the
 * server's derivation from the catalog, so the wizard does not pretend to re-derive
 * it; it tracks the precondition the server's own rules name instead: a non-empty
 * identity makes the row a candidate (`unverified`, selectable, still unprobed),
 * and emptying it again puts the row back to `blocked` and drops the selection,
 * because a selected row without an identity cannot be saved (server `40341`, S3).
 */
export function editMapping(
  state: TableStepState,
  table: string,
  patch: Partial<TableMapping>,
): TableStepState {
  return mapRow(state, table, (row) => {
    const mapping = cloneMapping({ ...row.mapping, ...patch });
    const hasIdentity = hasIdentityColumns(mapping);
    let status = row.status;
    if (!hasIdentity && status !== "blocked") status = "blocked";
    if (hasIdentity && status === "blocked") status = "unverified";
    return {
      ...row,
      status,
      selected: status === "blocked" ? false : row.selected,
      mapping,
      dirty: true,
      checked: false,
      probed: false,
      errors: [],
      probes: [],
    };
  });
}

export function toggleExpanded(state: TableStepState, table: string): TableStepState {
  return mapRow(state, table, (row) => ({ ...row, expanded: !row.expanded }));
}

/**
 * "按推荐重置" restores the server's mapping, so it also restores the status that
 * mapping implies: a suggestion without an identity is a `blocked` row again, and
 * a row that never had one cannot stay selected just because it was a moment ago.
 */
export function resetToSuggestion(state: TableStepState, table: string): TableStepState {
  return mapRow(state, table, (row) => {
    const mapping = cloneMapping(row.suggested);
    const hasIdentity = hasIdentityColumns(mapping);
    let status = row.status;
    if (!hasIdentity && status !== "blocked") status = "blocked";
    if (hasIdentity && status === "blocked") status = "unverified";
    return {
      ...row,
      status,
      selected: status === "blocked" ? false : row.selected,
      mapping,
      dirty: false,
      checked: false,
      probed: false,
      errors: [],
      probes: [],
    };
  });
}

/** "全部按推荐" only repairs rows nobody touched; a hand edit is an opinion. */
export function applyAllRecommendations(state: TableStepState): {
  state: TableStepState;
  changed: number;
} {
  let changed = 0;
  const rows = state.rows.map((row) => {
    if (row.dirty) return row;
    changed += 1;
    return {
      ...row,
      mapping: cloneMapping(row.suggested),
      checked: false,
      probed: false,
      errors: [],
      probes: [],
    };
  });
  return { state: { ...state, rows }, changed };
}

function columnSignature(row: TableRow): string {
  return row.columns
    .map((c) => c.name)
    .sort()
    .join("\u0000");
}

/**
 * "把这张表的映射套用到同构表": only tables whose column-name set is identical,
 * and only among the selected ones. Column names are the whole definition of
 * homogeneous here (doc/410 §6.8) — a table with one extra column is not a
 * look-alike, it is a different table, and copying onto it would produce a
 * mapping the static rules reject (S2) one row at a time.
 */
export function homogeneousTargets(state: TableStepState, table: string): string[] {
  const source = state.rows.find((row) => row.table === table);
  if (!source) return [];
  const signature = columnSignature(source);
  return state.rows
    .filter(
      (row) =>
        row.table !== source.table &&
        row.selected &&
        row.status !== "blocked" &&
        columnSignature(row) === signature,
    )
    .map((row) => row.table);
}

export function applyHomogeneous(
  state: TableStepState,
  table: string,
): { state: TableStepState; applied: string[] } {
  const source = state.rows.find((row) => row.table === table);
  if (!source) return { state, applied: [] };
  const targets = new Set(homogeneousTargets(state, table));
  const applied: string[] = [];
  const rows = state.rows.map((row) => {
    if (!targets.has(row.table)) return row;
    applied.push(row.table);
    return {
      ...row,
      mapping: cloneMapping(source.mapping),
      dirty: true,
      checked: false,
      probed: false,
      errors: [],
      probes: [],
    };
  });
  return { state: { ...state, rows }, applied };
}

/** One validate round as the HTTP layer hands it over (`validateStatus` left open). */
export interface ValidateResponse {
  status: number;
  /** The envelope; its `data` is a `ValidateResult` on 200 **and, unchanged, on 400**. */
  payload?: { code?: number; message?: string; data?: unknown };
}

export interface ValidateReading {
  /** Verdicts to merge into the rows. Present on a 400 too — that is the point. */
  result: ValidateResult | null;
  /** Why the round failed, or null when it succeeded. */
  failure: { code: number; message: string; tableLimit: boolean } | null;
}

/**
 * Splits one validate response into «what goes on the rows» and «what goes on top».
 *
 * A failed round is not an empty answer: the server puts the same
 * `ConnectorValidateResult` in `data` on 400 (internal/service/connector_validate.go:
 * one shape, only the status decides whether the save button stays disabled). Reading
 * only `message` is what made a 101-table submission show one English sentence while
 * 101 Chinese `S9` rows sat unused in the body.
 *
 * `data` counts as verdicts only when it really carries `tables[]`. Most failures bring
 * no data at all (40333 with a spec error, 40060 with a malformed body), and inventing
 * an empty result for them would wipe the verdicts the rows already had.
 */
export function readValidateResponse(res: ValidateResponse): ValidateReading {
  const payload = res.payload;
  const data = payload?.data as ValidateResult | undefined;
  const result = data && typeof data === "object" && Array.isArray(data.tables) ? data : null;
  const code = payload?.code ?? res.status;
  const failed = res.status >= 300 || !payload || code !== 0;
  return {
    result,
    // 40344 is the table-count refusal: its own sentence is English and carries no
    // number, while the rows carry `S9`「单连接器最多 N 张表，当前 M 张」.
    failure: failed ? { code, message: payload?.message ?? "", tableLimit: code === 40344 } : null,
  };
}

/** Attaches a validate answer to the rows it describes, and leaves the rest alone. */
export function mergeValidation(state: TableStepState, result: ValidateResult): TableStepState {
  const byTable = new Map(result.tables.map((t) => [t.table, t]));
  return {
    ...state,
    rows: state.rows.map((row) => {
      const verdict = byTable.get(row.table);
      if (!verdict) return row;
      return {
        ...row,
        errors: verdict.errors ?? [],
        probes: verdict.probes ?? [],
        checked: true,
        probed: result.probe === true,
        dirty: false,
      };
    }),
  };
}

/**
 * Rows a validate round will ask about: selected, and not already answered.
 *
 * `probe: true` also re-asks the rows that only passed the static rules — a
 * static pass is a promise about the catalog, not a measurement, and the wizard
 * runs it automatically on entry, so without this escalation the operator could
 * never reach the probe at all (doc/410 §9.3).
 */
export function rowsToValidate(state: TableStepState, opts: { probe?: boolean } = {}): TableRow[] {
  return state.rows.filter((row) => {
    if (!row.selected) return false;
    if (row.dirty || !row.checked) return true;
    return opts.probe === true && !row.probed;
  });
}

export interface TableStepSummary {
  selected: number;
  selectable: number;
  blocked: number;
  estimatedDocs: number;
  /** Every selected row has a known row estimate, so the total is not a lower bound. */
  estimateComplete: boolean;
  attention: number;
  pending: number;
  errors: number;
}

export function summarize(state: TableStepState): TableStepSummary {
  const selected = state.rows.filter((row) => row.selected);
  const summary: TableStepSummary = {
    selected: selected.length,
    selectable: selectableRows(state).length,
    blocked: state.rows.filter((row) => row.status === "blocked").length,
    estimatedDocs: 0,
    estimateComplete: true,
    attention: 0,
    pending: 0,
    errors: 0,
  };
  for (const row of selected) {
    summary.estimatedDocs += Math.max(0, row.estimatedRows);
    if (row.estimatedRows <= 0) summary.estimateComplete = false;
    if (row.errors.length > 0) summary.errors += 1;
    if (!row.checked || row.dirty) summary.pending += 1;
  }
  summary.attention = state.rows.filter(needsAttention).length;
  return summary;
}

/** "只看需确认" filter: the rows after the defaults that are not simply fine. */
export function needsAttention(row: TableRow): boolean {
  return row.errors.length > 0 || row.status === "review" || row.status === "unverified" || row.status === "blocked";
}

export function visibleRows(state: TableStepState): TableRow[] {
  const query = state.query.trim().toLowerCase();
  return state.rows.filter((row) => {
    if (query && !row.table.toLowerCase().includes(query)) return false;
    if (state.onlyAttention && !needsAttention(row)) return false;
    return true;
  });
}

/**
 * Whether "下一步" may move on. A table with a static error cannot be saved
 * (the server would refuse it with 40341 anyway, one table at a time), and an
 * empty selection is not a multi-table connector. A row that is merely
 * unprobed is not blocking: the probe answers "is this key unique in the data",
 * the save path re-checks it, and refusing to move on would make a 200-table
 * source feel broken.
 *
 * The request has a state of its own, and it is not visible on any row: a round
 * that failed at the transport layer (or answered without `data.tables[]`) leaves
 * every row looking "就绪" while nothing was actually checked. That is why the
 * gate takes `validate` — being unverified is not the same as being fine, and the
 * step-2 rule ("test the connection first") is the same rule (doc/410 §8.7).
 */
export type AdvanceBlocker = "" | "no_table" | "table_errors" | "validate_missing" | "validating";

/** States of the last validation round that live outside the rows. */
export interface ValidateGate {
  /** A round is in flight: the screen has no verdict for this selection yet. */
  validating?: boolean;
  /** The last round ended without a verdict, so nothing on screen is fresh. */
  missing?: boolean;
}

/**
 * Why "下一步" is refused, in a form the caller can turn into a sentence.
 *
 * The order is the order the operator can act on: nothing selected is the most
 * concrete; a running round explains the disabled button *right now*; "the check
 * never finished" comes before the red marks, because those marks are older than
 * the failed round and may no longer describe the current mapping.
 */
export function advanceBlocker(state: TableStepState, gate: ValidateGate = {}): AdvanceBlocker {
  const selected = state.rows.filter((row) => row.selected);
  if (selected.length === 0) return "no_table";
  if (gate.validating) return "validating";
  if (gate.missing) return "validate_missing";
  if (selected.some((row) => row.errors.length > 0)) return "table_errors";
  return "";
}

export function blocking(state: TableStepState, gate: ValidateGate = {}): boolean {
  return advanceBlocker(state, gate) !== "";
}

/** Tables big enough to warn about, and the ones that need a second look. */
export function largeTables(state: TableStepState): TableRow[] {
  return state.rows.filter((row) => row.selected && row.estimatedRows > LARGE_TABLE_ROWS);
}

export function hugeTables(state: TableStepState): TableRow[] {
  return state.rows.filter((row) => row.selected && row.estimatedRows > HUGE_TABLE_ROWS);
}

/** The `tables` half of the spec a v2 connector is created with. */
export function buildTables(state: TableStepState): Array<{ table: string } & TableMapping> {
  return state.rows
    .filter((row) => row.selected)
    .map((row) => ({ table: row.table, ...cloneMapping(row.mapping) }));
}
