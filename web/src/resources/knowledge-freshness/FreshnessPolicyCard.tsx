/**
 * FreshnessPolicyCard – the one place a freshness promise is written (doc/306 §14 P0a+).
 *
 * Reads and writes two scopes of the same table:
 *   GET/PUT/DELETE /knowledge-freshness/policy          — the workspace default
 *   GET/PUT/DELETE /datasets/:id/freshness/policy       — one dataset's override
 *
 * Six rules, most of them the ones this surface gets wrong by default:
 *
 *   a. `null` is not `0`. An empty field means "not compared" for the default and "inherits the
 *      default" for an override, and it is sent as `null`. A console that defaulted an empty box
 *      to 0 would ask the server for "must be observed continuously", which is a different
 *      promise (and is refused by `ValidateFreshnessThresholds` — that is the tripwire, not the
 *      design).
 *   b. the override form is filled from `own`, never from the resolved `policy`. The resolved
 *      view cannot tell "inherits 120" from "pins 120", so saving it back would pin every
 *      inherited threshold and freeze this dataset against a later default change.
 *   c. every row says which scope is answering. "120 min" on screen without "workspace default"
 *      or "this dataset" is a number the reader has to guess the owner of.
 *   d. the buttons are gated on the same permissions the routes are: `freshness-policy:manage`
 *      for the default, `dataset:manage` for an override. While the permission answer is pending
 *      there is no button, and a user without it sees the readings and no control — not a
 *      control that 403s. The card *reads* through `freshness-policy:read` too: a team admin who
 *      can open the freshness page must not be greeted by a "load failed" toast for a policy the
 *      server was always going to refuse, so with no read permission there is no request at all.
 *   e. `configured: false` is a reading, not an empty state: it prints the backend's `basis` and
 *      "0 overdue of 0 measured" without pretending anything is late.
 *   f. after a write the settings are re-read once. The tenant endpoints return the whole
 *      settings object, but the dataset ones return only that dataset's view, and a card that
 *      half-updates itself is worse than one that re-asks one cheap endpoint.
 */
import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { CircleAlert, Gauge, RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import {
  policySourceLabelKey,
  type FreshnessDatasetOverride,
  type FreshnessPolicy,
  type FreshnessPolicySettings,
  type FreshnessThresholds,
} from "../datasets/freshness-types";

const THRESHOLD_FIELDS = [
  {
    key: "sync_sla_minutes",
    labelKey: "datasets.freshness_sync_health",
    hintKey: "datasets.freshness_policy_sync_hint",
  },
  {
    key: "publish_sla_minutes",
    labelKey: "datasets.freshness_publication",
    hintKey: "datasets.freshness_policy_publish_hint",
  },
  {
    key: "check_interval_minutes",
    labelKey: "datasets.freshness_policy_check_interval",
    hintKey: "datasets.freshness_policy_check_interval_hint",
  },
  {
    key: "content_review_days",
    labelKey: "datasets.freshness_policy_review_days",
    hintKey: "datasets.freshness_policy_review_days_hint",
  },
] as const;

type ThresholdKey = (typeof THRESHOLD_FIELDS)[number]["key"];
type ThresholdDraft = Record<ThresholdKey, string>;

const EMPTY_DRAFT: ThresholdDraft = {
  sync_sla_minutes: "",
  publish_sla_minutes: "",
  check_interval_minutes: "",
  content_review_days: "",
};

/** The four thresholds as the form holds them: a number or `null`, and strings for the boxes. */
const draftOf = (thresholds: Partial<FreshnessThresholds> | undefined): ThresholdDraft => {
  const draft: ThresholdDraft = { ...EMPTY_DRAFT };
  if (!thresholds) return draft;
  for (const field of THRESHOLD_FIELDS) {
    const value = thresholds[field.key];
    draft[field.key] = value === null || value === undefined ? "" : String(value);
  }
  return draft;
};

/**
 * Parses the form into a request body. An empty box is `null` (rule a); anything that is not a
 * positive integer is refused here rather than sent — a "12.5 分钟" promise should not reach the
 * server as `12`, and `NaN` must never become a JSON `null` by accident.
 */
const bodyOf = (
  draft: ThresholdDraft,
):
  | { ok: true; body: FreshnessThresholds }
  | { ok: false; message: string } => {
  const body: FreshnessThresholds = {
    sync_sla_minutes: null,
    publish_sla_minutes: null,
    check_interval_minutes: null,
    content_review_days: null,
  };
  for (const field of THRESHOLD_FIELDS) {
    const raw = draft[field.key].trim();
    if (raw === "") continue;
    const value = Number(raw);
    if (!Number.isInteger(value) || value <= 0) return { ok: false, message: field.key };
    body[field.key] = value;
  }
  return { ok: true, body };
};

const ThresholdInputs = ({
  draft,
  disabled,
  clearKey,
  onChange,
  testIdPrefix,
}: {
  draft: ThresholdDraft;
  disabled: boolean;
  clearKey: string;
  onChange: (key: ThresholdKey, value: string) => void;
  testIdPrefix: string;
}) => {
  const t = useTranslate();
  return (
    <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-4">
      {THRESHOLD_FIELDS.map((field) => (
        <label key={field.key} className="block space-y-0.5 text-xs">
          <span className="text-muted-foreground">{t(field.labelKey)}</span>
          <Input
            type="number"
            min={1}
            inputMode="numeric"
            className="h-8 text-xs"
            value={draft[field.key]}
            placeholder={t(clearKey)}
            disabled={disabled}
            aria-label={t(field.labelKey)}
            title={t(field.hintKey)}
            data-testid={`${testIdPrefix}-${field.key}`}
            onChange={(event) => onChange(field.key, event.target.value)}
          />
        </label>
      ))}
    </div>
  );
};

const PolicySummary = ({ policy }: { policy: FreshnessPolicy }) => {
  const t = useTranslate();
  return (
    <div className="flex flex-wrap items-center gap-2 text-xs" data-testid="freshness-policy-summary">
      <Badge
        variant={policy.configured ? "secondary" : "outline"}
        data-testid="freshness-policy-summary-source"
        data-source={policy.source}
      >
        {t(policySourceLabelKey(policy.source))}
      </Badge>
      {policy.configured ? (
        <span className="text-muted-foreground">
          {THRESHOLD_FIELDS.map((field) => {
            const value = policy[field.key];
            return (
              <span key={field.key} className="mr-2">
                {t(field.labelKey)}：
                {value === null || value === undefined
                  ? t("datasets.freshness_policy_not_compared")
                  : value}
              </span>
            );
          })}
        </span>
      ) : (
        <span className="text-muted-foreground" data-testid="freshness-policy-summary-basis">
          {policy.basis || t("datasets.freshness_policy_unconfigured")}
        </span>
      )}
      {policy.updated_by && (
        <span className="text-muted-foreground">
          {t("datasets.freshness_policy_updated_by", { who: policy.updated_by })}
        </span>
      )}
    </div>
  );
};

const OverrideRow = ({
  override,
  canManage,
  busy,
  onSaved,
  notifyFailure,
}: {
  override: FreshnessDatasetOverride;
  canManage: boolean;
  busy: boolean;
  onSaved: () => Promise<void>;
  notifyFailure: (error: unknown) => void;
}) => {
  const t = useTranslate();
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState<ThresholdDraft>(() => draftOf(override.own));
  const [saving, setSaving] = useState(false);

  const write = async (body: FreshnessThresholds | null) => {
    setSaving(true);
    try {
      const path = `/datasets/${encodeURIComponent(override.dataset_id)}/freshness/policy`;
      if (body === null) {
        await api.delete(path);
      } else {
        await api.put(path, body);
      }
      setEditing(false);
      await onSaved();
    } catch (error) {
      notifyFailure(error);
    } finally {
      setSaving(false);
    }
  };

  const submit = async () => {
    const parsed = bodyOf(draft);
    if (!parsed.ok) {
      notifyFailure(t("datasets.freshness_policy_number_invalid", { field: parsed.message }));
      return;
    }
    await write(parsed.body);
  };

  const pinned = THRESHOLD_FIELDS.filter((field) => {
    const value = override.own[field.key];
    return value !== null && value !== undefined;
  });
  const inherited = THRESHOLD_FIELDS.length - pinned.length;

  return (
    <div className="rounded-md border p-2 text-xs" data-testid="freshness-policy-override">
      <div className="flex flex-wrap items-center gap-2">
        <span className="font-medium" data-testid="freshness-policy-override-name">
          {override.name || override.dataset_id}
        </span>
        <Badge variant={override.policy.source === "dataset" ? "secondary" : "outline"}>
          {t(policySourceLabelKey(override.policy.source))}
        </Badge>
        <span className="text-muted-foreground" data-testid="freshness-policy-override-own">
          {pinned.length === 0
            ? t("datasets.freshness_policy_inherits_all")
            : t("datasets.freshness_policy_pins", {
                fields: pinned.map((field) => t(field.labelKey)).join("、"),
                count: inherited,
              })}
        </span>
        {canManage && !editing && (
          <Button
            type="button"
            size="sm"
            variant="outline"
            className="ml-auto h-7 text-xs"
            data-testid="freshness-policy-override-edit"
            onClick={() => {
              setDraft(draftOf(override.own));
              setEditing(true);
            }}
          >
            {t("datasets.freshness_policy_edit")}
          </Button>
        )}
      </div>
      {editing && (
        <div className="mt-2 space-y-2">
          <ThresholdInputs
            draft={draft}
            disabled={saving || busy}
            clearKey="datasets.freshness_policy_inherit"
            onChange={(key, value) => setDraft((current) => ({ ...current, [key]: value }))}
            testIdPrefix="freshness-policy-override-input"
          />
          <div className="flex flex-wrap items-center gap-2">
            <Button
              type="button"
              size="sm"
              className="h-7 text-xs"
              disabled={saving || busy}
              data-testid="freshness-policy-override-save"
              onClick={() => void submit()}
            >
              {t("datasets.freshness_policy_save")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 text-xs"
              disabled={saving || busy}
              data-testid="freshness-policy-override-clear"
              onClick={() => void write(null)}
            >
              {t("datasets.freshness_policy_clear_override")}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="ghost"
              className="h-7 text-xs"
              disabled={saving}
              data-testid="freshness-policy-override-cancel"
              onClick={() => setEditing(false)}
            >
              {t("datasets.freshness_policy_cancel")}
            </Button>
          </div>
        </div>
      )}
    </div>
  );
};

export const FreshnessPolicyCard = () => {
  const t = useTranslate();
  const notify = useNotify();
  const tenantPermission = useCanAccess({ resource: "freshness-policy", action: "manage" });
  const datasetPermission = useCanAccess({ resource: "dataset", action: "manage" });
  const readPermission = useCanAccess({ resource: "freshness-policy", action: "read" });
  const canRead = readPermission.canAccess === true;

  const [settings, setSettings] = useState<FreshnessPolicySettings | null>(null);
  const [draft, setDraft] = useState<ThresholdDraft>(EMPTY_DRAFT);
  const [loading, setLoading] = useState(false);
  const [failed, setFailed] = useState(false);
  const [saving, setSaving] = useState(false);

  const notifyFailure = useCallback(
    (error: unknown) => {
      const message =
        typeof error === "string"
          ? error
          : error instanceof ApiError
            ? error.displayMessage
            : t("datasets.freshness_policy_save_failed");
      notify(message, { type: "error" });
    },
    [notify, t],
  );

  const apply = useCallback((next: FreshnessPolicySettings) => {
    setSettings(next);
    setDraft(draftOf(next.tenant));
  }, []);

  const load = useCallback(async () => {
    if (!canRead) return;
    setLoading(true);
    setFailed(false);
    try {
      const next = await unwrap(
        api.get<ApiEnvelope<FreshnessPolicySettings>>("/knowledge-freshness/policy"),
      );
      apply(next);
    } catch (error) {
      setFailed(true);
      setSettings(null);
      notifyFailure(error);
    } finally {
      setLoading(false);
    }
  }, [apply, canRead, notifyFailure]);

  useEffect(() => {
    void load();
  }, [load]);

  const writeTenant = async (body: FreshnessThresholds | null) => {
    setSaving(true);
    try {
      if (body === null) {
        await api.delete("/knowledge-freshness/policy");
      } else {
        await api.put("/knowledge-freshness/policy", body);
      }
      await load();
    } catch (error) {
      notifyFailure(error);
    } finally {
      setSaving(false);
    }
  };

  const submitTenant = async () => {
    const parsed = bodyOf(draft);
    if (!parsed.ok) {
      notifyFailure(t("datasets.freshness_policy_number_invalid", { field: parsed.message }));
      return;
    }
    await writeTenant(parsed.body);
  };

  const canManageTenant = tenantPermission.canAccess === true && !tenantPermission.isPending;
  const canManageDataset = datasetPermission.canAccess === true && !datasetPermission.isPending;
  const overrides = settings?.overrides ?? [];

  return (
    <Card data-testid="freshness-policy-card">
      <CardHeader>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <Gauge className="size-4" aria-hidden />
            <span className="font-medium">{t("datasets.freshness_policy_title")}</span>
            <span className="text-xs text-muted-foreground">
              {t("datasets.freshness_policy_subtitle")}
            </span>
          </div>
          <button
            type="button"
            className="inline-flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
            onClick={() => void load()}
            aria-label={t("datasets.freshness_refresh")}
            data-testid="freshness-policy-refresh"
          >
            <RefreshCw className="size-3" aria-hidden />
            {t("datasets.freshness_refresh")}
          </button>
        </div>
      </CardHeader>
      <CardContent className="space-y-3">
        {readPermission.isPending && (
          <Skeleton className="h-20 w-full" data-testid="freshness-policy-loading" />
        )}

        {!readPermission.isPending && !canRead && (
          <div
            className="flex items-start gap-1 text-xs text-muted-foreground"
            data-testid="freshness-policy-noaccess"
          >
            <CircleAlert className="mt-0.5 size-3 shrink-0" aria-hidden />
            <span>{t("datasets.freshness_policy_noaccess")}</span>
          </div>
        )}

        {canRead && loading && !settings && (
          <Skeleton className="h-20 w-full" data-testid="freshness-policy-loading" />
        )}

        {failed && (
          <div className="text-xs text-destructive" data-testid="freshness-policy-error">
            {t("datasets.freshness_load_failed")}
          </div>
        )}

        {settings && (
          <>
            <div className="space-y-2" data-testid="freshness-policy-tenant">
              <div className="flex flex-wrap items-center gap-2 text-xs">
                <span className="font-medium">{t("datasets.freshness_policy_tenant")}</span>
                <PolicySummary policy={settings.tenant} />
              </div>
              {canManageTenant ? (
                <>
                  <ThresholdInputs
                    draft={draft}
                    disabled={saving}
                    clearKey="datasets.freshness_policy_not_compared"
                    onChange={(key, value) => setDraft((current) => ({ ...current, [key]: value }))}
                    testIdPrefix="freshness-policy-input"
                  />
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      type="button"
                      size="sm"
                      className="h-7 text-xs"
                      disabled={saving}
                      data-testid="freshness-policy-save"
                      onClick={() => void submitTenant()}
                    >
                      {t("datasets.freshness_policy_save")}
                    </Button>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      className="h-7 text-xs"
                      disabled={saving || !settings.tenant.configured}
                      data-testid="freshness-policy-clear"
                      onClick={() => void writeTenant(null)}
                    >
                      {t("datasets.freshness_policy_clear")}
                    </Button>
                    <span className="text-xs text-muted-foreground">
                      {t("datasets.freshness_policy_empty_hint")}
                    </span>
                  </div>
                </>
              ) : (
                <div
                  className="flex items-start gap-1 text-xs text-muted-foreground"
                  data-testid="freshness-policy-readonly"
                >
                  <CircleAlert className="mt-0.5 size-3 shrink-0" aria-hidden />
                  <span>{t("datasets.freshness_policy_readonly")}</span>
                </div>
              )}
            </div>

            <div className="space-y-1" data-testid="freshness-policy-overrides">
              <div className="text-xs text-muted-foreground">
                {t("datasets.freshness_policy_overrides", { count: overrides.length })}
              </div>
              {overrides.length === 0 ? (
                <div className="text-xs text-muted-foreground" data-testid="freshness-policy-overrides-empty">
                  {t("datasets.freshness_policy_overrides_empty")}
                </div>
              ) : (
                overrides.map((override) => (
                  <OverrideRow
                    key={override.dataset_id}
                    override={override}
                    canManage={canManageDataset}
                    busy={saving}
                    onSaved={load}
                    notifyFailure={notifyFailure}
                  />
                ))
              )}
            </div>
          </>
        )}
      </CardContent>
    </Card>
  );
};
