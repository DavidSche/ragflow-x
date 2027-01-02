import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Plus, Power, Trash2 } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";

export type RoutingLevel = "public" | "internal" | "restricted" | "confidential" | "top_secret";

export interface SensitivityRoutingPolicy {
  id: string;
  tenant_id: string;
  sensitivity: RoutingLevel;
  model_alias: string;
  max_top_k: number;
  max_top_n: number;
  min_similarity_threshold: number;
  enabled: boolean;
  created_by: string;
  created_at: string;
  updated_at: string;
}

export interface SubmitPolicyInput {
  sensitivity: RoutingLevel;
  model_alias: string;
  max_top_k: number;
  max_top_n: number;
  min_similarity_threshold: number;
  enabled: boolean;
}

export const ROUTING_LEVELS: readonly RoutingLevel[] = [
  "public",
  "internal",
  "restricted",
  "confidential",
  "top_secret",
];

const DEFAULT_FORM = {
  sensitivity: "internal" as RoutingLevel,
  model_alias: "",
  max_top_k: 0,
  max_top_n: 0,
  min_similarity_threshold: 0,
  enabled: true,
};

const errorMessage = (error: unknown, fallback: string) =>
  error instanceof ApiError ? error.displayMessage : error instanceof Error ? error.message : fallback;

/**
 * Sensitivity routing policy console (doc/develop 419 row 11 / G8).
 *
 * The backend contract is one row per (tenant, sensitivity): list, upsert by
 * sensitivity and delete by sensitivity. Cards are used instead of a fixed table
 * so thresholds, depth caps and actions stay readable at 390px. Reads are gated
 * on `sensitivity-routing:read`; saves and deletes on `sensitivity-routing:manage`.
 * A user without read never issues a request, and an unresolved permission answer
 * hides every write control.
 */
export function SensitivityRoutingPolicyList() {
  const t = useTranslate();
  const notify = useNotify();
  const read = useCanAccess({ resource: "sensitivity-routing", action: "read" });
  const manage = useCanAccess({ resource: "sensitivity-routing", action: "manage" });
  const canRead = read.canAccess === true;
  const canManage = manage.canAccess === true;

  const [policies, setPolicies] = useState<SensitivityRoutingPolicy[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [formOpen, setFormOpen] = useState(false);
  const [form, setForm] = useState(DEFAULT_FORM);
  const [formError, setFormError] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [busyLevel, setBusyLevel] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<SensitivityRoutingPolicy | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setLoadError("");
    try {
      const data = await unwrap(
        api.get<ApiEnvelope<SensitivityRoutingPolicy[]>>("/sensitivity-routing/policies"),
      );
      setPolicies(Array.isArray(data) ? data : []);
    } catch (error) {
      setLoadError(errorMessage(error, t("sensitivityRouting.load_failed")));
    } finally {
      setLoading(false);
    }
  }, [t]);

  useEffect(() => {
    if (!canRead) return;
    void load();
  }, [canRead, load]);

  const openForm = (policy?: SensitivityRoutingPolicy) => {
    setFormError("");
    setForm(
      policy
        ? {
            sensitivity: policy.sensitivity,
            model_alias: policy.model_alias,
            max_top_k: policy.max_top_k,
            max_top_n: policy.max_top_n,
            min_similarity_threshold: policy.min_similarity_threshold,
            enabled: policy.enabled,
          }
        : DEFAULT_FORM,
    );
    setFormOpen(true);
  };

  const submit = async () => {
    if (form.model_alias.trim().length > 128) {
      setFormError(t("sensitivityRouting.alias_too_long"));
      return;
    }
    if (!Number.isInteger(form.max_top_k) || form.max_top_k < 0) {
      setFormError(t("sensitivityRouting.top_k_invalid"));
      return;
    }
    if (!Number.isInteger(form.max_top_n) || form.max_top_n < 0) {
      setFormError(t("sensitivityRouting.top_n_invalid"));
      return;
    }
    if (
      !Number.isFinite(form.min_similarity_threshold) ||
      form.min_similarity_threshold < 0 ||
      form.min_similarity_threshold > 1
    ) {
      setFormError(t("sensitivityRouting.similarity_invalid"));
      return;
    }
    setSubmitting(true);
    setFormError("");
    try {
      const input: SubmitPolicyInput = {
        sensitivity: form.sensitivity,
        model_alias: form.model_alias.trim(),
        max_top_k: form.max_top_k,
        max_top_n: form.max_top_n,
        min_similarity_threshold: form.min_similarity_threshold,
        enabled: form.enabled,
      };
      const existed = policies.some((policy) => policy.sensitivity === form.sensitivity);
      await unwrap(api.post<ApiEnvelope<SensitivityRoutingPolicy>>("/sensitivity-routing/policies", input));
      notify(
        t(existed ? "sensitivityRouting.update_success" : "sensitivityRouting.create_success"),
        { type: "success" },
      );
      setFormOpen(false);
      setForm(DEFAULT_FORM);
      await load();
    } catch (error) {
      setFormError(errorMessage(error, t("sensitivityRouting.create_failed")));
    } finally {
      setSubmitting(false);
    }
  };

  const toggleEnabled = async (policy: SensitivityRoutingPolicy) => {
    setBusyLevel(policy.sensitivity);
    try {
      await unwrap(
        api.post<ApiEnvelope<SensitivityRoutingPolicy>>("/sensitivity-routing/policies", {
          sensitivity: policy.sensitivity,
          model_alias: policy.model_alias,
          max_top_k: policy.max_top_k,
          max_top_n: policy.max_top_n,
          min_similarity_threshold: policy.min_similarity_threshold,
          enabled: !policy.enabled,
        } satisfies SubmitPolicyInput),
      );
      notify(t("sensitivityRouting.update_success"), { type: "success" });
      await load();
    } catch (error) {
      notify(errorMessage(error, t("sensitivityRouting.update_failed")), { type: "error" });
    } finally {
      setBusyLevel("");
    }
  };

  const revoke = async () => {
    if (!deleteTarget) return;
    const policy = deleteTarget;
    setBusyLevel(policy.sensitivity);
    try {
      await unwrap(
        api.delete<ApiEnvelope<{ deleted: boolean }>>(
          `/sensitivity-routing/policies/${encodeURIComponent(policy.sensitivity)}`,
        ),
      );
      notify(t("sensitivityRouting.delete_success"), { type: "success" });
      setDeleteTarget(null);
      await load();
    } catch (error) {
      notify(errorMessage(error, t("sensitivityRouting.delete_failed")), { type: "error" });
    } finally {
      setBusyLevel("");
    }
  };

  if (!canRead) {
    return (
      <Card data-testid="sensitivity-routing-policies">
        <CardHeader>
          <CardTitle>{t("sensitivityRouting.policies_title")}</CardTitle>
        </CardHeader>
        <CardContent>
          <p className="text-sm text-muted-foreground" data-testid="sensitivity-routing-policies-forbidden">
            {t("sensitivityRouting.policies_forbidden")}
          </p>
        </CardContent>
      </Card>
    );
  }

  return (
    <Card data-testid="sensitivity-routing-policies">
      <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-2">
        <CardTitle>{t("sensitivityRouting.policies_title")}</CardTitle>
        {canManage ? (
          <Button
            size="sm"
            data-testid="sensitivity-routing-create-trigger"
            onClick={() => openForm()}
          >
            <Plus className="size-4" /> {t("sensitivityRouting.create_action")}
          </Button>
        ) : null}
      </CardHeader>
      <CardContent className="space-y-3">
        <p className="text-xs text-muted-foreground">{t("sensitivityRouting.policies_hint")}</p>
        {loading ? (
          <div className="space-y-2" data-testid="sensitivity-routing-loading">
            <Skeleton className="h-16 w-full" />
            <Skeleton className="h-16 w-full" />
          </div>
        ) : null}
        {loadError ? (
          <div className="flex flex-wrap items-center gap-2 text-sm text-destructive" data-testid="sensitivity-routing-load-error">
            <span>{loadError}</span>
            <Button size="sm" variant="outline" onClick={() => void load()}>
              {t("sensitivityRouting.retry")}
            </Button>
          </div>
        ) : null}
        {!loading && !loadError && policies.length === 0 ? (
          <p className="rounded border border-dashed p-4 text-center text-sm text-muted-foreground" data-testid="sensitivity-routing-empty">
            {t("sensitivityRouting.policies_empty")}
          </p>
        ) : null}
        {!loading && !loadError
          ? policies.map((policy) => (
              <div
                key={policy.id || policy.sensitivity}
                data-testid={`sensitivity-routing-policy-${policy.sensitivity}`}
                className="rounded-md border p-3"
              >
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <div className="min-w-0">
                    <p className="break-words text-sm font-medium">
                      {t(`sensitivityRouting.level_${policy.sensitivity}`)}
                    </p>
                    <p className="break-all text-xs text-muted-foreground">
                      {policy.model_alias || t("sensitivityRouting.model_default")}
                    </p>
                  </div>
                  <Badge variant={policy.enabled ? "default" : "secondary"}>
                    {policy.enabled ? t("sensitivityRouting.enabled") : t("sensitivityRouting.disabled")}
                  </Badge>
                </div>
                <dl className="mt-2 grid gap-x-4 gap-y-1 text-xs sm:grid-cols-3">
                  <div>
                    <dt className="text-muted-foreground">{t("sensitivityRouting.max_top_k")}</dt>
                    <dd className="font-medium">{policy.max_top_k}</dd>
                  </div>
                  <div>
                    <dt className="text-muted-foreground">{t("sensitivityRouting.max_top_n")}</dt>
                    <dd className="font-medium">{policy.max_top_n}</dd>
                  </div>
                  <div>
                    <dt className="text-muted-foreground">{t("sensitivityRouting.min_similarity_threshold")}</dt>
                    <dd className="font-medium">{policy.min_similarity_threshold}</dd>
                  </div>
                </dl>
                {canManage ? (
                  <div className="mt-3 flex flex-wrap gap-2">
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={busyLevel === policy.sensitivity}
                      data-testid={`sensitivity-routing-edit-${policy.sensitivity}`}
                      onClick={() => openForm(policy)}
                    >
                      {t("sensitivityRouting.edit_action")}
                    </Button>
                    <Button
                      size="sm"
                      variant="outline"
                      disabled={busyLevel === policy.sensitivity}
                      data-testid={`sensitivity-routing-toggle-${policy.sensitivity}`}
                      onClick={() => void toggleEnabled(policy)}
                    >
                      <Power className="size-4" />
                      {policy.enabled
                        ? t("sensitivityRouting.disable_action")
                        : t("sensitivityRouting.enable_action")}
                    </Button>
                    <Button
                      size="sm"
                      variant="ghost"
                      disabled={busyLevel === policy.sensitivity}
                      data-testid={`sensitivity-routing-delete-${policy.sensitivity}`}
                      onClick={() => setDeleteTarget(policy)}
                    >
                      <Trash2 className="size-4 text-destructive" />
                      {t("sensitivityRouting.delete_action")}
                    </Button>
                  </div>
                ) : null}
              </div>
            ))
          : null}
      </CardContent>

      <Dialog open={formOpen} onOpenChange={setFormOpen}>
        <DialogContent className="max-h-[calc(100dvh-2rem)] overflow-y-auto">
          <DialogHeader>
            <DialogTitle>
              {t(policies.length > 0 ? "sensitivityRouting.form_title" : "sensitivityRouting.create_title")}
            </DialogTitle>
          </DialogHeader>
          <div className="space-y-3">
            <label className="block space-y-1 text-sm">
              <span>{t("sensitivityRouting.sensitivity")}</span>
              <select
                data-testid="sensitivity-routing-level"
                className="h-9 w-full rounded-md border bg-background px-3 text-sm"
                value={form.sensitivity}
                onChange={(event) =>
                  setForm({ ...form, sensitivity: event.target.value as RoutingLevel })
                }
              >
                {ROUTING_LEVELS.map((level) => (
                  <option key={level} value={level}>
                    {t(`sensitivityRouting.level_${level}`)}
                  </option>
                ))}
              </select>
            </label>
            <label className="block space-y-1 text-sm">
              <span>{t("sensitivityRouting.model_alias")}</span>
              <Input
                data-testid="sensitivity-routing-alias"
                value={form.model_alias}
                maxLength={128}
                placeholder={t("sensitivityRouting.model_alias_hint")}
                onChange={(event) => setForm({ ...form, model_alias: event.target.value })}
              />
            </label>
            <div className="grid gap-3 sm:grid-cols-3">
              <label className="block space-y-1 text-sm">
                <span>{t("sensitivityRouting.max_top_k")}</span>
                <Input
                  data-testid="sensitivity-routing-top-k"
                  type="number"
                  min={0}
                  value={form.max_top_k}
                  onChange={(event) => setForm({ ...form, max_top_k: Number(event.target.value) })}
                />
              </label>
              <label className="block space-y-1 text-sm">
                <span>{t("sensitivityRouting.max_top_n")}</span>
                <Input
                  data-testid="sensitivity-routing-top-n"
                  type="number"
                  min={0}
                  value={form.max_top_n}
                  onChange={(event) => setForm({ ...form, max_top_n: Number(event.target.value) })}
                />
              </label>
              <label className="block space-y-1 text-sm">
                <span>{t("sensitivityRouting.min_similarity_threshold")}</span>
                <Input
                  data-testid="sensitivity-routing-similarity"
                  type="number"
                  min={0}
                  max={1}
                  step={0.01}
                  value={form.min_similarity_threshold}
                  onChange={(event) =>
                    setForm({ ...form, min_similarity_threshold: Number(event.target.value) })
                  }
                />
              </label>
            </div>
            <label className="flex items-center gap-2 text-sm">
              <input
                data-testid="sensitivity-routing-enabled"
                type="checkbox"
                checked={form.enabled}
                onChange={(event) => setForm({ ...form, enabled: event.target.checked })}
              />
              <span>{t("sensitivityRouting.enabled")}</span>
            </label>
            {formError ? (
              <p className="text-sm text-destructive" role="alert" data-testid="sensitivity-routing-form-error">
                {formError}
              </p>
            ) : null}
            <div className="flex flex-wrap justify-end gap-2">
              <Button variant="outline" onClick={() => setFormOpen(false)} disabled={submitting}>
                {t("sensitivityRouting.cancel")}
              </Button>
              <Button data-testid="sensitivity-routing-submit" onClick={() => void submit()} disabled={submitting}>
                {submitting ? t("sensitivityRouting.saving") : t("sensitivityRouting.save")}
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      <ConfirmDialog
        open={deleteTarget !== null}
        onOpenChange={(open) => {
          if (!open) setDeleteTarget(null);
        }}
        title={t("sensitivityRouting.delete_title")}
        message={t("sensitivityRouting.delete_confirm", {
          name: deleteTarget ? t(`sensitivityRouting.level_${deleteTarget.sensitivity}`) : "",
        })}
        confirmLabel={t("sensitivityRouting.delete_action")}
        cancelLabel={t("sensitivityRouting.cancel")}
        onConfirm={() => void revoke()}
        loading={busyLevel !== ""}
      />
    </Card>
  );
}
