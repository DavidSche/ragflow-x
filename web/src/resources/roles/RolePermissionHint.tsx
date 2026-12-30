import { useTranslate } from "ra-core";

// Banner above the permission matrix. The "no permissions configured" copy
// describes an empty permission set, not every editable custom role: a role
// with saved allow/deny rows renders those rows in the matrix, so telling the
// reader it has no permissions contradicts the matrix right below it.
export function RolePermissionHint({
  builtin,
  writable,
  permissionCount,
}: {
  builtin: boolean;
  writable: boolean;
  permissionCount: number;
}) {
  const t = useTranslate();
  if (builtin) {
    return (
      <div className="rounded border bg-muted p-3 text-sm text-muted-foreground">
        {t("roles.builtin_note")}
      </div>
    );
  }
  if (!writable) {
    return (
      <div className="rounded border bg-muted p-3 text-sm text-muted-foreground">
        {t("roles.shared_readonly_note")}
      </div>
    );
  }
  if (permissionCount > 0) return null;
  return <p className="text-sm text-muted-foreground">{t("roles.no_permissions")}</p>;
}
