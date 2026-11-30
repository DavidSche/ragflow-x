import type { ResourceProps } from "ra-core";
import { FileClock } from "lucide-react";
import { LogicalDocumentStatusShow } from "./LogicalDocumentStatusShow";

/**
 * `logical-documents` has no list and no create: the only surface is the status page that
 * the freshness panel's `view_status` action opens. Registering it as a resource (instead of
 * an ad-hoc custom route) keeps one name for the permission alias in authProvider
 * (`logical-document:read`, the same resource the access table names) and one path shape the
 * panel can link to.
 */
export const logicalDocuments: ResourceProps = {
  name: "logical-documents",
  show: LogicalDocumentStatusShow,
  recordRepresentation: (record) => record?.name ?? record?.id,
  options: { label: "逻辑文档" },
  icon: FileClock,
};
