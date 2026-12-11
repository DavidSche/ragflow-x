import { useEffect, useId, useRef } from "react";
import { ChevronDown, ChevronUp } from "lucide-react";
import { useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import { isRowMoveKey } from "./useRovingRows";
import {
  LARGE_TABLE_ROWS,
  HUGE_TABLE_ROWS,
  formatColumnList,
  parseColumnList,
  type ColumnInfo,
  type MappingProblem,
  type ProbeCheck,
  type TableMapping,
  type TableRow,
} from "./tableStepState";

export interface TableMappingRowProps {
  row: TableRow;
  /** Selected look-alike tables the "套用到同构表" button would rewrite. */
  homogeneousCount: number;
  onToggleSelected: () => void;
  onToggleExpanded: () => void;
  onEdit: (patch: Partial<TableMapping>) => void;
  onReset: () => void;
  onApplyHomogeneous: () => void;
  /** Callback ref so the list can move DOM focus onto this row (doc/410 §9.6). */
  rowRef?: (node: HTMLTableRowElement | null) => void;
  /** 0 for the one row that owns the list's Tab stop, -1 for the rest. */
  tabIndex?: number;
  /** Arrow-key cursor asked for one of ↑/↓/Home/End; the list owns the cursor. */
  onNavigate?: (key: "ArrowUp" | "ArrowDown" | "Home" | "End") => void;
  /** The row received focus, by Tab, click or the cursor moving onto it. */
  onActivate?: () => void;
}

const num = new Intl.NumberFormat("zh-CN");

/** 12,345 / 12.3 万 / 1,200 万 — a row count a human can size up at a glance. */
export function formatRowCount(rows: number): string {
  if (!rows || rows <= 0) return "—";
  if (rows >= 100_000_000) return `${(rows / 100_000_000).toFixed(1)} 亿`;
  if (rows >= 10_000) return `${(rows / 10_000).toFixed(rows >= 1_000_000 ? 0 : 1)} 万`;
  return num.format(rows);
}

function statusVariant(status: TableRow["status"]): "default" | "secondary" | "destructive" | "outline" {
  if (status === "blocked") return "destructive";
  if (status === "ready") return "secondary";
  return "outline";
}

function statusLabelKey(status: TableRow["status"]): string {
  return `connectors.wizard.tables.status_${status}`;
}

function errorsFor(errors: MappingProblem[], field: string): MappingProblem[] {
  return errors.filter((problem) => problem.field === field);
}

/** Every mapping field the editor below actually draws an input for. */
const ROW_FIELDS = new Set([
  "primary_key",
  "content_columns",
  "timestamp_column",
  "metadata_columns",
  "soft_delete_column",
  "soft_delete_values",
  "exclude_columns",
]);

/**
 * The field's problems, under a stable id so the input can point at them with
 * `aria-describedby` (doc/410 §9.6). Without the id a screen reader only says
 * "invalid" and never reads why; with it the sentence the operator needs is part
 * of the field it belongs to.
 */
function FieldError({ problems, id }: { problems: MappingProblem[]; id?: string }) {
  if (problems.length === 0) return null;
  return (
    <div id={id} data-field-errors={problems.length}>
      {problems.map((problem, index) => (
        // data-rule carries the S/P rule code: the e2e suite locates a message by it,
        // so the code stays attached to the sentence it explains (doc/410 §7.1).
        <p
          key={`${problem.rule}:${index}`}
          data-rule={problem.rule}
          className="text-xs text-destructive"
        >
          {problem.message}
        </p>
      ))}
    </div>
  );
}

function ColumnChips({ values }: { values: string[] }) {
  if (values.length === 0) return <span className="text-muted-foreground">—</span>;
  return (
    <span className="flex flex-wrap gap-1">
      {values.map((value) => (
        <code key={value} className="rounded bg-muted px-1 py-0.5 text-xs">
          {value}
        </code>
      ))}
    </span>
  );
}

function ListInput({
  label,
  hint,
  value,
  problems,
  disabled,
  onChange,
}: {
  label: string;
  hint?: string;
  value: string[];
  problems: MappingProblem[];
  disabled?: boolean;
  onChange: (next: string[]) => void;
}) {
  const fieldID = useId();
  const hintID = `${fieldID}-hint`;
  const errorID = `${fieldID}-error`;
  // The name stays the label alone; the hint and the problems are described by,
  // not part of it — otherwise the accessible name reads "主键 逗号分隔 主键不能为空".
  const describedBy = [hint ? hintID : "", problems.length > 0 ? errorID : ""].filter(Boolean).join(" ");
  return (
    <div className="space-y-1 text-sm">
      <label htmlFor={fieldID} className="block font-medium">
        {label}
      </label>
      <Input
        id={fieldID}
        value={formatColumnList(value)}
        disabled={disabled}
        aria-invalid={problems.length > 0 ? "true" : undefined}
        aria-describedby={describedBy === "" ? undefined : describedBy}
        onChange={(event) => onChange(parseColumnList(event.target.value))}
      />
      {hint ? (
        <span id={hintID} className="block text-xs text-muted-foreground">
          {hint}
        </span>
      ) : null}
      <FieldError problems={problems} id={errorID} />
    </div>
  );
}

function ColumnSelect({
  label,
  value,
  columns,
  problems,
  emptyLabel,
  onChange,
}: {
  label: string;
  value: string;
  columns: ColumnInfo[];
  problems: MappingProblem[];
  emptyLabel: string;
  onChange: (next: string) => void;
}) {
  // A column the source no longer has (schema drift) stays selected so the row
  // shows the stale name instead of silently reading as "不设".
  const stale = value !== "" && !columns.some((column) => column.name === value);
  const fieldID = useId();
  const errorID = `${fieldID}-error`;
  return (
    <div className="space-y-1 text-sm">
      <label htmlFor={fieldID} className="block font-medium">
        {label}
      </label>
      <select
        id={fieldID}
        className="h-9 w-full rounded-md border bg-background px-3 text-sm"
        value={value}
        aria-invalid={problems.length > 0 ? "true" : undefined}
        aria-describedby={problems.length > 0 ? errorID : undefined}
        onChange={(event) => onChange(event.target.value)}
      >
        <option value="">{emptyLabel}</option>
        {columns.map((column) => (
          <option key={column.name} value={column.name}>
            {column.name} · {column.type}
          </option>
        ))}
        {stale ? <option value={value}>{value} · {`（已不存在）`}</option> : null}
      </select>
      <FieldError problems={problems} id={errorID} />
    </div>
  );
}

function ProbeLine({ check }: { check: ProbeCheck }) {
  const t = useTranslate();
  const tone =
    check.verdict === "proven"
      ? "text-emerald-600"
      : check.verdict === "sampled"
        ? "text-amber-600"
        : "text-muted-foreground";
  const label = t(
    check.field === "content_columns"
      ? "connectors.wizard.tables.probe_content_columns"
      : "connectors.wizard.tables.probe_primary_key",
  );
  return (
    <span
      className={cn("text-xs", tone)}
      data-probe-field={check.field}
      data-probe-verdict={check.verdict}
    >
      {label}：{t(`connectors.wizard.tables.verdict_${check.verdict}`)}（
      {t("connectors.wizard.tables.probe_rows", { count: check.examined_rows })}）
      {check.duplicates?.length ? ` · ${check.duplicates.join("、")}` : ""}
      {check.note ? ` · ${check.note}` : ""}
    </span>
  );
}

/**
 * TableMappingRow – one table in the step's list, plus its inline editor
 * (doc/410 §9.3).
 *
 * Collapsed it answers the four questions the operator actually has while
 * scanning fifty tables: is this the row count I expect, what identifies a
 * record, what goes into the document, and is anything still wrong with it. The
 * editor opens on demand because a list where every row is a form is a list
 * nobody can scan.
 */
export function TableMappingRow({
  row,
  homogeneousCount,
  onToggleSelected,
  onToggleExpanded,
  onEdit,
  onReset,
  onApplyHomogeneous,
  rowRef,
  tabIndex = -1,
  onNavigate,
  onActivate,
}: TableMappingRowProps) {
  const t = useTranslate();
  const oversized = row.estimatedRows > LARGE_TABLE_ROWS;
  const huge = row.estimatedRows > HUGE_TABLE_ROWS;
  const blocked = row.status === "blocked";
  // Verdicts that belong to the request instead of one mapping field (see the editor).
  const requestWide = row.errors.filter((problem) => !ROW_FIELDS.has(problem.field));

  const rowNode = useRef<HTMLTableRowElement | null>(null);
  const editorNode = useRef<HTMLTableRowElement | null>(null);
  const editorID = useId();
  // Focus has to move after React renders (or unmounts) the editor row, so the
  // request is recorded here and honoured by the effect below.
  const wantEditorFocus = useRef(false);
  const wantRowFocus = useRef(false);

  useEffect(() => {
    if (row.expanded && wantEditorFocus.current) {
      wantEditorFocus.current = false;
      editorNode.current?.querySelector<HTMLElement>("input, select, button")?.focus();
      return;
    }
    if (!row.expanded && wantRowFocus.current) {
      wantRowFocus.current = false;
      rowNode.current?.focus();
    }
  }, [row.expanded]);

  const setRowNode = (node: HTMLTableRowElement | null) => {
    rowNode.current = node;
    rowRef?.(node);
  };

  // Keys pressed inside a control keep their native meaning; the row only answers
  // when the row itself has focus (doc/410 §9.6: ↑/↓ 行移动、Space 勾选、Enter 展开).
  const handleRowKeyDown = (event: React.KeyboardEvent<HTMLTableRowElement>) => {
    if (event.target !== event.currentTarget) return;
    if (isRowMoveKey(event.key)) {
      event.preventDefault();
      onNavigate?.(event.key);
      return;
    }
    if (event.key === " ") {
      event.preventDefault();
      if (!blocked) onToggleSelected();
      return;
    }
    if (event.key === "Enter") {
      event.preventDefault();
      wantEditorFocus.current = !row.expanded;
      onToggleExpanded();
    }
  };

  // Escape closes the editor and hands the cursor back to its row, so the
  // operator never lands on a detached element after the editor unmounts.
  //
  // The listener is native on `window` in the capture phase on purpose. The editor
  // lives inside a Radix dialog, and Radix closes the dialog from a *document*
  // capture listener on Escape; anything registered lower (a React handler on the
  // row, or a listener on the row itself) runs after it and the first Escape would
  // throw the whole wizard away instead of folding one row's editor. Capture runs
  // window → document, so stopping here is the innermost-first dismiss the nested
  // widget is supposed to have — and it only applies while the key came from this
  // row's editor.
  useEffect(() => {
    const node = editorNode.current;
    if (!row.expanded || !node) return;
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      const target = event.target as Node | null;
      if (!target || !node.contains(target)) return;
      event.preventDefault();
      event.stopPropagation();
      wantRowFocus.current = true;
      onToggleExpanded();
    };
    window.addEventListener("keydown", onEscape, true);
    return () => window.removeEventListener("keydown", onEscape, true);
  }, [row.expanded, onToggleExpanded]);

  return (
    <>
      <tr
        ref={setRowNode}
        tabIndex={tabIndex}
        onFocus={onActivate}
        onKeyDown={handleRowKeyDown}
        className={cn(
          "border-t align-top outline-none focus-visible:ring-2 focus-visible:ring-focus-ring focus-visible:ring-inset",
          !row.selected && "text-muted-foreground",
          row.expanded && "bg-muted/30",
        )}
        data-table={row.table}
        data-selected={row.selected ? "true" : "false"}
        data-status={row.status}
        data-row-active={tabIndex === 0 ? "true" : "false"}
      >
        <td className="p-2">
          <div className="flex items-start gap-2">
            <Checkbox
              checked={row.selected}
              disabled={blocked}
              tabIndex={-1}
              aria-label={t("connectors.wizard.tables.select_row", { table: row.table })}
              onCheckedChange={onToggleSelected}
            />
            <div className="space-y-1">
              <code className="break-all text-xs font-medium">{row.table}</code>
              <div className="flex flex-wrap gap-1">
                <Badge variant={statusVariant(row.status)}>{t(statusLabelKey(row.status))}</Badge>
                {row.errors.length > 0 ? (
                  <Badge variant="destructive" data-error-count={row.errors.length}>
                    {t("connectors.wizard.tables.error_count", { count: row.errors.length })}
                  </Badge>
                ) : null}
                {row.dirty ? (
                  <Badge variant="outline">{t("connectors.wizard.tables.dirty")}</Badge>
                ) : null}
              </div>
            </div>
          </div>
        </td>
        <td className={cn("p-2 whitespace-nowrap text-xs", oversized && "text-amber-600", huge && "text-destructive")}>
          {formatRowCount(row.estimatedRows)}
        </td>
        <td className="p-2">
          <ColumnChips values={row.mapping.primary_key} />
        </td>
        <td className="p-2">
          {row.mapping.content_all ? (
            <span className="text-xs">{t("connectors.wizard.tables.content_all_short")}</span>
          ) : (
            <ColumnChips values={row.mapping.content_columns} />
          )}
        </td>
        <td className="p-2">
          {row.mapping.timestamp_column ? (
            <code className="text-xs">{row.mapping.timestamp_column}</code>
          ) : (
            <span className="text-muted-foreground text-xs">{t("connectors.wizard.tables.no_timestamp")}</span>
          )}
        </td>
        <td className="p-2">
          <Button
            size="sm"
            variant="ghost"
            tabIndex={-1}
            aria-expanded={row.expanded}
            aria-controls={row.expanded ? editorID : undefined}
            aria-label={t("connectors.wizard.tables.edit_row", { table: row.table })}
            onClick={onToggleExpanded}
          >
            {row.expanded ? <ChevronUp /> : <ChevronDown />}
            {row.expanded ? t("connectors.wizard.tables.collapse") : t("connectors.wizard.tables.expand")}
          </Button>
        </td>
      </tr>
      {row.expanded ? (
        <tr
          ref={editorNode}
          id={editorID}
          className="border-t bg-muted/20"
          data-table-editor={row.table}
        >
          <td colSpan={6} className="p-3">
            {/*
             * Problems about the request rather than one field — S9's table-count
             * refusal is the one that reaches here in bulk — carry a `field` no input
             * owns, so the per-field slots below dropped them: 101 rows showed
             * 「需确认 1 处」 and expanding one explained nothing (2026-12-11).
             */}
            {requestWide.length > 0 ? (
              <div className="mb-3" data-request-errors={requestWide.length}>
                <FieldError problems={requestWide} />
              </div>
            ) : null}
            <div className="grid gap-3 sm:grid-cols-2">
              <ListInput
                label={t("connectors.wizard.tables.primary_key")}
                hint={t("connectors.wizard.tables.primary_key_hint")}
                value={row.mapping.primary_key}
                problems={errorsFor(row.errors, "primary_key")}
                onChange={(next) => onEdit({ primary_key: next })}
              />
              <div className="space-y-1">
                <label className="flex items-center gap-2 text-sm">
                  <Checkbox
                    checked={row.mapping.content_all}
                    onCheckedChange={(checked) => onEdit({ content_all: checked === true })}
                  />
                  {t("connectors.wizard.tables.content_all")}
                </label>
                <ListInput
                  label={t("connectors.wizard.tables.content_columns")}
                  value={row.mapping.content_columns}
                  disabled={row.mapping.content_all}
                  problems={errorsFor(row.errors, "content_columns")}
                  onChange={(next) => onEdit({ content_columns: next })}
                />
              </div>
              <ColumnSelect
                label={t("connectors.wizard.tables.timestamp_column")}
                value={row.mapping.timestamp_column}
                columns={row.columns}
                problems={errorsFor(row.errors, "timestamp_column")}
                emptyLabel={t("connectors.wizard.tables.no_timestamp")}
                onChange={(next) => onEdit({ timestamp_column: next })}
              />
              <ListInput
                label={t("connectors.wizard.tables.metadata_columns")}
                hint={t("connectors.wizard.tables.metadata_hint")}
                value={row.mapping.metadata_columns}
                problems={errorsFor(row.errors, "metadata_columns")}
                onChange={(next) => onEdit({ metadata_columns: next })}
              />
              <div className="space-y-1">
                <ColumnSelect
                  label={t("connectors.wizard.tables.soft_delete_column")}
                  value={row.mapping.soft_delete_column}
                  columns={row.columns}
                  problems={errorsFor(row.errors, "soft_delete_column")}
                  emptyLabel={t("connectors.wizard.tables.no_soft_delete")}
                  onChange={(next) => onEdit({ soft_delete_column: next })}
                />
                {row.mapping.soft_delete_column ? (
                  <ListInput
                    label={t("connectors.wizard.tables.soft_delete_values")}
                    value={row.mapping.soft_delete_values}
                    problems={errorsFor(row.errors, "soft_delete_values")}
                    onChange={(next) => onEdit({ soft_delete_values: next })}
                  />
                ) : null}
              </div>
              <ListInput
                label={t("connectors.wizard.tables.exclude_columns")}
                hint={t("connectors.wizard.tables.exclude_hint")}
                value={row.mapping.exclude_columns}
                problems={errorsFor(row.errors, "exclude_columns")}
                onChange={(next) => onEdit({ exclude_columns: next })}
              />
            </div>

            <div className="mt-3 space-y-2">
              {row.reasons.length > 0 ? (
                <ul className="space-y-0.5 text-xs text-muted-foreground">
                  {row.reasons.map((reason, index) => (
                    <li key={`${reason.field}:${reason.rule}:${index}`} data-reason-rule={reason.rule}>
                      {reason.text}
                    </li>
                  ))}
                </ul>
              ) : null}
              {row.probes.length > 0 ? (
                <div className="flex flex-wrap gap-x-4 gap-y-1">
                  {row.probes.map((check) => (
                    <ProbeLine key={check.field} check={check} />
                  ))}
                </div>
              ) : row.checked ? (
                <p className="text-xs text-muted-foreground">{t("connectors.wizard.tables.not_probed")}</p>
              ) : (
                <p className="text-xs text-muted-foreground">{t("connectors.wizard.tables.validate_pending")}</p>
              )}
              <div className="flex flex-wrap items-center gap-2">
                <Button size="sm" variant="outline" onClick={onReset} disabled={!row.dirty}>
                  {t("connectors.wizard.tables.reset")}
                </Button>
                <Button
                  size="sm"
                  variant="outline"
                  onClick={onApplyHomogeneous}
                  disabled={homogeneousCount === 0}
                  title={t("connectors.wizard.tables.apply_homogeneous_hint")}
                >
                  {t("connectors.wizard.tables.apply_homogeneous", { count: homogeneousCount })}
                </Button>
                {blocked ? (
                  <span className="text-xs text-destructive">{t("connectors.wizard.tables.blocked_hint")}</span>
                ) : null}
              </div>
            </div>
          </td>
        </tr>
      ) : null}
    </>
  );
}
