import { useEffect, useMemo, useRef } from "react";
import { AlertTriangle } from "lucide-react";
import { useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import {
  allSelectableSelected,
  applyAllRecommendations,
  applyHomogeneous,
  editMapping,
  homogeneousTargets,
  hugeTables,
  resetToSuggestion,
  rowsToValidate,
  setOnlyAttention,
  setQuery,
  someSelectableSelected,
  summarize,
  toggleAll,
  toggleExpanded,
  toggleSelected,
  visibleRows,
  type TableStepState,
} from "./tableStepState";
import { TableMappingRow } from "./TableMappingRow";
import { useRovingRows } from "./useRovingRows";

/** What `POST /connectors/tables/suggest` counted while reading the catalog. */
export interface DiscoveryTally {
  tables?: number;
  views?: number;
  blocked?: number;
  truncated?: boolean;
}

export interface TableMappingPanelProps {
  state: TableStepState;
  onChange: (state: TableStepState) => void;
  /** Connection line ("db.example:5432/orders · public") so the operator can see which source this list came from. */
  source: string;
  discovery?: DiscoveryTally;
  validating: boolean;
  validateError: string | null;
  /** Last validate answer was a probe run, so the verdicts carry measurements. */
  probed: boolean;
  onValidate: () => void;
  /** Acknowledged the "these tables are enormous" warning, which gates 下一步. */
  hugeAck: boolean;
  onHugeAck: (ack: boolean) => void;
}

/**
 * TableMappingPanel – step 3 of the connector wizard (doc/410 §9.3).
 *
 * The list is the whole point: a database source makes the operator choose
 * which tables become knowledge, and the only honest default is "all of them,
 * with the mapping the server inferred, and the ones it could not decide
 * marked". Everything here is one of those three words: which rows are in,
 * what a row maps to, and what still needs a human.
 */
export function TableMappingPanel({
  state,
  onChange,
  source,
  discovery,
  validating,
  validateError,
  probed,
  onValidate,
  hugeAck,
  onHugeAck,
}: TableMappingPanelProps) {
  const t = useTranslate();
  const searchRef = useRef<HTMLInputElement | null>(null);
  const summary = useMemo(() => summarize(state), [state]);
  const rows = useMemo(() => visibleRows(state), [state]);
  // One Tab stop for the whole list, ↑/↓/Home/End to walk it (doc/410 §9.6).
  const roving = useRovingRows(rows.map((row) => row.table));
  // Until a probe has run, the button escalates the static pass to a real probe;
  // after it, it only re-asks what was edited since.
  const pending = useMemo(() => rowsToValidate(state, { probe: !probed }).length, [state, probed]);
  const huge = useMemo(() => hugeTables(state), [state]);

  // "/" focuses the filter, the way every long list behaves in the rest of the app.
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "/" || event.ctrlKey || event.metaKey || event.altKey) return;
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName?.toLowerCase();
      if (tag === "input" || tag === "textarea" || tag === "select" || target?.isContentEditable) return;
      event.preventDefault();
      searchRef.current?.focus();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  // Escape empties the filter while the cursor is in it (doc/410 §9.3), and only
  // then: an Escape from anywhere else still belongs to the dialog around this
  // step. The listener runs on `window` in the capture phase because Radix closes
  // the dialog from a `document` capture listener, and stopping one level above it
  // is what keeps "clear the filter" from also meaning "throw the wizard away".
  useEffect(() => {
    const onEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      const node = searchRef.current;
      if (!node || event.target !== node) return;
      if (state.query === "") return;
      event.preventDefault();
      event.stopPropagation();
      onChange(setQuery(state, ""));
    };
    window.addEventListener("keydown", onEscape, true);
    return () => window.removeEventListener("keydown", onEscape, true);
  }, [state, onChange]);

  const handleValidate = () => {
    onValidate();
  };

  return (
    <section className="space-y-3" aria-label={t("connectors.wizard.tables.title")}>
      <div className="rounded border bg-muted/30 px-3 py-2 text-xs text-muted-foreground" data-source={source}>
        {source}
      </div>

      <p className="text-sm text-muted-foreground">{t("connectors.wizard.tables.hint")}</p>

      {discovery ? (
        <p className="text-xs text-muted-foreground" data-discovery-tables={discovery.tables ?? 0}>
          {t("connectors.wizard.tables.discovery", {
            tables: discovery.tables ?? 0,
            views: discovery.views ?? 0,
          })}
          {discovery.blocked ? ` ${t("connectors.wizard.tables.discovery_blocked", { count: discovery.blocked })}` : ""}
          {discovery.truncated ? ` ${t("connectors.wizard.tables.discovery_truncated")}` : ""}
        </p>
      ) : null}

      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <label className="flex items-center gap-2 text-sm">
          <Checkbox
            checked={allSelectableSelected(state) ? true : someSelectableSelected(state) ? "indeterminate" : false}
            aria-label={t("connectors.wizard.tables.select_all")}
            onCheckedChange={() => onChange(toggleAll(state))}
          />
          {t("connectors.wizard.tables.selected_count", {
            selected: summary.selected,
            selectable: summary.selectable,
          })}
        </label>
        <Input
          ref={searchRef}
          className="h-8 w-48"
          value={state.query}
          placeholder={t("connectors.wizard.tables.filter_placeholder")}
          aria-label={t("connectors.wizard.tables.filter_placeholder")}
          onChange={(event) => onChange(setQuery(state, event.target.value))}
        />
        <label className="flex items-center gap-2 text-sm">
          <Checkbox
            checked={state.onlyAttention}
            aria-label={t("connectors.wizard.tables.only_attention")}
            onCheckedChange={(checked) => onChange(setOnlyAttention(state, checked === true))}
          />
          {t("connectors.wizard.tables.only_attention_count", { count: summary.attention })}
        </label>
        <div className="ml-auto flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant="outline"
            onClick={() => onChange(applyAllRecommendations(state).state)}
          >
            {t("connectors.wizard.tables.apply_all")}
          </Button>
          <Button size="sm" onClick={handleValidate} disabled={validating || pending === 0}>
            {validating
              ? t("connectors.wizard.tables.validating")
              : probed
                ? t("connectors.wizard.tables.validate_all", { count: pending })
                : t("connectors.wizard.tables.probe_all", { count: pending })}
          </Button>
        </div>
      </div>

      {validateError ? (
        <div role="alert" className="rounded border border-destructive/40 bg-destructive/5 p-3 text-sm">
          {validateError}
        </div>
      ) : null}

      {rows.length === 0 ? (
        <div className="rounded border p-4 text-sm text-muted-foreground">
          {state.onlyAttention || state.query.trim()
            ? t("connectors.wizard.tables.empty_filtered")
            : t("connectors.wizard.tables.empty")}
        </div>
      ) : (
        <div className="max-h-[45vh] overflow-auto rounded border">
          <table className="w-full text-sm" aria-label={t("connectors.wizard.tables.list_label")}>
            <thead className="sticky top-0 bg-muted/80 text-left text-xs">
              <tr>
                <th className="p-2">{t("connectors.wizard.tables.col_table")}</th>
                <th className="p-2">{t("connectors.wizard.tables.col_rows")}</th>
                <th className="p-2">{t("connectors.wizard.tables.col_identity")}</th>
                <th className="p-2">{t("connectors.wizard.tables.col_content")}</th>
                <th className="p-2">{t("connectors.wizard.tables.col_timestamp")}</th>
                <th className="p-2" />
              </tr>
            </thead>
            <tbody>
              {rows.map((row, index) => (
                <TableMappingRow
                  key={row.table}
                  row={row}
                  rowRef={roving.registerRow(row.table)}
                  tabIndex={index === roving.activeIndex ? 0 : -1}
                  onActivate={() => roving.setActiveIndex(index)}
                  onNavigate={(key) => roving.navigate(index, key)}
                  homogeneousCount={homogeneousTargets(state, row.table).length}
                  onToggleSelected={() => onChange(toggleSelected(state, row.table))}
                  onToggleExpanded={() => onChange(toggleExpanded(state, row.table))}
                  onEdit={(patch) => onChange(editMapping(state, row.table, patch))}
                  onReset={() => onChange(resetToSuggestion(state, row.table))}
                  onApplyHomogeneous={() => onChange(applyHomogeneous(state, row.table).state)}
                />
              ))}
            </tbody>
          </table>
        </div>
      )}

      {rows.length > 0 ? (
        <p className="text-xs text-muted-foreground" data-keyboard-hint="">
          {t("connectors.wizard.tables.keyboard_hint")}
        </p>
      ) : null}

      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs" data-selected={summary.selected}>
        <span
          className={cn("font-medium", summary.estimatedDocs > 0 ? "text-foreground" : "text-muted-foreground")}
          data-estimated-docs={summary.estimatedDocs}
        >
          {summary.estimateComplete
            ? t("connectors.wizard.tables.estimate_docs", { count: summary.estimatedDocs })
            : t("connectors.wizard.tables.estimate_docs_at_least", { count: summary.estimatedDocs })}
        </span>
        {summary.errors > 0 ? (
          <span className="text-destructive" data-rows-with-errors={summary.errors}>
            {t("connectors.wizard.tables.rows_with_errors", { count: summary.errors })}
          </span>
        ) : null}
        {summary.pending > 0 ? (
          <span className="text-amber-600" data-rows-pending={summary.pending}>
            {t("connectors.wizard.tables.rows_pending", { count: summary.pending })}
          </span>
        ) : (
          <span className="text-muted-foreground">
            {probed
              ? t("connectors.wizard.tables.probed_hint")
              : t("connectors.wizard.tables.checked_hint")}
          </span>
        )}
        {summary.blocked > 0 ? (
          <span className="text-muted-foreground" data-rows-blocked={summary.blocked}>
            {t("connectors.wizard.tables.blocked_note", { count: summary.blocked })}
          </span>
        ) : null}
      </div>

      {summary.selected === 0 ? (
        <p className="flex items-center gap-1 text-xs text-destructive">
          <AlertTriangle className="size-3.5" />
          {t("connectors.wizard.tables.pick_one")}
        </p>
      ) : null}

      {huge.length > 0 ? (
        <label
          className="flex items-start gap-2 rounded border border-destructive/40 bg-destructive/5 p-2 text-xs"
          data-huge-tables={huge.length}
        >
          <Checkbox
            checked={hugeAck}
            aria-label={t("connectors.wizard.tables.huge_confirm_ack")}
            onCheckedChange={(checked) => onHugeAck(checked === true)}
          />
          <span>
            {t("connectors.wizard.tables.huge_confirm", {
              count: huge.length,
              tables: huge
                .slice(0, 3)
                .map((row) => row.table)
                .join("\u3001"),
            })}
          </span>
        </label>
      ) : null}
    </section>
  );
}
