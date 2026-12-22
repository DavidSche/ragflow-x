/**
 * SourceGovernancePanel – the two P1a surfaces that decide what a query may answer
 * (doc/306 §11.7 identity mappings, §11.8 ACL policies and projections).
 *
 * Both endpoints are dataset/connector-scoped, so everything here is read for the dataset
 * on screen. Four rules, each with a test in SourceGovernancePanel.test.tsx:
 *
 * 1. `status` is printed, never inferred. `pending`/`conflict` are exactly the rows a human
 *    has to settle; a UI that paints them like `active` would route scans to a guess.
 * 2. A confirm always names its destination and a reason. The button is disabled until both
 *    are present, because "confirm" without a target changes nothing while looking done.
 * 3. `public` cannot be saved without evidence, and the form says so before the request:
 *    the backend refuses it (400), and a button that always fails is a lie about capability.
 * 4. Nothing is deleted here. Disable stops routing and keeps the fact; the row stays.
 */
import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useRecordContext, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { StackedTable } from "@/components/ui/stacked-table";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import { announceDatasetMutation, useDatasetFacts } from "@/lib/dataset-refresh";
import { useDatasetScope } from "./useDatasetScope";

type GovernanceEnvelope<T> = ApiEnvelope<T>;

interface SourceIdentityRow {
  id: string;
  logical_document_id: string;
  source_key: string;
  status: string;
  origin: string;
  confidence: string;
  seen_count?: number;
  last_seen_at?: string | null;
  confirmed_by?: string;
  reason?: string;
}

/** A row of `GET /connectors?dataset_id=…`; only the identity fields are used here. */
interface DatasetConnector {
  id: string;
  name?: string;
  connector_id?: string;
}

interface ConnectorPolicy {
  connector_id: string;
  mode: string;
  public_evidence: string;
  max_stale_seconds: number;
  policy_version: number;
  updated_by?: string;
}

interface ACLProjection {
  id: string;
  ragflow_document_id: string;
  logical_document_id?: string;
  mode: string;
  acl_status: string;
  allow_principals?: string[];
  deny_principals?: string[];
  acl_observed_at?: string | null;
  acl_effective_at?: string | null;
  public_evidence?: string;
  policy_version?: number;
}

const ACL_MODES = ["inherit", "public", "restricted"] as const;

function itemsOf<T>(data: unknown): T[] {
  if (Array.isArray(data)) return data as T[];
  const items = (data as { items?: T[] | null } | null)?.items;
  return items ?? [];
}

function identityTone(status: string): "default" | "secondary" | "destructive" | "outline" {
  switch (status) {
    case "active":
      return "default";
    case "pending":
      return "secondary";
    case "conflict":
      return "destructive";
    default:
      return "outline";
  }
}

export function SourceGovernancePanel() {
  const record = useRecordContext<{ id?: string; tenant_id?: string }>();
  const t = useTranslate();
  const notify = useNotify();
  const datasetID = record?.id ?? "";
  const { scopePath, ready } = useDatasetScope(record);

  const { canAccess: canManageDataset, isPending: datasetAccessPending } = useCanAccess({
    resource: "dataset",
    action: "manage",
  });
  const { canAccess: canReadConnector, isPending: connectorReadPending } = useCanAccess({
    resource: "connector",
    action: "read",
  });
  const { canAccess: canManageConnector, isPending: connectorManagePending } = useCanAccess({
    resource: "connector",
    action: "manage",
  });
  const accessPending = datasetAccessPending || connectorReadPending || connectorManagePending;

  const [identities, setIdentities] = useState<SourceIdentityRow[]>([]);
  const [projections, setProjections] = useState<ACLProjection[]>([]);
  const [connectors, setConnectors] = useState<DatasetConnector[]>([]);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);

  const [lookupKey, setLookupKey] = useState("");
  const [lookupResult, setLookupResult] = useState<"idle" | "resolved" | "unsettled">("idle");

  const [confirmTarget, setConfirmTarget] = useState("");
  const [confirmReason, setConfirmReason] = useState("");
  const [disableReason, setDisableReason] = useState("");
  const [selectedIdentity, setSelectedIdentity] = useState("");

  const [policyConnector, setPolicyConnector] = useState("");
  const [policyMode, setPolicyMode] = useState<string>("restricted");
  const [policyEvidence, setPolicyEvidence] = useState("");
  const [policyMaxStale, setPolicyMaxStale] = useState(86400);
  const [policyReason, setPolicyReason] = useState("");

  const load = useCallback(async () => {
    if (!datasetID || accessPending || !ready) return;
    setFailed(false);
    try {
      // The connector selector is a connector:read surface. Waiting on the
      // permission before issuing it keeps a role without connector access
      // (viewer) from turning the whole panel into a 403, and the two dataset
      // reads (source identities and ACL projections) still render.
      const [identityData, projectionData, connectorData] = await Promise.all([
        unwrap(
          api.get<GovernanceEnvelope<unknown>>(
            scopePath(`/datasets/${encodeURIComponent(datasetID)}/source-identities`),
            { params: { page: 1, page_size: 50 } },
          ),
        ),
        unwrap<unknown>(
          api.get(scopePath(`/datasets/${encodeURIComponent(datasetID)}/acl-projections`)),
        ),
        canReadConnector
          ? unwrap<unknown>(
              api.get("/connectors", {
                params: { dataset_id: datasetID, page: 1, page_size: 20 },
              }),
            )
          : Promise.resolve(null),
      ]);
      setIdentities(itemsOf<SourceIdentityRow>(identityData));
      setProjections(itemsOf<ACLProjection>(projectionData));
      setConnectors(connectorData === null ? [] : itemsOf<DatasetConnector>(connectorData));
    } catch (error) {
      setFailed(true);
      if (error instanceof ApiError && error.status !== 403) {
        notify(error.displayMessage, { type: "error" });
      }
    }
  }, [datasetID, notify, accessPending, canReadConnector, ready, scopePath]);

  useEffect(() => {
    void load();
  }, [load]);
  // A restore puts a source back to `active` without touching this panel's routes from here, so the
  // identity and projection rows on screen would describe the previous state of the same rows.
  useDatasetFacts(["sources"], load);

  const run = async (work: () => Promise<void>) => {
    setBusy(true);
    try {
      await work();
    } catch (error) {
      if (error instanceof ApiError) {
        notify(error.displayMessage, { type: "error" });
      } else {
        notify("datasets.governance_action_failed", { type: "error" });
      }
    } finally {
      setBusy(false);
    }
  };

  const lookup = () =>
    run(async () => {
      const data = await unwrap<unknown>(
        api.get(scopePath(`/datasets/${encodeURIComponent(datasetID)}/source-identities/lookup`), {
          params: { source_key: lookupKey },
        }),
      );
      // `identity: null` means "no human has settled this key" — not "no such key".
      setLookupResult((data as { identity?: unknown }).identity ? "resolved" : "unsettled");
    });

  const confirm = (identityID: string) =>
    run(async () => {
      await unwrap<unknown>(
        api.post(
          scopePath(`/datasets/${encodeURIComponent(datasetID)}/source-identities/${encodeURIComponent(identityID)}/confirm`),
          { logical_document_id: confirmTarget, reason: confirmReason },
        ),
      );
      setConfirmTarget("");
      setConfirmReason("");
      await load();
    });

  const disable = (identityID: string) =>
    run(async () => {
      await unwrap<unknown>(
        api.post(
          scopePath(`/datasets/${encodeURIComponent(datasetID)}/source-identities/${encodeURIComponent(identityID)}/disable`),
          { reason: disableReason },
        ),
      );
      setDisableReason("");
      await load();
    });

  const readPolicy = (connectorID: string) =>
    run(async () => {
      const data = await unwrap<ConnectorPolicy>(
        api.get(`/connectors/${encodeURIComponent(connectorID)}/acl-policy`),
      );
      setPolicyConnector(connectorID);
      setPolicyMode(data.mode);
      setPolicyEvidence(data.public_evidence ?? "");
      setPolicyMaxStale(data.max_stale_seconds || 86400);
    });

  const savePolicy = () =>
    run(async () => {
      await unwrap<ConnectorPolicy>(
        api.put(`/connectors/${encodeURIComponent(policyConnector)}/acl-policy`, {
          mode: policyMode,
          public_evidence: policyEvidence,
          max_stale_seconds: policyMaxStale,
          reason: policyReason,
        }),
      );
      setPolicyReason("");
      // The staging queue's `acl_integrity` verdict is computed from these projections at read time,
      // so the same queue row now reads differently. `sources` is deliberately not announced: this
      // panel is the writer *and* the reader of the rows a policy edit rewrites (doc/382).
      announceDatasetMutation("policy_updated");
      await load();
    });

  const refreshProjection = (documentID: string) =>
    run(async () => {
      await unwrap<ACLProjection>(
        api.post(
          scopePath(`/datasets/${encodeURIComponent(datasetID)}/acl-projections/${encodeURIComponent(documentID)}/refresh`),
          {},
        ),
      );
      // Same fact as a policy edit, same reason: the queue's verdict reads the projection row.
      announceDatasetMutation("policy_updated");
      await load();
    });

  if (!datasetID) return null;

  const publicNeedsEvidence = policyMode === "public" && policyEvidence.trim() === "";
  const confirmReady = confirmTarget.trim() !== "" && confirmReason.trim() !== "";

  return (
    <div className="space-y-2" data-testid="source-governance-panel">
      {failed && (
        <div className="text-xs text-destructive" data-testid="source-governance-error">
          {t("datasets.governance_load_failed")}
        </div>
      )}

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-sm">{t("datasets.source_identities")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-2 text-xs">
          {identities.length === 0 ? (
            <div className="text-muted-foreground" data-testid="source-identities-empty">
              {t("datasets.source_identities_empty")}
            </div>
          ) : (
            <StackedTable
              testId="source-identities"
              ariaLabel={t("datasets.source_identities")}
              className="text-xs text-left"
              rows={identities}
              rowKey={(row) => row.id}
              rowProps={(row) => ({ "data-testid": "source-identity-row", "data-status": row.status })}
              columns={[
                {
                  key: "source_key",
                  label: t("datasets.identity_source_key"),
                  className: "font-mono",
                  render: (row) => row.source_key,
                },
                {
                  key: "status",
                  label: t("datasets.identity_status"),
                  render: (row) => (
                    <Badge variant={identityTone(row.status)} data-testid="source-identity-status">
                      {t(`datasets.identity_status_${row.status}`, { _: row.status })}
                    </Badge>
                  ),
                },
                {
                  key: "confidence",
                  label: t("datasets.identity_confidence"),
                  render: (row) => row.confidence,
                },
                {
                  key: "document",
                  label: t("datasets.identity_document"),
                  className: "font-mono",
                  render: (row) => row.logical_document_id || "—",
                },
                ...(canManageDataset
                  ? [
                      {
                        // The target of the confirm form below: a radio rather than a row
                        // click, because picking a mapping and then typing a reason is one
                        // decision — a selection that also navigated would lose the form.
                        key: "select",
                        label: t("datasets.identity_select"),
                        render: (row: SourceIdentityRow) => (
                          <input
                            type="radio"
                            name="source-identity-selected"
                            aria-label={row.source_key}
                            data-testid={`source-identity-select-${row.id}`}
                            checked={selectedIdentity === row.id}
                            onChange={() => {
                              setSelectedIdentity(row.id);
                              setConfirmTarget(row.logical_document_id);
                            }}
                          />
                        ),
                      },
                    ]
                  : []),
              ]}
            />
          )}

          <div className="flex flex-wrap items-end gap-2 border-t pt-2">
            <label className="flex flex-col gap-1">
              <span className="text-muted-foreground">{t("datasets.identity_lookup_key")}</span>
              <input
                className="w-64 rounded border px-2 py-1 font-mono"
                value={lookupKey}
                onChange={(event) => {
                  setLookupKey(event.target.value);
                  setLookupResult("idle");
                }}
                data-testid="source-identity-lookup-input"
              />
            </label>
            <button
              type="button"
              className="rounded border px-2 py-1"
              onClick={() => void lookup()}
              disabled={busy || lookupKey.trim() === ""}
              data-testid="source-identity-lookup-button"
            >
              {t("datasets.identity_lookup")}
            </button>
            {lookupResult !== "idle" && (
              <span
                className="text-muted-foreground"
                data-testid="source-identity-lookup-result"
                data-result={lookupResult}
              >
                {lookupResult === "resolved"
                  ? t("datasets.identity_lookup_resolved")
                  : t("datasets.identity_lookup_unsettled")}
              </span>
            )}
          </div>

          {!canManageDataset && (
            <div className="text-muted-foreground" data-testid="source-governance-read-only">
              {t("datasets.governance_read_only")}
            </div>
          )}

          {canManageDataset && selectedIdentity && (
            <div className="space-y-2 border-t pt-2" data-testid="source-identity-confirm-form">
              <label className="flex flex-col gap-1">
                <span className="text-muted-foreground">{t("datasets.identity_confirm_target")}</span>
                <input
                  className="w-64 rounded border px-2 py-1 font-mono"
                  value={confirmTarget}
                  onChange={(event) => setConfirmTarget(event.target.value)}
                  data-testid="source-identity-confirm-target"
                />
              </label>
              <label className="flex flex-col gap-1">
                <span className="text-muted-foreground">{t("datasets.governance_reason")}</span>
                <input
                  className="w-64 rounded border px-2 py-1"
                  value={confirmReason}
                  onChange={(event) => setConfirmReason(event.target.value)}
                  data-testid="source-identity-confirm-reason"
                />
              </label>
              <div className="flex gap-2">
                <button
                  type="button"
                  className="rounded border px-2 py-1"
                  // A confirm without a destination or a reason does not change the fact and
                  // cannot be audited; the button stays off instead of 400-ing.
                  disabled={busy || !confirmReady}
                  onClick={() => void confirm(selectedIdentity)}
                  data-testid="source-identity-confirm-submit"
                >
                  {t("datasets.identity_confirm")}
                </button>
                <button
                  type="button"
                  className="rounded border px-2 py-1"
                  disabled={busy || disableReason.trim() === ""}
                  onClick={() => void disable(selectedIdentity)}
                  data-testid="source-identity-disable-submit"
                >
                  {t("datasets.identity_disable")}
                </button>
                <input
                  className="w-56 rounded border px-2 py-1"
                  placeholder={t("datasets.identity_disable_reason")}
                  value={disableReason}
                  onChange={(event) => setDisableReason(event.target.value)}
                  data-testid="source-identity-disable-reason"
                />
              </div>
            </div>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-sm">{t("datasets.acl_policy")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-2 text-xs">
          {!canReadConnector ? (
            <div className="text-muted-foreground" data-testid="acl-policy-no-permission">
              {t("datasets.acl_policy_no_permission")}
            </div>
          ) : connectors.length === 0 ? (
            <div className="text-muted-foreground" data-testid="acl-policy-empty">
              {t("datasets.acl_policy_empty")}
            </div>
          ) : (
            <div className="flex flex-wrap items-center gap-2">
              <select
                className="rounded border px-2 py-1"
                value={policyConnector}
                onChange={(event) => {
                  setPolicyConnector(event.target.value);
                  if (event.target.value) void readPolicy(event.target.value);
                }}
                data-testid="acl-policy-connector"
              >
                <option value="">{t("datasets.acl_policy_choose_connector")}</option>
                {connectors.map((connector) => (
                  <option key={connector.id} value={connector.id}>
                    {connector.name || connector.id}
                  </option>
                ))}
              </select>
              <select
                className="rounded border px-2 py-1"
                value={policyMode}
                disabled={!canManageConnector}
                onChange={(event) => setPolicyMode(event.target.value)}
                data-testid="acl-policy-mode"
              >
                {ACL_MODES.map((mode) => (
                  <option key={mode} value={mode}>
                    {t(`datasets.acl_mode_${mode}`)}
                  </option>
                ))}
              </select>
              <label className="flex items-center gap-1">
                <span className="text-muted-foreground">{t("datasets.acl_max_stale")}</span>
                <input
                  type="number"
                  className="w-24 rounded border px-2 py-1"
                  value={policyMaxStale}
                  disabled={!canManageConnector}
                  onChange={(event) => setPolicyMaxStale(Number(event.target.value))}
                  data-testid="acl-policy-max-stale"
                />
              </label>
              {policyMode === "public" && (
                <input
                  className="w-64 rounded border px-2 py-1"
                  placeholder={t("datasets.acl_public_evidence")}
                  value={policyEvidence}
                  disabled={!canManageConnector}
                  onChange={(event) => setPolicyEvidence(event.target.value)}
                  data-testid="acl-policy-evidence"
                />
              )}
              {canManageConnector && (
                <>
                  <input
                    className="w-56 rounded border px-2 py-1"
                    placeholder={t("datasets.governance_reason")}
                    value={policyReason}
                    onChange={(event) => setPolicyReason(event.target.value)}
                    data-testid="acl-policy-reason"
                  />
                  <button
                    type="button"
                    className="rounded border px-2 py-1"
                    // `public` without evidence is refused by the backend; the button says so
                    // before the round-trip instead of always failing.
                    disabled={busy || policyConnector === "" || publicNeedsEvidence}
                    onClick={() => void savePolicy()}
                    data-testid="acl-policy-save"
                  >
                    {t("datasets.acl_policy_save")}
                  </button>
                  {publicNeedsEvidence && (
                    <span className="text-muted-foreground" data-testid="acl-policy-evidence-required">
                      {t("datasets.acl_public_evidence_required")}
                    </span>
                  )}
                </>
              )}
              {!canManageConnector && (
                <span className="text-muted-foreground" data-testid="acl-policy-read-only">
                  {t("datasets.governance_read_only")}
                </span>
              )}
            </div>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-sm">{t("datasets.acl_projections")}</CardTitle>
        </CardHeader>
        <CardContent className="text-xs">
          {projections.length === 0 ? (
            <div className="text-muted-foreground" data-testid="acl-projections-empty">
              {t("datasets.acl_projections_empty")}
            </div>
          ) : (
            <StackedTable
              testId="acl-projections"
              ariaLabel={t("datasets.acl_projections")}
              className="text-xs text-left"
              rows={projections}
              rowKey={(row) => row.id}
              rowProps={(row) => ({ "data-testid": "acl-projection-row", "data-status": row.acl_status })}
              columns={[
                {
                  key: "document",
                  label: t("datasets.acl_projection_document"),
                  className: "font-mono",
                  render: (row) => row.ragflow_document_id,
                },
                {
                  key: "mode",
                  label: t("datasets.acl_projection_mode"),
                  render: (row) => t(`datasets.acl_mode_${row.mode}`, { _: row.mode }),
                },
                {
                  key: "status",
                  label: t("datasets.acl_projection_status"),
                  // `outdated`/`unavailable` are not failures of the read; a stale
                  // projection fails closed, so the row must not look healthy.
                  render: (row) => (
                    <Badge
                      variant={row.acl_status === "active" ? "default" : "destructive"}
                      data-testid="acl-projection-status"
                    >
                      {t(`datasets.acl_status_${row.acl_status}`, { _: row.acl_status })}
                    </Badge>
                  ),
                },
                {
                  key: "observed",
                  label: t("datasets.acl_projection_observed"),
                  className: "font-mono",
                  render: (row) => row.acl_observed_at || t("datasets.acl_projection_never"),
                },
                ...(canManageDataset
                  ? [
                      {
                        key: "refresh",
                        label: t("datasets.acl_projection_refresh"),
                        render: (row: ACLProjection) => (
                          <button
                            type="button"
                            className="rounded border px-2 py-0.5"
                            disabled={busy}
                            onClick={() => void refreshProjection(row.ragflow_document_id)}
                            data-testid="acl-projection-refresh"
                          >
                            {t("datasets.acl_projection_refresh")}
                          </button>
                        ),
                      },
                    ]
                  : []),
              ]}
            />
          )}
        </CardContent>
      </Card>
    </div>
  );
}
