import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { api, ApiError } from "@/lib/api";
import {
  ApprovalHoldError,
  approvalHoldFromResponse,
  approvalIdempotencyKey,
  type ApprovalHold,
} from "@/lib/approval-hold";
import { ApprovalHoldDialog } from "../approvals/ApprovalHoldDialog";
import { TableMappingPanel, type DiscoveryTally } from "./TableMappingPanel";
import {
  advanceBlocker,
  buildTables,
  hugeTables,
  initialState,
  connectionSpecFields,
  MAX_TABLES,
  mergeValidation,
  readValidateResponse,
  rowsToValidate,
  summarize,
  type TableStepState,
  type TableSuggestion,
  type ValidateResult,
} from "./tableStepState";

type FieldSpec = {
  key: string;
  label: string;
  placeholder?: string;
  secret?: boolean;
  required?: boolean;
  default?: unknown;
  /** doc/410 §9.2: `table` for a per-table field, empty or `connection` otherwise. */
  scope?: string;
};

type ProviderMeta = {
  type: string;
  label: string;
  tier?: string;
  closure?: string;
  target_version?: string;
  spec_fields?: FieldSpec[];
  cred_fields?: FieldSpec[];
  /** doc/410 §9.1: the source can list its own tables, so the wizard gets a tables step. */
  discovery?: boolean;
};

type DatasetOption = { id: string; name?: string };

type Envelope<T> = { code: number; message?: string; data: T };

type SuggestResult = { tables?: TableSuggestion[]; discovered?: DiscoveryTally };

/**
 * The wizard's steps are named, not numbered, because a database source's extra
 * step would otherwise make every `step === 3` comparison mean two things
 * (doc/410 §9.1). Non-discovery sources keep the four-step flow byte for byte:
 * provider → spec/test → schedule/target → confirm.
 */
type StepID = "provider" | "connection" | "tables" | "target" | "confirm";

interface ConnectorWizardDialogProps {
  onCreated?: () => void;
}

/**
 * ConnectorWizardDialog – Step1 provider → Step2 spec/credential + test →
 * Step3 schedule/target → Step4 confirm (doc/225 §11.1). Provider form fields
 * come from `/connectors/providers/meta`, so adding a provider needs no UI
 * change; credentials are transmitted once and never read back.
 *
 * A provider that can list its tables (`discovery`) gets a fifth step between
 * the connection and the schedule: the table list with its per-table mapping
 * (doc/410 §9). Its "test" is `POST /connectors/tables/suggest`, which proves
 * the connection and answers "which tables are there" in one call — the
 * provider's own `Test` opens a table, and at step 2 no table is chosen yet.
 */
export function ConnectorWizardDialog({ onCreated }: ConnectorWizardDialogProps) {
  const t = useTranslate();
  const notify = useNotify();
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [stepIndex, setStepIndex] = useState(0);
  const [providers, setProviders] = useState<ProviderMeta[]>([]);
  const [provider, setProvider] = useState("");
  const [spec, setSpec] = useState<Record<string, string>>({});
  const [cred, setCred] = useState<Record<string, string>>({});
  const [name, setName] = useState("");
  const [targetDataset, setTargetDataset] = useState("");
  const [datasets, setDatasets] = useState<DatasetOption[]>([]);
  const [scheduleKind, setScheduleKind] = useState("manual");
  const [scheduleValue, setScheduleValue] = useState(30);
  const [sensitive, setSensitive] = useState(false);
  const [testing, setTesting] = useState(false);
  const [tested, setTested] = useState(false);
  const [saving, setSaving] = useState(false);
  const [hold, setHold] = useState<ApprovalHold | null>(null);
  const [tableState, setTableState] = useState<TableStepState | null>(null);
  const [discovery, setDiscovery] = useState<DiscoveryTally | undefined>(undefined);
  const [validating, setValidating] = useState(false);
  const [validateError, setValidateError] = useState<string | null>(null);
  // True when the last round never produced a verdict: the rows keep whatever they
  // had (a 200-shaped answer merges them), so "no answer" has to be its own state —
  // otherwise a dead validate request looks exactly like a clean bill of health.
  const [verdictMissing, setVerdictMissing] = useState(false);
  const [probed, setProbed] = useState(false);
  const [hugeAck, setHugeAck] = useState(false);
  const autoValidated = useRef(false);
  const { canAccess: canManage } = useCanAccess({ resource: "connector", action: "manage" });

  const meta = useMemo(() => providers.find((p) => p.type === provider), [providers, provider]);
  const supportsDiscovery = meta?.discovery === true;

  const steps = useMemo<StepID[]>(
    () =>
      supportsDiscovery
        ? ["provider", "connection", "tables", "target", "confirm"]
        : ["provider", "connection", "target", "confirm"],
    [supportsDiscovery],
  );
  const step = steps[Math.min(stepIndex, steps.length - 1)];

  /** The connection half of the spec: everything a table mapping must not repeat. */
  const connectionFields = useMemo(
    () => (supportsDiscovery ? connectionSpecFields(meta?.spec_fields ?? []) : (meta?.spec_fields ?? [])),
    [meta, supportsDiscovery],
  );

  useEffect(() => {
    if (stepIndex > steps.length - 1) setStepIndex(steps.length - 1);
  }, [stepIndex, steps.length]);

  useEffect(() => {
    if (!open) return;
    void (async () => {
      try {
        const [metaRes, dsRes] = await Promise.all([
          api.get<Envelope<ProviderMeta[]>>("/connectors/providers/meta"),
          api.get<Envelope<DatasetOption[]>>("/datasets"),
        ]);
        setProviders(metaRes.data.data ?? []);
        setDatasets(dsRes.data.data ?? []);
      } catch (err) {
        notify(err instanceof ApiError ? err.displayMessage : t("connectors.wizard.load_failed"), {
          type: "error",
        });
      }
    })();
  }, [open, notify, t]);

  const reset = () => {
    setStepIndex(0);
    setProvider("");
    setSpec({});
    setCred({});
    setName("");
    setTargetDataset("");
    setScheduleKind("manual");
    setScheduleValue(30);
    setSensitive(false);
    setTested(false);
    setTableState(null);
    setDiscovery(undefined);
    setValidateError(null);
    setVerdictMissing(false);
    setProbed(false);
    setHugeAck(false);
    autoValidated.current = false;
  };

  const close = (next: boolean) => {
    setOpen(next);
    if (!next) reset();
  };

  const missingRequired = useMemo(
    () => connectionFields.some((f) => f.required && !String(spec[f.key] ?? "").trim()),
    [connectionFields, spec],
  );

  const credentialsMissing = useMemo(
    () => (meta?.cred_fields ?? []).some((f) => f.required && !String(cred[f.key] ?? "").trim()),
    [meta, cred],
  );

  /** Connection-only spec, which is what discovery and validation both take. */
  const connectionSpec = useCallback(
    () => coerceSpec(connectionFields, spec),
    [connectionFields, spec],
  );

  const runDiscover = async () => {
    setTesting(true);
    setTested(false);
    try {
      const res = await api.post<Envelope<SuggestResult>>("/connectors/tables/suggest", {
        provider,
        spec: connectionSpec(),
        credential: cred,
        // 500 is discovery's own ceiling (§8.2): asking for more would promise
        // coverage the catalog read cannot deliver.
        limit: 500,
      });
      const data = res.data.data ?? {};
      const tables = data.tables ?? [];
      setTableState(initialState(tables));
      setDiscovery(data.discovered);
      setProbed(false);
      setValidateError(null);
      setVerdictMissing(false);
      setHugeAck(false);
      autoValidated.current = false;
      setTested(true);
      notify(
        t("connectors.wizard.discover_ok", {
          count: tables.length,
          tables: data.discovered?.tables ?? tables.length,
        }),
        { type: "success" },
      );
    } catch (err) {
      setTableState(null);
      notify(err instanceof ApiError ? err.displayMessage : t("connectors.wizard.test_failed"), {
        type: "error",
      });
    } finally {
      setTesting(false);
    }
  };

  const test = async () => {
    if (supportsDiscovery) {
      await runDiscover();
      return;
    }
    setTesting(true);
    try {
      await api.post("/connectors/test", {
        provider,
        spec: coerceSpec(meta?.spec_fields ?? [], spec),
        credential: cred,
      });
      setTested(true);
      notify(t("connectors.wizard.test_ok"), { type: "success" });
    } catch (err) {
      setTested(false);
      notify(err instanceof ApiError ? err.displayMessage : t("connectors.wizard.test_failed"), {
        type: "error",
      });
    } finally {
      setTesting(false);
    }
  };

  /**
   * Runs the table step's validation and merges the verdicts back into the rows.
   *
   * The 400 carries the same `ConnectorValidateResult` in `data` — the field-level
   * errors are the whole answer — so the request is sent with `validateStatus`
   * open and read through `readValidateResponse`, which splits it into rows and a
   * top line. The default interceptor would keep only the HTTP number and the
   * wizard would show one sentence for nine problems.
   */
  const validateTables = async (probe: boolean) => {
    if (!tableState) return;
    const targets = probe
      ? rowsToValidate(tableState, { probe: true })
      : tableState.rows.filter((row) => row.selected);
    if (targets.length === 0) return;
    setValidating(true);
    setValidateError(null);
    try {
      const res = await api.post<Envelope<ValidateResult>>(
        "/connectors/tables/validate",
        {
          provider,
          spec: connectionSpec(),
          credential: cred,
          probe,
          tables: targets.map((row) => ({ table: row.table, mapping: row.mapping })),
        },
        { validateStatus: () => true },
      );
      const { result, failure } = readValidateResponse({ status: res.status, payload: res.data });
      // A failed round still carries verdicts when the server had an answer to give
      // (40344 echoes one `S9` per table), so the rows are merged before the top line.
      if (result) {
        setTableState((prev) => (prev ? mergeValidation(prev, result) : prev));
        setProbed((prev) => prev || result.probe === true || probe);
      }
      setVerdictMissing(result === null);
      if (failure) {
        setValidateError(
          failure.tableLimit
            ? t("connectors.wizard.tables.too_many_tables", {
                count: targets.length,
                max: MAX_TABLES,
              })
            : failure.message || t("connectors.wizard.tables.validate_failed"),
        );
      }
    } catch (err) {
      setVerdictMissing(true);
      setValidateError(
        err instanceof ApiError ? err.displayMessage : t("connectors.wizard.tables.validate_failed"),
      );
    } finally {
      setValidating(false);
    }
  };

  // Entering the table step answers the static half once, so the list opens with
  // verdicts instead of nine blank rows. The probe stays behind the button: it
  // reads data, and reading data on every step visit would be a scan nobody asked for.
  useEffect(() => {
    if (!open || step !== "tables" || !tableState || autoValidated.current) return;
    autoValidated.current = true;
    void validateTables(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, step, tableState]);

  const create = async () => {
    setSaving(true);
    try {
      const payloadSpec: Record<string, unknown> = connectionSpec();
      if (supportsDiscovery && tableState) {
        // doc/410 §8.1: v2 is "has tables[]" — no version field, no new column.
        payloadSpec.tables = buildTables(tableState);
      }
      const res = await api.post(
        "/connectors",
        {
          name,
          provider,
          target_dataset_id: targetDataset,
          spec: payloadSpec,
          credential: cred,
          schedule:
            scheduleKind === "manual"
              ? { kind: "manual" }
              : scheduleKind === "interval"
                ? { kind: "interval", minutes: scheduleValue }
                : { kind: "daily", hhmm: minutesToHHMM(scheduleValue) },
          // doc/225 F7: daily HHMM is wall-clock in the display offset.
          schedule_tz_offset_min: 480,
          sensitive,
        },
        { headers: { "Idempotency-Key": approvalIdempotencyKey("connector-create") } },
      );
      const responseHold = approvalHoldFromResponse(res);
      if (responseHold) {
        setHold(responseHold);
        close(false);
        return;
      }
      notify(t("connectors.wizard.created"), { type: "success" });
      await qc.invalidateQueries({ queryKey: ["connectors"] });
      onCreated?.();
      close(false);
    } catch (err) {
      if (err instanceof ApprovalHoldError) {
        setHold(err.hold);
        close(false);
        return;
      }
      notify(err instanceof ApiError ? err.displayMessage : t("connectors.wizard.create_failed"), {
        type: "error",
      });
    } finally {
      setSaving(false);
    }
  };

  const tableSummary = tableState ? summarize(tableState) : null;
  const hugeCount = tableState ? hugeTables(tableState).length : 0;

  /** Why "下一步" is refused, in the operator's words, next to the button. */
  const nextBlocker = useMemo(() => {
    if (step === "provider" && !provider) return t("connectors.wizard.block_provider");
    if (step === "connection" && (missingRequired || credentialsMissing)) {
      return t("connectors.wizard.block_required");
    }
    if (step === "connection" && !tested) return t("connectors.wizard.block_untested");
    if (step === "tables" && tableState) {
      const reason = advanceBlocker(tableState, { validating, missing: verdictMissing });
      if (reason === "table_errors") return t("connectors.wizard.block_table_errors");
      if (reason === "validate_missing") return t("connectors.wizard.block_validate_missing");
      if (reason === "validating") return t("connectors.wizard.block_validating");
      if (reason === "no_table") return t("connectors.wizard.block_no_table");
      if (hugeCount > 0 && !hugeAck) return t("connectors.wizard.block_huge");
    }
    if (step === "target" && (!name.trim() || !targetDataset)) {
      return t("connectors.wizard.block_target");
    }
    return "";
  }, [step, provider, missingRequired, credentialsMissing, tested, tableState, tableSummary, hugeCount, hugeAck, name, targetDataset, validating, verdictMissing, t]);

  const canAdvance = nextBlocker === "";
  const isLast = step === "confirm";

  if (!canManage) return null;

  if (hold) {
    return <ApprovalHoldDialog hold={hold} onClose={() => setHold(null)} />;
  }

  return (
    <>
      <Button size="sm" onClick={() => setOpen(true)}>
        <Plus /> {t("connectors.create")}
      </Button>
      <Dialog open={open} onOpenChange={close}>
        <DialogContent className={step === "tables" ? "sm:max-w-4xl" : "sm:max-w-2xl"}>
          <DialogHeader>
            <DialogTitle>
              {t("connectors.wizard.title")}
              {/* The total depends on the source type (a database source has one step
                  more), so numbering before the type is chosen would print 4 and
                  then turn into 5 on the same screen. */}
              {provider
                ? ` · ${t("connectors.wizard.step", { step: stepIndex + 1, total: steps.length })}`
                : null}
            </DialogTitle>
          </DialogHeader>

          {step === "provider" ? (
            <div className="space-y-3">
              <p className="text-sm text-muted-foreground">{t("connectors.wizard.provider_hint")}</p>
              <div className="grid gap-2 sm:grid-cols-3">
                {providers.map((p) => (
                  <button
                    key={p.type}
                    type="button"
                    aria-pressed={provider === p.type}
                    onClick={() => {
                      setProvider(p.type);
                      setSpec({});
                      setCred({});
                      setTested(false);
                      setTableState(null);
                      setDiscovery(undefined);
                      setProbed(false);
                      setHugeAck(false);
                      autoValidated.current = false;
                    }}
                    className={`rounded border p-3 text-left text-sm hover:border-primary ${
                      provider === p.type ? "border-primary bg-primary/5" : ""
                    }`}
                  >
                    <span className="font-medium">{p.label || p.type}</span>
                    <span className="mt-1 block text-xs text-muted-foreground">{p.type}</span>
                    {p.tier ? (
                      <span className="mt-1 block text-xs text-muted-foreground">
                        Tier {p.tier}
                        {p.closure ? ` · ${p.closure}` : ""}
                        {p.target_version ? ` · ${p.target_version}` : ""}
                      </span>
                    ) : null}
                    {p.discovery ? (
                      <span className="mt-1 block text-xs text-muted-foreground">
                        {t("connectors.wizard.discovery_badge")}
                      </span>
                    ) : null}
                  </button>
                ))}
              </div>
            </div>
          ) : null}

          {step === "connection" && meta ? (
            <div className="space-y-4">
              {supportsDiscovery ? (
                <p className="text-sm text-muted-foreground">{t("connectors.wizard.connection_hint")}</p>
              ) : null}
              <div className="grid gap-3 sm:grid-cols-2">
                {connectionFields.map((f) => (
                  <label key={f.key} className="space-y-1 text-sm">
                    <span className="font-medium">
                      {f.label || f.key}
                      {f.required ? <span className="text-destructive"> *</span> : null}
                    </span>
                    <Input
                      value={spec[f.key] ?? ""}
                      placeholder={f.placeholder}
                      aria-required={f.required ? "true" : undefined}
                      onChange={(e) => {
                        setSpec((prev) => ({ ...prev, [f.key]: e.target.value }));
                        setTested(false);
                        setTableState(null);
                        setDiscovery(undefined);
                        autoValidated.current = false;
                      }}
                    />
                  </label>
                ))}
              </div>
              {(meta.cred_fields ?? []).length > 0 ? (
                <div className="grid gap-3 sm:grid-cols-2">
                  {(meta.cred_fields ?? []).map((f) => (
                    <label key={f.key} className="space-y-1 text-sm">
                      <span className="font-medium">
                        {f.label || f.key}
                        {f.required ? <span className="text-destructive"> *</span> : null}
                      </span>
                      <Input
                        type={f.secret ? "password" : "text"}
                        autoComplete="off"
                        value={cred[f.key] ?? ""}
                        placeholder={f.placeholder}
                        onChange={(e) => {
                          setCred((prev) => ({ ...prev, [f.key]: e.target.value }));
                          setTested(false);
                          setTableState(null);
                          autoValidated.current = false;
                        }}
                      />
                    </label>
                  ))}
                </div>
              ) : null}
              <div className="flex items-center gap-2">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => void test()}
                  disabled={testing || missingRequired || credentialsMissing}
                >
                  {testing
                    ? t("connectors.wizard.testing")
                    : supportsDiscovery
                      ? t("connectors.wizard.discover")
                      : t("connectors.wizard.test")}
                </Button>
                {tested ? <Badge variant="default">{t("connectors.wizard.tested")}</Badge> : null}
              </div>
            </div>
          ) : null}

          {step === "tables" && tableState ? (
            <TableMappingPanel
              state={tableState}
              onChange={setTableState}
              source={connectionLabel(provider, spec, connectionFields)}
              discovery={discovery}
              validating={validating}
              validateError={validateError}
              probed={probed}
              onValidate={() => void validateTables(true)}
              hugeAck={hugeAck}
              onHugeAck={setHugeAck}
            />
          ) : null}

          {step === "target" ? (
            <div className="space-y-4">
              <label className="block space-y-1 text-sm">
                <span className="font-medium">{t("connectors.name")} *</span>
                <Input value={name} onChange={(e) => setName(e.target.value)} />
              </label>
              <label className="block space-y-1 text-sm">
                <span className="font-medium">{t("connectors.target_dataset")} *</span>
                <select
                  className="h-9 w-full rounded-md border bg-background px-3 text-sm"
                  value={targetDataset}
                  onChange={(e) => setTargetDataset(e.target.value)}
                >
                  <option value="">{t("connectors.wizard.pick_dataset")}</option>
                  {datasets.map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.name || d.id}
                    </option>
                  ))}
                </select>
              </label>
              <label className="block space-y-1 text-sm">
                <span className="font-medium">{t("connectors.schedule")}</span>
                <select
                  className="h-9 w-full rounded-md border bg-background px-3 text-sm"
                  value={scheduleKind}
                  onChange={(e) => setScheduleKind(e.target.value)}
                >
                  <option value="manual">{t("connectors.schedule_manual")}</option>
                  <option value="interval">{t("connectors.schedule_interval")}</option>
                  <option value="daily">{t("connectors.schedule_daily")}</option>
                </select>
              </label>
              {scheduleKind === "interval" ? (
                <label className="block space-y-1 text-sm">
                  <span className="font-medium">{t("connectors.schedule_minutes")}</span>
                  <Input
                    type="number"
                    min={5}
                    value={scheduleValue}
                    onChange={(e) => setScheduleValue(Number(e.target.value))}
                  />
                </label>
              ) : null}
              {scheduleKind === "daily" ? (
                <label className="block space-y-1 text-sm">
                  <span className="font-medium">{t("connectors.schedule_time_local")}</span>
                  <Input
                    type="time"
                    value={minutesToHHMM(scheduleValue)}
                    onChange={(e) => setScheduleValue(hhmmToMinutes(e.target.value))}
                  />
                </label>
              ) : null}
              <label className="flex items-center gap-2 text-sm">
                <input type="checkbox" checked={sensitive} onChange={(e) => setSensitive(e.target.checked)} />
                {t("connectors.sensitive")}
              </label>
            </div>
          ) : null}

          {step === "confirm" ? (
            <dl className="grid gap-2 text-sm sm:grid-cols-2">
              <Summary label={t("connectors.name")} value={name} />
              <Summary label={t("connectors.provider")} value={meta?.label || provider} />
              <Summary
                label={t("connectors.target_dataset")}
                value={datasets.find((d) => d.id === targetDataset)?.name || targetDataset}
              />
              <Summary label={t("connectors.schedule")} value={scheduleKind} />
              {supportsDiscovery && tableSummary ? (
                <>
                  <Summary
                    label={t("connectors.wizard.tables.title")}
                    value={t("connectors.wizard.confirm_tables", { count: tableSummary.selected })}
                  />
                  <Summary
                    label={t("connectors.wizard.confirm_docs")}
                    value={
                      tableSummary.estimateComplete
                        ? t("connectors.wizard.tables.estimate_docs", { count: tableSummary.estimatedDocs })
                        : t("connectors.wizard.tables.estimate_docs_at_least", {
                            count: tableSummary.estimatedDocs,
                          })
                    }
                  />
                </>
              ) : null}
              <Summary
                label={t("connectors.has_credential")}
                value={Object.keys(cred).length > 0 ? t("connectors.wizard.yes") : t("connectors.wizard.no")}
              />
            </dl>
          ) : null}

          <DialogFooter className="flex items-center justify-between gap-2">
            <div className="text-xs text-muted-foreground">
              {nextBlocker || t("connectors.wizard.readonly_hint")}
            </div>
            <div className="flex gap-2">
              <Button
                variant="outline"
                onClick={() => (stepIndex === 0 ? close(false) : setStepIndex(stepIndex - 1))}
              >
                {stepIndex === 0 ? t("connectors.wizard.cancel") : t("connectors.wizard.back")}
              </Button>
              {!isLast ? (
                <Button onClick={() => setStepIndex(stepIndex + 1)} disabled={!canAdvance}>
                  {t("connectors.wizard.next")}
                </Button>
              ) : (
                <Button onClick={() => void create()} disabled={saving}>
                  {saving ? t("connectors.wizard.saving") : t("connectors.create")}
                </Button>
              )}
            </div>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}

function Summary({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded border p-2">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="break-words font-medium">{value || "—"}</dd>
    </div>
  );
}

/**
 * The line above the table list: which source this list came from. Built from the
 * connection fields themselves (`host:port/database · schema`), so it shows what
 * the operator typed and not a re-description of it.
 */
function connectionLabel(provider: string, spec: Record<string, string>, fields: FieldSpec[]): string {
  const has = (key: string) => fields.some((f) => f.key === key);
  const parts: string[] = [provider];
  if (has("host")) {
    const host = spec.host || "?";
    const port = spec.port ? `:${spec.port}` : "";
    const database = spec.database ? `/${spec.database}` : "";
    parts.push(`${host}${port}${database}`);
  }
  if (has("schema") && spec.schema) parts.push(`schema ${spec.schema}`);
  if (spec.page_size) parts.push(`每页 ${spec.page_size} 行`);
  return parts.join(" · ");
}

function coerceSpec(fields: FieldSpec[], values: Record<string, string>): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const f of fields) {
    const raw = values[f.key];
    if (raw === undefined || raw === "") continue;
    out[f.key] = typeof f.default === "number" && !Number.isNaN(Number(raw)) ? Number(raw) : raw;
  }
  return out;
}

function minutesToHHMM(minutes: number): string {
  const m = Math.max(0, Math.min(1439, minutes || 0));
  return `${String(Math.floor(m / 60)).padStart(2, "0")}:${String(m % 60).padStart(2, "0")}`;
}

function hhmmToMinutes(value: string): number {
  const [h, m] = value.split(":").map(Number);
  if (Number.isNaN(h) || Number.isNaN(m)) return 0;
  return h * 60 + m;
}
