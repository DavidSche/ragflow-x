import type { ResourceProps } from "ra-core";
import { FileClock } from "lucide-react";
import { LogicalDocumentStatusShow } from "./LogicalDocumentStatusShow";
import { LogicalDocumentList } from "./LogicalDocumentList";

/**
 * `logical-documents` has no records listing of its own — the only data surface is the
 * status page that the freshness panel's `view_status` action opens. The list route still
 * renders an explanatory placeholder so a direct visit never lands on an empty shell
 * (doc/440 §3). Registering it as a resource (instead of an ad-hoc custom route) keeps one
 * name for the permission alias in authProvider (`logical-document:read`, the same resource
 * the access table names) and one path shape the panel can link to.
 */
export const logicalDocuments: ResourceProps = {
  name: "logical-documents",
  list: LogicalDocumentList,
  show: LogicalDocumentStatusShow,
  recordRepresentation: (record) => record?.name ?? record?.id,
  options: { label: "逻辑文档" },
  icon: FileClock,
};
