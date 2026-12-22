import { Link } from "react-router-dom";
import { useTranslate } from "ra-core";

/**
 * Direct entry to /logical-documents. Logical documents have no tenant-wide list
 * endpoint, so this route explains where the status page lives instead of rendering
 * a blank page or an empty data table.
 */
export const LogicalDocumentList = () => {
  const t = useTranslate();
  return (
    <div className="mx-auto w-full max-w-3xl space-y-4 p-4">
      <h1 className="text-xl font-semibold">{t("logical_documents.list_title")}</h1>
      <p className="text-sm text-muted-foreground">{t("logical_documents.list_desc")}</p>
      <Link
        to="/knowledge-freshness"
        className="inline-flex items-center rounded-md border px-3 py-1.5 text-sm font-medium hover:bg-muted"
      >
        {t("logical_documents.list_go_freshness")}
      </Link>
    </div>
  );
};
