import { useCallback } from "react";
import { useGetIdentity } from "ra-core";

/**
 * Resolves the cross-workspace read/write scope for a dataset child panel.
 *
 * The dataset show page is reachable for a foreign workspace through
 * `?scope=all`; every child request must then name the dataset's own tenant
 * (`?scope=specific&tenant_id=…`), or the backend resolves the id against the
 * caller's tenant and answers 404. `ready` stays false until identity resolves
 * so a panel never fires that unscoped request first and never retries it.
 */
export function useDatasetScope(record?: { tenant_id?: string } | null) {
  const { data: identity, isLoading } = useGetIdentity();
  const identityTenantID = (identity as { tenant_id?: string } | undefined)?.tenant_id;
  const recordTenantID = record?.tenant_id;
  const crossTenant = Boolean(
    identityTenantID && recordTenantID && identityTenantID !== recordTenantID,
  );
  const scopeQuery =
    crossTenant && recordTenantID
      ? `?scope=specific&tenant_id=${encodeURIComponent(recordTenantID)}`
      : "";
  const scopePath = useCallback(
    (path: string) => {
      if (!scopeQuery) return path;
      return `${path}${path.includes("?") ? "&" : "?"}${scopeQuery.slice(1)}`;
    },
    [scopeQuery],
  );
  return { scopeQuery, scopePath, ready: !isLoading };
}
