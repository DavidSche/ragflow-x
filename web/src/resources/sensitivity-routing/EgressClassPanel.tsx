import { useCallback, useEffect, useState } from "react";
import { useCanAccess, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Save } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";

export const EGRESS_CLASSES = ["local", "external"] as const;
export type EgressClass = (typeof EGRESS_CLASSES)[number];

interface ProviderOption {
  id: string;
  name: string;
}

const errorMessage = (error: unknown, fallback: string) =>
  error instanceof ApiError ? error.displayMessage : error instanceof Error ? error.message : fallback;

const knownClass = (value: string): EgressClass | "" =>
  EGRESS_CLASSES.includes(value as EgressClass) ? (value as EgressClass) : "";

/**
 * Provider egress-class controls (doc/develop 419 row 11 / G8).
 *
 * The backend exposes one write endpoint (`PUT /model-providers/:id/egress-class`,
 * requiring `model-provider:manage`) and lists providers through
 * `GET /model-providers` (requiring `model-provider:read`). The provider list
 * response does not carry the stored egress class, so this panel only shows the
 * class saved in the current session; the backend treats an unset provider as
 * `external` (fail-closed). Without read no request is issued; without manage no
 * save button is rendered.
 */
export function EgressClassPanel() {
  const t = useTranslate();
  const notify = useNotify();
  const read = useCanAccess({ resource: "model-provider", action: "read" });
  const manage = useCanAccess({ resource: "model-provider", action: "manage" });
  const canRead = read.canAccess === true;
  const canManage = manage.canAccess === true;

  const [providers, setProviders] = useState<ProviderOption[]>([]);
  const [saved, setSaved] = useState<Record<string, EgressClass>>({});
  const [drafts, setDrafts] = useState<Record<string, EgressClass | "">>({});
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [savingId, setSavingId] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setLoadError("");
    try {
      const data = await unwrap(api.get<ApiEnvelope<ProviderOption[]>>("/model-providers"));
      const rows = Array.isArray(data) ? data : [];
      setProviders(rows.map((row) => ({ id: row.id, name: row.name })));
    } catch (error) {
      setLoadError(errorMessage(error, t("sensitivityRouting.egress_load_failed")));
    } finally {
      setLoading(false);
    }
  }, [t]);

  useEffect(() => {
    if (!canRead) return;
    void load();
  }, [canRead, load]);

  const save = async (provider: ProviderOption) => {
    const selected = drafts[provider.id] ?? "";
    if (!selected) {
      notify(t("sensitivityRouting.egress_select_required"), { type: "error" });
      return;
    }
    setSavingId(provider.id);
    try {
      const updated = await unwrap(
        api.put<ApiEnvelope<{ egress_class?: string }>>(
          `/model-providers/${encodeURIComponent(provider.id)}/egress-class`,
          { egress_class: selected },
        ),
      );
      const stored = knownClass(updated?.egress_class ?? selected);
      setSaved((prev) => ({ ...prev, [provider.id]: stored || selected }));
      notify(t("sensitivityRouting.egress_saved"), { type: "success" });
    } catch (error) {
      notify(errorMessage(error, t("sensitivityRouting.egress_save_failed")), { type: "error" });
    } finally {
      setSavingId("");
    }
  };

  if (!canRead) return null;

  return (
    <Card data-testid="sensitivity-routing-egress">
      <CardHeader>
        <CardTitle>{t("sensitivityRouting.egress_title")}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        <p className="text-xs text-muted-foreground">{t("sensitivityRouting.egress_hint")}</p>
        {loading ? (
          <div className="space-y-2" data-testid="sensitivity-routing-egress-loading">
            <Skeleton className="h-12 w-full" />
            <Skeleton className="h-12 w-full" />
          </div>
        ) : null}
        {loadError ? (
          <div className="flex flex-wrap items-center gap-2 text-sm text-destructive" data-testid="sensitivity-routing-egress-error">
            <span>{loadError}</span>
            <Button size="sm" variant="outline" onClick={() => void load()}>
              {t("sensitivityRouting.retry")}
            </Button>
          </div>
        ) : null}
        {!loading && !loadError && providers.length === 0 ? (
          <p className="rounded border border-dashed p-4 text-center text-sm text-muted-foreground" data-testid="sensitivity-routing-egress-empty">
            {t("sensitivityRouting.egress_empty")}
          </p>
        ) : null}
        {!loading && !loadError
          ? providers.map((provider) => (
              <div
                key={provider.id}
                data-testid={`sensitivity-routing-egress-${provider.id}`}
                className="flex flex-col gap-2 rounded-md border p-3 sm:flex-row sm:items-end sm:justify-between"
              >
                <div className="min-w-0">
                  <p className="break-words text-sm font-medium">{provider.name}</p>
                  <p className="text-xs text-muted-foreground">
                    {t("sensitivityRouting.egress_current", {
                      value: saved[provider.id]
                        ? t(`sensitivityRouting.egress_${saved[provider.id]}`)
                        : t("sensitivityRouting.egress_unknown"),
                    })}
                  </p>
                </div>
                {canManage ? (
                  <div className="flex flex-wrap items-end gap-2">
                    <label className="space-y-1 text-xs">
                      <span className="block text-muted-foreground">
                        {t("sensitivityRouting.egress_class")}
                      </span>
                      <select
                        data-testid={`sensitivity-routing-egress-select-${provider.id}`}
                        className="h-9 w-full min-w-36 rounded-md border bg-background px-2 text-sm sm:w-auto"
                        value={drafts[provider.id] ?? ""}
                        onChange={(event) =>
                          setDrafts({
                            ...drafts,
                            [provider.id]: knownClass(event.target.value),
                          })
                        }
                      >
                        <option value="">{t("sensitivityRouting.egress_select_placeholder")}</option>
                        {EGRESS_CLASSES.map((value) => (
                          <option key={value} value={value}>
                            {t(`sensitivityRouting.egress_${value}`)}
                          </option>
                        ))}
                      </select>
                    </label>
                    <Button
                      size="sm"
                      disabled={savingId === provider.id}
                      data-testid={`sensitivity-routing-egress-save-${provider.id}`}
                      onClick={() => void save(provider)}
                    >
                      <Save className="size-4" /> {t("sensitivityRouting.save")}
                    </Button>
                  </div>
                ) : null}
              </div>
            ))
          : null}
      </CardContent>
    </Card>
  );
}
