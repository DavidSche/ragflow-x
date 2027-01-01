import { useCallback, useEffect, useState, type ReactNode } from "react";
import type { ResourceProps } from "ra-core";
import { useCanAccess, useGetIdentity, useGetList, useNavigate, useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { Archive, Boxes, CheckCircle2, CircleAlert, Copy, Download, Loader2, Plus, RefreshCw, RotateCcw, ShieldCheck, Sparkles, Upload } from "lucide-react";
import { api, unwrap, ApiError, type ApiEnvelope } from "../../lib/api";
import { cn } from "@/lib/utils";
import { normalizeAssetMapItems } from "../../lib/assetMap";
import { PARAMETER_PROFILES, PROMPT_PRESETS } from "../workbench/prompt-presets";
import { KnowledgeHealthCards, type KnowledgeHealthSummary } from "./KnowledgeHealthCards";
import { KnowledgeChangeWorkbench } from "./KnowledgeChangeWorkbench";
import { KnowledgeQualityPanel } from "./KnowledgeQualityPanel";

interface PageEnvelope<T> { items: T[]; total: number; }
interface TemplateAsset {
  id: string; key: string; name: string; app_types: string; description: string;
  latest_version: number; source: string; status: string; payload_json: string;
}
interface PromptPolicy {
  id: string; scope: string; object_id: string; version: number; active: boolean;
  preset_id: string; profile_id: string; payload: string; created_at: string;
}
interface LifecycleDataset {
  id: string; name: string; owner_id: string; owner_team_id: string; source_type: string;
  business_domain: string; sensitivity: string; expires_at?: string; review_status: string;
  quality_score: number; lifecycle_status: string;
}
interface EvalSet { id: string; name: string; app_type: string; item_count: number; status: string; }
interface EvalCase {
  id: string; question: string; expected_answer: string; source: string;
  status?: string; expected_keywords?: string; expected_citation_doc_ids?: string;
  source_answer_snapshot_id?: string; knowledge_version?: string; assistant_release_id?: string;
  retrieval_config_version?: string; binding_status?: string; redaction_summary_json?: string;
  confirmed_by?: string; confirmed_at?: string;
}
interface PolicyObject { id: string; name: string; }
interface KnowledgeAssetEvidence {
  answer_snapshot_id: string; request_id: string; citation_id: string; chunk_id: string;
  document_id: string; document_version: string; citation_locator: string; citation_hash: string;
  created_at: string;
}
interface KnowledgeAssetTrace {
  trace_id: string; request_id: string; assistant_id: string; app_type: string;
  channel: string; status: string;
}
interface KnowledgeAssetTask {
  id: string; title: string; category: string; status: string; priority: string;
  owner_id: string; source_chunk_id: string; source_document_version: string;
  regression_status: string; created_at: string;
}
interface KnowledgeAssetMapItem extends LifecycleDataset {
  lifecycle_status: string; assistant_ids: string[]; assistant_release_ids: string[];
  trace_runs: KnowledgeAssetTrace[]; chunk_evidence: KnowledgeAssetEvidence[];
  knowledge_tasks: KnowledgeAssetTask[];
}

const appTypes = (value: string) => value.split(",").map((item) => item.trim()).filter(Boolean).join(" / ");
const dateValue = (value?: string) => value ? value.slice(0, 10) : "";

const APP_TYPE_OPTIONS = [
  { value: "chat", labelKey: "assetGovernance.app_type_chat" },
  { value: "search", labelKey: "assetGovernance.app_type_search" },
  { value: "agent", labelKey: "assetGovernance.app_type_agent" },
] as const;

const SENSITIVITY_OPTIONS = [
  { value: "public", labelKey: "assetGovernance.sensitivity_public" },
  { value: "internal", labelKey: "assetGovernance.sensitivity_internal" },
  { value: "restricted", labelKey: "assetGovernance.sensitivity_restricted" },
  { value: "confidential", labelKey: "assetGovernance.sensitivity_confidential" },
  { value: "top_secret", labelKey: "assetGovernance.sensitivity_top_secret" },
] as const;

const TEMPLATE_KEY_PATTERN = /^[a-z0-9][a-z0-9_-]{1,94}$/;
const TEMPLATE_PAYLOAD_SKELETON = JSON.stringify({
  description: "",
  promptPresetId: "enterprise-qa",
  parameterProfileId: "balanced",
  datasetSuggestions: [],
  evaluationQuestions: [],
}, null, 2);
const POLICY_PAYLOAD_SKELETON = JSON.stringify({
  system: "",
  prologue: "",
  empty_response: "",
}, null, 2);
const DEFAULT_EVAL_CASES = "报销流程是什么？|按制度审批\n年假如何申请？|提交申请";

const emptyTemplate = {
  key: "",
  name: "",
  description: "",
  app_types: "chat",
  status: "draft",
  payload_json: TEMPLATE_PAYLOAD_SKELETON,
};
const defaultPolicyForm = {
  scope: "tenant",
  object_id: "",
  preset_id: "",
  profile_id: "balanced",
  payload: POLICY_PAYLOAD_SKELETON,
};
const defaultEvalForm = { name: "", app_type: "chat", cases: DEFAULT_EVAL_CASES };

const parseAppTypes = (value: string) =>
  value.split(",").map((item) => item.trim()).filter(Boolean).filter((item, index, list) => list.indexOf(item) === index);

type JsonError = { kind: "syntax" | "object"; line?: number };
type JsonCheck = { parsed?: Record<string, unknown>; error?: JsonError };

const checkJsonObject = (text: string): JsonCheck => {
  const trimmed = text.trim();
  if (!trimmed) return { parsed: {} };
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
      return { error: { kind: "object" } };
    }
    return { parsed: parsed as Record<string, unknown> };
  } catch (error) {
    const message = error instanceof Error ? error.message : "";
    const lineMatch = message.match(/line (\d+)/i);
    const positionMatch = message.match(/position (\d+)/i);
    let line = lineMatch ? Number(lineMatch[1]) : undefined;
    if (!line && positionMatch) {
      line = trimmed.slice(0, Number(positionMatch[1])).split("\n").length;
    }
    return { error: { kind: "syntax", line } };
  }
};

const formatPayload = (raw: string) => {
  const trimmed = raw?.trim();
  if (!trimmed) return JSON.stringify({}, null, 2);
  try {
    return JSON.stringify(JSON.parse(trimmed), null, 2);
  } catch {
    return raw;
  }
};

const selectClassName = "h-9 w-full rounded border bg-background px-2 text-sm";

const ScrollableDialog = ({
  open,
  onOpenChange,
  title,
  description,
  className,
  footer,
  children,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description?: string;
  className?: string;
  footer: ReactNode;
  children: ReactNode;
}) => (
  <Dialog open={open} onOpenChange={onOpenChange}>
    <DialogContent className={cn("flex max-h-[calc(100dvh-2rem)] max-w-2xl flex-col gap-0 overflow-hidden p-0", className)}>
      <DialogHeader className="border-b px-6 py-4 pr-12">
        <DialogTitle>{title}</DialogTitle>
        {description ? <p className="text-sm text-muted-foreground">{description}</p> : null}
      </DialogHeader>
      <div data-slot="dialog-body" className="min-h-0 flex-1 space-y-4 overflow-y-auto overscroll-contain px-6 py-4">
        {children}
      </div>
      <div data-slot="dialog-footer" className="flex flex-col-reverse gap-2 border-t px-6 py-4 sm:flex-row sm:justify-end">
        {footer}
      </div>
    </DialogContent>
  </Dialog>
);

const FormField = ({
  label,
  htmlFor,
  required,
  hint,
  children,
}: {
  label: string;
  htmlFor: string;
  required?: boolean;
  hint?: string;
  children: ReactNode;
}) => (
  <div className="space-y-1">
    <Label htmlFor={htmlFor}>
      <span>{label}</span>
      {required ? <span className="text-destructive" aria-hidden="true">*</span> : null}
    </Label>
    {children}
    {hint ? <p className="text-xs text-muted-foreground">{hint}</p> : null}
  </div>
);

const JsonEditor = ({
  id,
  label,
  value,
  onChange,
  hint,
}: {
  id: string;
  label: string;
  value: string;
  onChange: (value: string) => void;
  hint?: string;
}) => {
  const t = useTranslate();
  const check = checkJsonObject(value);
  const statusId = `${id}-status`;
  return (
    <div className="space-y-1">
      <Label htmlFor={id}><span>{label}</span></Label>
      <Textarea
        id={id}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        spellCheck={false}
        aria-label={label}
        aria-invalid={check.error ? true : undefined}
        aria-describedby={statusId}
        className="h-[220px] min-h-32 resize-y overflow-y-auto font-mono text-xs leading-5"
      />
      <div id={statusId} className="flex flex-wrap items-center justify-between gap-2 text-xs">
        {check.error ? (
          <span role="alert" className="flex items-center gap-1 text-destructive">
            <CircleAlert className="size-3.5 shrink-0" />
            {check.error.kind === "object"
              ? t("assetGovernance.json_object_required")
              : check.error.line
                ? t("assetGovernance.json_invalid_line", { line: check.error.line })
                : t("assetGovernance.json_invalid")}
          </span>
        ) : (
          <span className="flex items-center gap-1 text-emerald-600">
            <CheckCircle2 className="size-3.5 shrink-0" />
            {t("assetGovernance.json_valid")}
          </span>
        )}
        {hint ? <span className="text-muted-foreground">{hint}</span> : null}
      </div>
    </div>
  );
};

const WorkspaceCopySelector = ({
  value,
  onChange,
  busy,
}: {
  value: string;
  onChange: (value: string) => void;
  busy: boolean;
}) => {
  const t = useTranslate();
  const { data: workspaceRecords = [] } = useGetList("tenants", { pagination: { page: 1, perPage: 200 } });
  return (
    <Card><CardContent className="grid gap-2 md:grid-cols-[1fr_auto]">
      <select
        className="w-full rounded border bg-background px-2 py-1 text-sm"
        aria-label={t("assetGovernance.target_workspace")}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      >
        <option value="">{t("assetGovernance.select_target_workspace")}</option>
        {workspaceRecords.map((workspace) => (
          <option key={workspace.id} value={workspace.id}>{workspace.name}</option>
        ))}
      </select>
      <Button variant="outline" disabled={!value || busy}>{t("assetGovernance.copy_mode_enabled")}</Button>
    </CardContent></Card>
  );
};

export const AssetGovernanceBoard = () => {
  const t = useTranslate();
  const notify = useNotify();
  const fail = (error: unknown, notifyFn: ReturnType<typeof useNotify>) => {
    notifyFn(error instanceof ApiError ? error.displayMessage : error instanceof Error ? error.message : t("assetGovernance.operation_failed"), { type: "error" });
  };
  const { data: identityData } = useGetIdentity();
  const identity = identityData as { role?: string } | undefined;
  const { data: userRecords = [] } = useGetList("users", { pagination: { page: 1, perPage: 200 } });
  const { data: teamRecords = [] } = useGetList("teams", { pagination: { page: 1, perPage: 200 } });
  const { data: chatRecords = [] } = useGetList("chats", { pagination: { page: 1, perPage: 200 } });
  const { data: searchAppRecords = [] } = useGetList("search-apps", { pagination: { page: 1, perPage: 200 } });
  const { data: agentRecords = [] } = useGetList("agents", { pagination: { page: 1, perPage: 200 } });
  const [tab, setTab] = useState("templates");
  const [loading, setLoading] = useState(true);
  const [templates, setTemplates] = useState<TemplateAsset[]>([]);
  const [policies, setPolicies] = useState<PromptPolicy[]>([]);
  const [datasets, setDatasets] = useState<LifecycleDataset[]>([]);
  const [health, setHealth] = useState<KnowledgeHealthSummary | null>(null);
  const [assetMap, setAssetMap] = useState<KnowledgeAssetMapItem[]>([]);
  const [evalSets, setEvalSets] = useState<EvalSet[]>([]);
  const [evalCases, setEvalCases] = useState<EvalCase[]>([]);
  const [selectedEvalSet, setSelectedEvalSet] = useState<string>("");
  const [confirmingCase, setConfirmingCase] = useState<EvalCase | null>(null);
  const [confirmForm, setConfirmForm] = useState({ expected_answer: "", expected_keywords: "", expected_citation_doc_ids: "" });
  const [templateForm, setTemplateForm] = useState(emptyTemplate);
  const [editingTemplate, setEditingTemplate] = useState<TemplateAsset | null>(null);
  const [dialogOpen, setDialogOpen] = useState(false);
  const [importText, setImportText] = useState("");
  const [copyTarget, setCopyTarget] = useState("");
  const { canAccess: canCopyAcrossWorkspaces } = useCanAccess({ resource: "tenant", action: "governance.manage" });
  const { canAccess: canInstantiateChat } = useCanAccess({ resource: "chat", action: "manage" });
  const { canAccess: canManageTemplate } = useCanAccess({ resource: "scenario-template", action: "manage" });
  const { canAccess: canManageEvalSet } = useCanAccess({ resource: "eval-set", action: "manage" });
  const { canAccess: canManagePromptPolicy } = useCanAccess({ resource: "prompt-policy", action: "manage" });
  const { canAccess: canManageKnowledgeLifecycle } = useCanAccess({ resource: "knowledge-lifecycle", action: "manage" });
  const { canAccess: canManageReleaseGovernance } = useCanAccess({ resource: "release-governance", action: "manage" });
  const canCopyTemplates = canCopyAcrossWorkspaces && canManageTemplate;
  const navigate = useNavigate();
  const [busy, setBusy] = useState(false);
  const [policyForm, setPolicyForm] = useState(defaultPolicyForm);
  const [lifecycleForm, setLifecycleForm] = useState<LifecycleDataset | null>(null);
  const [evalForm, setEvalForm] = useState(defaultEvalForm);
  const [assetSearch, setAssetSearch] = useState("");
  const [assetLifecycle, setAssetLifecycle] = useState("");
  const selectedAppTypes = parseAppTypes(templateForm.app_types);
  const templatePayloadCheck = checkJsonObject(templateForm.payload_json);
  const policyPayloadCheck = checkJsonObject(policyForm.payload);
  const templateKeyValid = editingTemplate || TEMPLATE_KEY_PATTERN.test(templateForm.key.trim().toLowerCase());
  const templateFormValid = templateForm.name.trim().length > 0
    && templateKeyValid
    && selectedAppTypes.length > 0
    && !templatePayloadCheck.error;
  const policyFormValid = (!policyForm.scope || policyForm.scope === "tenant" || policyForm.object_id.trim().length > 0)
    && !policyPayloadCheck.error;
  const evalCaseLines = evalForm.cases.split("\n").map((line) => line.trim()).filter(Boolean);
  const evalFormValid = evalForm.name.trim().length > 0
    && evalCaseLines.length > 0
    && evalCaseLines.every((line) => line.split("|")[0].trim().length > 0);
  const policyObjects: PolicyObject[] = policyForm.scope === "chat"
    ? (chatRecords as unknown as PolicyObject[])
    : policyForm.scope === "search"
      ? (searchAppRecords as unknown as PolicyObject[])
      : policyForm.scope === "agent"
        ? (agentRecords as unknown as Array<PolicyObject & { title?: string }>).map((item) => ({ ...item, name: item.title ?? "" }))
        : [];

  const governanceObjects: Array<{ id?: string; name?: string; title?: string }> = [
    ...(chatRecords as unknown as Array<{ id?: string; name?: string }>),
    ...(searchAppRecords as unknown as Array<{ id?: string; name?: string }>),
    ...(agentRecords as unknown as Array<{ id?: string; title?: string }>),
  ];
  const governanceObjectName = (objectId: string) => {
    if (objectId.startsWith("new:")) return objectId.slice(4);
    const object = governanceObjects.find((item) => item.id === objectId);
    return object?.name
      ?? object?.title
      ?? objectId;
  };
  const governanceUserName = (userId: string) =>
    (userRecords as unknown as Array<{ id?: string; username?: string }>).find((user) => user.id === userId)?.username ?? userId;

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [templatesRes, policiesRes, datasetsRes, evalSetsRes, healthRes, assetMapRes] = await Promise.all([
        unwrap(api.get<ApiEnvelope<PageEnvelope<TemplateAsset>>>("/scenario-template-assets?page=1&page_size=100")),
        unwrap(api.get<ApiEnvelope<PageEnvelope<PromptPolicy>>>("/prompt-policies?page=1&page_size=100")),
        unwrap(api.get<ApiEnvelope<LifecycleDataset[]>>("/knowledge-lifecycle")),
        unwrap(api.get<ApiEnvelope<PageEnvelope<EvalSet>>>("/eval-sets?page=1&page_size=100")),
        unwrap(api.get<ApiEnvelope<KnowledgeHealthSummary>>("/knowledge-lifecycle/health")),
        unwrap(api.get<ApiEnvelope<KnowledgeAssetMapItem[]>>("/knowledge-lifecycle/asset-map")),
      ]);
      setTemplates(templatesRes.items ?? []);
      setPolicies(policiesRes.items ?? []);
      setDatasets(datasetsRes ?? []);
      setEvalSets(evalSetsRes.items ?? []);
      setHealth(healthRes);
      // E159: list fields can arrive as null (older servers, unbound dataset);
      // the board reads `.length`/`.slice()` on them directly.
      setAssetMap(normalizeAssetMapItems(assetMapRes));
    } catch (error) {
      fail(error, notify);
    } finally {
      setLoading(false);
    }
  }, [notify]);

  useEffect(() => { void load(); }, [load]);

  const loadCases = useCallback(async (id: string) => {
    setSelectedEvalSet(id);
    if (!id) { setEvalCases([]); return; }
    try {
      const data = await unwrap(api.get<ApiEnvelope<{ cases: EvalCase[] }>>(`/eval-sets/${id}`));
      setEvalCases(data.cases ?? []);
    } catch (error) { fail(error, notify); }
  }, [notify]);

  const saveTemplate = async () => {
    if (!canManageTemplate) return;
    if (!templateFormValid || templatePayloadCheck.error) {
      notify(t("assetGovernance.template_form_incomplete"), { type: "warning" });
      return;
    }
    setBusy(true);
    try {
      const payload = {
        key: templateForm.key.trim(),
        name: templateForm.name.trim(),
        description: templateForm.description,
        app_types: parseAppTypes(templateForm.app_types),
        status: templateForm.status,
        payload: templatePayloadCheck.parsed ?? {},
        change_note: t("assetGovernance.change_note_ui"),
      };
      if (editingTemplate) {
        await api.put(`/scenario-template-assets/${editingTemplate.id}`, payload);
      } else {
        await api.post("/scenario-template-assets", payload);
      }
      setDialogOpen(false); setEditingTemplate(null); setTemplateForm({ ...emptyTemplate });
      notify(t("assetGovernance.template_save_success"), { type: "success" }); await load();
    } catch (error) { fail(error, notify); } finally { setBusy(false); }
  };

  const run = async (action: () => Promise<unknown>, message: string) => {
    setBusy(true);
    try { await action(); notify(message, { type: "success" }); await load(); }
    catch (error) { fail(error, notify); } finally { setBusy(false); }
  };

  const exportTemplate = async (item: TemplateAsset) => {
    try {
      const data = await unwrap(api.get<ApiEnvelope<unknown>>(`/scenario-template-assets/${item.id}/export`));
      const blob = new Blob([JSON.stringify(data, null, 2)], { type: "application/json" });
      const link = document.createElement("a");
      link.href = URL.createObjectURL(blob);
      link.download = `${item.key}.json`;
      link.click(); URL.revokeObjectURL(link.href);
    } catch (error) { fail(error, notify); }
  };

  const savePolicy = async () => {
    if (!canManagePromptPolicy) return;
    if (!policyFormValid || policyPayloadCheck.error) {
      notify(t("assetGovernance.policy_form_incomplete"), { type: "warning" });
      return;
    }
    setBusy(true);
    try {
      await api.post("/prompt-policies", {
        ...policyForm,
        preset_id: policyForm.preset_id.trim(),
        profile_id: policyForm.profile_id.trim(),
        payload: policyPayloadCheck.parsed ?? {},
      });
      setPolicyForm({ ...defaultPolicyForm });
      notify(t("assetGovernance.policy_created"), { type: "success" });
      await load();
    } catch (error) { fail(error, notify); } finally { setBusy(false); }
  };

  const saveLifecycle = () => {
    if (!canManageKnowledgeLifecycle || !lifecycleForm) return;
    void run(async () => {
      await api.put(`/datasets/${lifecycleForm.id}/lifecycle`, {
        owner_id: lifecycleForm.owner_id, owner_team_id: lifecycleForm.owner_team_id,
        source_type: lifecycleForm.source_type || "manual",
        business_domain: lifecycleForm.business_domain,
        sensitivity: lifecycleForm.sensitivity || "internal",
        expires_at: lifecycleForm.expires_at || null,
        review_status: lifecycleForm.review_status || "none",
        quality_score: lifecycleForm.quality_score,
      });
      setLifecycleForm(null);
    }, t("assetGovernance.lifecycle_updated"));
  };

  const confirmEvalCase = async () => {
    if (!canManageEvalSet) return;
    if (!confirmingCase) return;
    if (!confirmForm.expected_answer.trim() && !confirmForm.expected_keywords.trim() && !confirmForm.expected_citation_doc_ids.trim()) {
      notify(t("assetGovernance.eval_confirm_required"), { type: "warning" });
      return;
    }
    setBusy(true);
    try {
      await api.post(`/eval-cases/${confirmingCase.id}/confirm`, confirmForm);
      notify(t("assetGovernance.eval_confirm_success"), { type: "success" });
      setConfirmingCase(null);
      setConfirmForm({ expected_answer: "", expected_keywords: "", expected_citation_doc_ids: "" });
      if (selectedEvalSet) await loadCases(selectedEvalSet);
    } catch (error) { fail(error, notify); } finally { setBusy(false); }
  };

  const createEvalSet = async () => {
    if (!canManageEvalSet) return;
    if (!evalFormValid) {
      notify(t("assetGovernance.eval_form_invalid"), { type: "warning" });
      return;
    }
    const cases = evalCaseLines.map((line) => {
      const [question, expected = "", keywords = ""] = line.split("|");
      return { question: question.trim(), expected_answer: expected.trim(), expected_keywords: keywords.trim() };
    });
    setBusy(true);
    try {
      await api.post("/eval-sets", { name: evalForm.name.trim(), app_type: evalForm.app_type, cases });
      setEvalForm({ ...defaultEvalForm });
      notify(t("assetGovernance.eval_set_created"), { type: "success" });
      await load();
    } catch (error) { fail(error, notify); } finally { setBusy(false); }
  };

  const openLifecycle = (item: LifecycleDataset) => {
    setLifecycleForm({
      ...item,
      source_type: item.source_type || "manual",
      sensitivity: item.sensitivity || "internal",
      review_status: item.review_status || "none",
    });
  };

  const createTemplateReleaseCandidate = (item: TemplateAsset) => {
    if (!canManageReleaseGovernance) return;
    void run(async () => {
      await api.post(`/scenario-template-assets/${item.id}/release-candidate`, {});
    }, t("release_governance.candidate_from_template_created"));
  };

  const openChatWizard = (item: TemplateAsset) => {
    navigate(`/scenario-templates?template_id=${encodeURIComponent(item.id)}`);
  };

  return (
    <div className="space-y-4">
      <header className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
        <div>
          <h1 className="text-xl font-semibold">{t("assetGovernance.page_title")}</h1>
          <p className="text-sm text-muted-foreground">{t("assetGovernance.page_subtitle")}</p>
        </div>
        <Button variant="outline" onClick={() => void load()} disabled={loading} aria-label={t("assetGovernance.refresh_aria")}><RefreshCw className="size-4" /> {t("assetGovernance.refresh")}</Button>
      </header>

      <Tabs value={tab} onValueChange={setTab}>
        <TabsList className="h-auto flex-wrap">
          <TabsTrigger value="templates">{t("assetGovernance.tab_templates")}</TabsTrigger>
          <TabsTrigger value="prompts">{t("assetGovernance.tab_prompts")}</TabsTrigger>
          <TabsTrigger value="knowledge">{t("assetGovernance.tab_knowledge")}</TabsTrigger>
          <TabsTrigger value="asset-map">{t("assetGovernance.asset_map_title")}</TabsTrigger>
          <TabsTrigger value="knowledge-health">{t("assetGovernance.knowledge_health_title")}</TabsTrigger>
          <TabsTrigger value="changes">{t("assetGovernance.change_title")}</TabsTrigger>
          <TabsTrigger value="quality">{t("assetGovernance.quality_layers_title")}</TabsTrigger>
          <TabsTrigger value="evals">{t("assetGovernance.tab_evals")}</TabsTrigger>
        </TabsList>

        <TabsContent value="templates" className="space-y-4">
          {canManageTemplate || canManageEvalSet ? (
            <div className="flex flex-wrap gap-2">
              {canManageTemplate ? <Button onClick={() => { setEditingTemplate(null); setTemplateForm({ ...emptyTemplate }); setDialogOpen(true); }}><Plus className="size-4" /> {t("assetGovernance.create_template")}</Button> : null}
              {canManageEvalSet ? <Button variant="outline" onClick={() => void run(async () => {
                const result = await unwrap(api.post<ApiEnvelope<{ created: number }>>("/eval-sets/generate-from-templates"));
                if (!result.created) throw new Error(t("assetGovernance.eval_sets_all_generated"));
              }, t("assetGovernance.eval_sets_generated"))} disabled={busy}><Sparkles className="size-4" /> {t("assetGovernance.auto_fill_eval_sets")}</Button> : null}
              {canManageTemplate ? <Button variant="outline" onClick={() => { const input = document.createElement("input"); input.type = "file"; input.accept = ".json"; input.onchange = async () => { const file = input.files?.[0]; if (!file) return; setImportText(await file.text()); await run(async () => { await api.post("/scenario-template-assets/import", JSON.parse(importText || await file.text())); }, t("assetGovernance.import_success")); }; input.click(); }}><Upload className="size-4" /> {t("assetGovernance.import")}</Button> : null}
            </div>
          ) : null}
          {canCopyTemplates ? (
            <WorkspaceCopySelector value={copyTarget} onChange={setCopyTarget} busy={busy} />
          ) : null}
          {loading ? <Skeleton className="h-40" /> : templates.map((item) => (
            <Card key={item.id}><CardContent className="flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
              <div>
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium">{item.name}</span><span className="rounded bg-muted px-1.5 text-xs">{item.key}</span>
                  <span className="rounded bg-muted px-1.5 text-xs">v{item.latest_version}</span>
                  <span className="rounded bg-muted px-1.5 text-xs">{item.status === "draft" || item.status === "published" ? t(`assetGovernance.status_${item.status}`) : item.status}</span>
                </div>
                <p className="mt-1 text-sm text-muted-foreground">{item.description || t("assetGovernance.no_description")}</p>
                <p className="mt-1 text-xs text-muted-foreground">{appTypes(item.app_types)}</p>
              </div>
              <div className="flex flex-wrap gap-2">
                <Button size="sm" variant="outline" onClick={() => void exportTemplate(item)}><Download className="size-4" /> {t("assetGovernance.export")}</Button>
                {canManageTemplate ? <Button size="sm" variant="outline" onClick={() => { setEditingTemplate(item); setTemplateForm({ ...emptyTemplate, key: item.key || "", name: item.name, description: item.description, app_types: item.app_types || "chat", status: item.status, payload_json: formatPayload(item.payload_json) }); setDialogOpen(true); }}>{t("assetGovernance.new_version")}</Button> : null}
                {canCopyTemplates ? <Button size="sm" variant="outline" onClick={() => void run(() => api.post(`/scenario-template-assets/${item.id}/copy`, { target_tenant_id: copyTarget }), t("assetGovernance.copied"))} disabled={!copyTarget}><Copy className="size-4" /> {t("assetGovernance.copy")}</Button> : null}
                {canManageEvalSet ? <Button size="sm" variant="outline" onClick={() => void run(() => api.post(`/scenario-template-assets/${item.id}/eval-set`, { name: t("assetGovernance.eval_set_default_name", { name: item.name }) }), t("assetGovernance.eval_set_generated"))}>{t("assetGovernance.generate_eval")}</Button> : null}
                {canInstantiateChat && item.status === "published" && parseAppTypes(item.app_types).includes("chat") ? (
                  <Button size="sm" variant="outline" disabled={busy} onClick={() => openChatWizard(item)}>
                    <Sparkles className="size-4" /> {t("release_governance.create_chat_from_template")}
                  </Button>
                ) : null}
                {canManageReleaseGovernance ? <Button size="sm" variant="outline" onClick={() => void createTemplateReleaseCandidate(item)} disabled={busy}><ShieldCheck className="size-4" /> {t("release_governance.create_candidate_from_template")}</Button> : null}
                {canManageTemplate ? <Button size="sm" variant="ghost" onClick={() => void run(() => api.delete(`/scenario-template-assets/${item.id}`), t("assetGovernance.archived"))}><Archive className="size-4" /> {t("assetGovernance.archive")}</Button> : null}
              </div>
            </CardContent></Card>
          ))}
        </TabsContent>

        <TabsContent value="knowledge-health" className="space-y-4">
          <div>
            <h2 className="text-lg font-semibold">{t("assetGovernance.knowledge_health_title")}</h2>
            <p className="text-sm text-muted-foreground">{t("assetGovernance.knowledge_health_subtitle")}</p>
          </div>
          {loading ? <Skeleton className="h-40" /> : <KnowledgeHealthCards summary={health} />}
        </TabsContent>

        <TabsContent value="prompts" className={cn("grid gap-4", canManagePromptPolicy && "lg:grid-cols-[360px_1fr]")}>
          {canManagePromptPolicy ? (<Card><CardHeader><CardTitle className="text-sm">{t("assetGovernance.new_default_policy")}</CardTitle></CardHeader><CardContent className="space-y-3">
            <FormField label={t("assetGovernance.scope")} htmlFor="policy-scope" required>
              <select id="policy-scope" aria-label={t("assetGovernance.scope")} className={selectClassName} value={policyForm.scope} onChange={(event) => setPolicyForm({ ...policyForm, scope: event.target.value, object_id: "" })}>
                <option value="tenant">{t("assetGovernance.scope_tenant_default")}</option>
                <option value="chat">{t("assetGovernance.app_type_chat")}</option>
                <option value="search">{t("assetGovernance.app_type_search")}</option>
                <option value="agent">{t("assetGovernance.app_type_agent")}</option>
              </select>
            </FormField>
            {policyForm.scope === "tenant" ? (
              <div className="space-y-1"><p className="text-sm font-medium">{t("assetGovernance.target_object")}</p><p className="text-xs text-muted-foreground">{t("assetGovernance.scope_tenant_hint")}</p></div>
            ) : (
              <FormField
                label={t("assetGovernance.target_object")}
                htmlFor="policy-object"
                required
                hint={policyObjects.length === 0 ? t("assetGovernance.no_objects_hint") : undefined}
              >
                <select id="policy-object" aria-label={t("assetGovernance.target_object")} className={selectClassName} value={policyForm.object_id} onChange={(event) => setPolicyForm({ ...policyForm, object_id: event.target.value })}>
                  <option value="">{t("assetGovernance.select_object", { type: policyForm.scope === "chat" ? t("assetGovernance.object_chat") : policyForm.scope === "search" ? t("assetGovernance.object_search") : t("assetGovernance.object_agent") })}</option>
                  {policyObjects.map((object) => (
                    <option key={object.id} value={object.id}>{object.name}</option>
                  ))}
                </select>
              </FormField>
            )}
            <FormField label={t("assetGovernance.prompt_preset")} htmlFor="policy-preset" hint={t("assetGovernance.prompt_preset_hint")}>
              <select id="policy-preset" aria-label={t("assetGovernance.prompt_preset")} className={selectClassName} value={policyForm.preset_id} onChange={(event) => setPolicyForm({ ...policyForm, preset_id: event.target.value })}>
                <option value="">{t("assetGovernance.no_preset")}</option>
                {PROMPT_PRESETS.map((preset) => (<option key={preset.id} value={preset.id}>{preset.label}</option>))}
              </select>
            </FormField>
            <FormField label={t("assetGovernance.parameter_profile")} htmlFor="policy-profile">
              <select id="policy-profile" aria-label={t("assetGovernance.parameter_profile")} className={selectClassName} value={policyForm.profile_id} onChange={(event) => setPolicyForm({ ...policyForm, profile_id: event.target.value })}>
                <option value="">{t("assetGovernance.no_profile")}</option>
                {PARAMETER_PROFILES.map((profile) => (<option key={profile.id} value={profile.id}>{profile.label}</option>))}
              </select>
            </FormField>
            <JsonEditor
              id="policy-payload"
              label={t("assetGovernance.policy_payload_label")}
              hint={t("assetGovernance.policy_payload_hint")}
              value={policyForm.payload}
              onChange={(value) => setPolicyForm({ ...policyForm, payload: value })}
            />
            {!policyFormValid ? <p className="text-xs text-muted-foreground">{t("assetGovernance.policy_form_incomplete")}</p> : null}
            <Button className="w-full" onClick={() => void savePolicy()} disabled={busy || !policyFormValid}>{t("assetGovernance.save_new_version")}</Button>
          </CardContent></Card>) : null}
          <div className="space-y-3">
            {policies.map((item) => (
              <Card key={item.id}><CardContent className="flex items-center justify-between gap-3">
                <div><div className="flex items-center gap-2"><span className="font-medium">{item.scope}</span><span className="rounded bg-muted px-1.5 text-xs">v{item.version}</span>{item.active ? <span className="rounded bg-primary/10 px-1.5 text-xs text-primary">active</span> : null}</div><p className="text-xs text-muted-foreground">{item.object_id ? governanceObjectName(item.object_id) : t("assetGovernance.global_default")}</p></div>
                {canManagePromptPolicy ? <div className="flex gap-2"><Button size="sm" variant="outline" disabled={item.active || busy} onClick={() => void run(() => api.post(`/prompt-policies/${item.id}/rollback`), t("assetGovernance.rolled_back"))}><RotateCcw className="size-4" /> {t("assetGovernance.rollback")}</Button><Button size="sm" variant="ghost" disabled={item.active || busy} onClick={() => void run(() => api.delete(`/prompt-policies/${item.id}`), t("assetGovernance.deleted"))}>{t("assetGovernance.delete")}</Button></div> : null}
              </CardContent></Card>
            ))}
          </div>
        </TabsContent>

        <TabsContent value="knowledge" className="space-y-3">
          {datasets.map((item) => (
            <Card key={item.id}><CardContent className="flex flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
              <div><div className="font-medium">{item.name}</div><div className="text-xs text-muted-foreground">{item.owner_id ? governanceUserName(item.owner_id) : t("assetGovernance.no_owner")} · {item.source_type || t("assetGovernance.no_source")} · {item.sensitivity || t("assetGovernance.no_sensitivity")}</div></div>
              <div className="flex items-center gap-2"><span className={`rounded px-2 py-1 text-xs ${item.lifecycle_status === "expired" ? "bg-destructive/10 text-destructive" : item.lifecycle_status === "due" ? "bg-amber-500/10 text-amber-600" : "bg-muted"}`}>{item.lifecycle_status}</span>{canManageKnowledgeLifecycle ? <Button size="sm" variant="outline" onClick={() => openLifecycle(item)}>{t("assetGovernance.edit")}</Button> : null}</div>
            </CardContent></Card>
          ))}
        </TabsContent>

        <TabsContent value="asset-map" className="space-y-3">
          <div className="grid gap-2 sm:grid-cols-[1fr_180px]">
            <Input
              value={assetSearch}
              onChange={(event) => setAssetSearch(event.target.value)}
              placeholder={t("assetGovernance.asset_map_search")}
              aria-label={t("assetGovernance.asset_map_search")}
            />
            <select
              className="h-9 rounded border bg-background px-2 text-sm"
              value={assetLifecycle}
              onChange={(event) => setAssetLifecycle(event.target.value)}
              aria-label={t("assetGovernance.asset_map_lifecycle_filter")}
            >
              <option value="">{t("assetGovernance.asset_map_all_lifecycle")}</option>
              <option value="none">{t("assetGovernance.lifecycle_none")}</option>
              <option value="current">{t("assetGovernance.lifecycle_current")}</option>
              <option value="due">{t("assetGovernance.lifecycle_due")}</option>
              <option value="expired">{t("assetGovernance.lifecycle_expired")}</option>
            </select>
          </div>
          {assetMap
            .filter((item) => item.name.toLowerCase().includes(assetSearch.toLowerCase()) ||
              item.business_domain.toLowerCase().includes(assetSearch.toLowerCase()))
            .filter((item) => !assetLifecycle || item.lifecycle_status === assetLifecycle)
            .map((item) => (
            <Card key={item.id}>
              <CardHeader className="pb-2">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <CardTitle className="text-base">{item.name}</CardTitle>
                  <span className={`rounded px-2 py-1 text-xs ${item.lifecycle_status === "expired" ? "bg-destructive/10 text-destructive" : item.lifecycle_status === "due" ? "bg-amber-500/10 text-amber-600" : "bg-muted"}`}>
                    {item.lifecycle_status}
                  </span>
                </div>
              </CardHeader>
              <CardContent className="space-y-3">
                <div className="flex flex-wrap gap-2 text-xs text-muted-foreground">
                  <span>{item.business_domain || t("assetGovernance.asset_map_unset")}</span>
                  <span>{item.owner_id ? governanceUserName(item.owner_id) : t("assetGovernance.asset_map_unset")}</span>
                  <span>{item.sensitivity || t("assetGovernance.asset_map_unset")}</span>
                  <span>{t("assetGovernance.asset_map_assistants")}: {item.assistant_ids.length}</span>
                  <span>{t("assetGovernance.asset_map_chunk_evidence")}: {item.chunk_evidence.length}</span>
                  <span>{t("assetGovernance.asset_map_tasks")}: {item.knowledge_tasks.length}</span>
                </div>
                {item.chunk_evidence.length > 0 ? (
                  <div className="space-y-1" aria-label={t("assetGovernance.asset_map_chunk_evidence")}>
                    {item.chunk_evidence.slice(0, 5).map((evidence) => (
                      <div key={`${evidence.answer_snapshot_id}-${evidence.citation_id}`} className="rounded border bg-muted/40 px-2 py-1 text-xs">
                        <div className="font-medium">{evidence.chunk_id || evidence.citation_id}</div>
                        <div className="text-muted-foreground">{evidence.document_version || "-"} · {evidence.citation_locator || "-"} · {evidence.citation_hash}</div>
                      </div>
                    ))}
                  </div>
                ) : null}
                <div className="flex flex-wrap gap-2">
                  {item.trace_runs.slice(0, 3).map((trace) => (
                    <Button key={trace.trace_id} size="sm" variant="outline" asChild>
                      <a href="/#/knowledge-ops">{trace.trace_id}</a>
                    </Button>
                  ))}
                  {item.knowledge_tasks.slice(0, 3).map((task) => (
                    <Button key={task.id} size="sm" variant="ghost" asChild>
                      <a href="/#/knowledge-ops">{task.title}</a>
                    </Button>
                  ))}
                </div>
              </CardContent>
            </Card>
          ))}
          {assetMap.length === 0 ? <p className="text-sm text-muted-foreground">{t("assetGovernance.asset_map_empty")}</p> : null}
        </TabsContent>

        <TabsContent value="changes"><KnowledgeChangeWorkbench /></TabsContent>

        <TabsContent value="quality">
          <KnowledgeQualityPanel datasets={datasets} onOpenEvalCases={() => setTab("evals")} />
        </TabsContent>

        <TabsContent value="evals" className={cn("grid gap-4", canManageEvalSet && "lg:grid-cols-[360px_1fr]")}>
          {canManageEvalSet ? (<Card><CardHeader><CardTitle className="text-sm">{t("assetGovernance.create_eval_set")}</CardTitle></CardHeader><CardContent className="space-y-3">
            <FormField label={t("assetGovernance.eval_name_label")} htmlFor="eval-name" required>
              <Input id="eval-name" placeholder={t("assetGovernance.eval_name_placeholder")} value={evalForm.name} onChange={(event) => setEvalForm({ ...evalForm, name: event.target.value })} />
            </FormField>
            <FormField label={t("assetGovernance.eval_app_type_label")} htmlFor="eval-app-type" required>
              <select id="eval-app-type" aria-label={t("assetGovernance.eval_app_type_label")} className={selectClassName} value={evalForm.app_type} onChange={(event) => setEvalForm({ ...evalForm, app_type: event.target.value })}>
                {APP_TYPE_OPTIONS.map((option) => (
                  <option key={option.value} value={option.value}>{t(option.labelKey)}</option>
                ))}
              </select>
            </FormField>
            <FormField label={t("assetGovernance.eval_cases_label")} htmlFor="eval-cases" required hint={t("assetGovernance.eval_cases_hint")}>
              <Textarea id="eval-cases" rows={6} className="font-mono text-xs" value={evalForm.cases} onChange={(event) => setEvalForm({ ...evalForm, cases: event.target.value })} />
            </FormField>
            {!evalFormValid ? <p className="text-xs text-muted-foreground">{t("assetGovernance.eval_form_invalid")}</p> : null}
            <Button className="w-full" onClick={() => void createEvalSet()} disabled={busy || !evalFormValid}>{t("assetGovernance.create")}</Button>
          </CardContent></Card>) : null}
          <div className="space-y-3">
            {evalSets.map((item) => (<Card key={item.id}><CardContent className="flex items-center justify-between"><div><div className="font-medium">{item.name}</div><div className="text-xs text-muted-foreground">{item.app_type} · {item.item_count} {t("assetGovernance.eval_items_suffix")} · {item.status}</div></div><Button size="sm" variant="outline" onClick={() => void loadCases(item.id)}>{t("assetGovernance.view")}</Button></CardContent></Card>))}
            {selectedEvalSet ? <Card><CardHeader><CardTitle className="text-sm">{t("assetGovernance.eval_cases")}</CardTitle></CardHeader><CardContent className="space-y-2">{evalCases.map((item) => (<div key={item.id} className="rounded border p-2">
              <div className="flex items-start justify-between gap-2">
                <div className="text-sm">{item.question}</div>
                {item.status === "draft" && canManageEvalSet ? (
                  <Button size="sm" variant="outline" onClick={() => { setConfirmingCase(item); setConfirmForm({ expected_answer: item.expected_answer || "", expected_keywords: "", expected_citation_doc_ids: "" }); }}>
                    {t("assetGovernance.eval_confirm_action")}
                  </Button>
                ) : null}
              </div>
              <div className="text-xs text-muted-foreground">
                {item.source} · {item.binding_status || "unbound"} · {item.expected_answer || t("assetGovernance.no_expected_answer")}
              </div>
              {item.redaction_summary_json ? (
                <div className="text-xs text-muted-foreground">{t("assetGovernance.eval_redaction_summary")}: {item.redaction_summary_json}</div>
              ) : null}
              {item.confirmed_at ? (
                <div className="text-xs text-muted-foreground">{t("assetGovernance.eval_confirmed_at")}: {item.confirmed_at}</div>
              ) : null}
            </div>))}</CardContent></Card> : null}
          </div>
        </TabsContent>
      </Tabs>

      <ScrollableDialog
        open={!!confirmingCase}
        onOpenChange={(open) => !open && setConfirmingCase(null)}
        title={t("assetGovernance.eval_confirm_title")}
        description={confirmingCase?.question}
        footer={(
          <>
            <Button variant="outline" onClick={() => setConfirmingCase(null)}>{t("ra.action.cancel")}</Button>
            <Button onClick={() => void confirmEvalCase()} disabled={busy}>{t("assetGovernance.eval_confirm_submit")}</Button>
          </>
        )}
      >
        <p className="text-xs text-muted-foreground">{t("assetGovernance.eval_confirm_hint")}</p>
        <div className="grid gap-3">
          <FormField label={t("assetGovernance.eval_expected_answer")} htmlFor="eval-confirm-answer">
            <Textarea id="eval-confirm-answer" rows={3} value={confirmForm.expected_answer} onChange={(event) => setConfirmForm({ ...confirmForm, expected_answer: event.target.value })} />
          </FormField>
          <FormField label={t("assetGovernance.eval_expected_keywords")} htmlFor="eval-confirm-keywords">
            <Input id="eval-confirm-keywords" value={confirmForm.expected_keywords} onChange={(event) => setConfirmForm({ ...confirmForm, expected_keywords: event.target.value })} />
          </FormField>
          <FormField label={t("assetGovernance.eval_expected_citations")} htmlFor="eval-confirm-citations">
            <Input id="eval-confirm-citations" value={confirmForm.expected_citation_doc_ids} onChange={(event) => setConfirmForm({ ...confirmForm, expected_citation_doc_ids: event.target.value })} />
          </FormField>
        </div>
      </ScrollableDialog>

      <ScrollableDialog
        open={dialogOpen}
        onOpenChange={(open) => { setDialogOpen(open); if (!open) setEditingTemplate(null); }}
        title={editingTemplate ? t("assetGovernance.save_template_version") : t("assetGovernance.new_template")}
        description={editingTemplate ? editingTemplate.name : t("assetGovernance.template_dialog_hint")}
        footer={(
          <>
            <Button variant="outline" onClick={() => { setDialogOpen(false); setEditingTemplate(null); }}>{t("ra.action.cancel")}</Button>
            <Button onClick={() => void saveTemplate()} disabled={busy || !templateFormValid}>
              {busy ? <Loader2 className="size-4 animate-spin" /> : <ShieldCheck className="size-4" />} {t("assetGovernance.save")}
            </Button>
          </>
        )}
      >
        <div className="grid gap-3">
          {!editingTemplate ? (
            <FormField
              label={t("assetGovernance.template_key_label")}
              htmlFor="template-key"
              required
              hint={templateForm.key.trim() && templateKeyValid ? t("assetGovernance.template_key_hint") : undefined}
            >
              <Input id="template-key" placeholder={t("assetGovernance.template_key_placeholder")} value={templateForm.key} onChange={(event) => setTemplateForm({ ...templateForm, key: event.target.value })} aria-invalid={templateForm.key.trim() && !templateKeyValid ? true : undefined} />
              {templateForm.key.trim() && !templateKeyValid ? <p role="alert" className="text-xs text-destructive">{t("assetGovernance.template_key_invalid")}</p> : null}
            </FormField>
          ) : null}
          <FormField label={t("assetGovernance.template_name_label")} htmlFor="template-name" required>
            <Input id="template-name" placeholder={t("assetGovernance.template_name_placeholder")} value={templateForm.name} onChange={(event) => setTemplateForm({ ...templateForm, name: event.target.value })} />
          </FormField>
          <div className="space-y-1">
            <Label id="template-app-types-label">
              <span>{t("assetGovernance.template_app_types_label")}</span>
              <span className="text-destructive" aria-hidden="true">*</span>
            </Label>
            <div role="group" aria-labelledby="template-app-types-label" className="grid gap-2 sm:grid-cols-3">
              {APP_TYPE_OPTIONS.map((option) => {
                const id = `template-app-type-${option.value}`;
                const checked = selectedAppTypes.includes(option.value);
                return (
                  <Label key={option.value} htmlFor={id} className={cn("flex cursor-pointer items-center gap-2 rounded-md border px-3 py-2 text-sm font-normal transition-colors", checked ? "border-primary bg-primary/5" : "hover:bg-muted/50")}>
                    <Checkbox
                      id={id}
                      aria-label={t(option.labelKey)}
                      checked={checked}
                      onCheckedChange={() => {
                        const next = checked ? selectedAppTypes.filter((value) => value !== option.value) : [...selectedAppTypes, option.value];
                        const ordered = APP_TYPE_OPTIONS.map((item) => item.value).filter((value) => next.includes(value));
                        setTemplateForm({ ...templateForm, app_types: ordered.join(",") });
                      }}
                    />
                    <span>{t(option.labelKey)}</span>
                  </Label>
                );
              })}
            </div>
            <p className="text-xs text-muted-foreground">{t("assetGovernance.template_app_types_hint")}</p>
            {selectedAppTypes.length === 0 ? <p role="alert" className="text-xs text-destructive">{t("assetGovernance.template_app_types_required")}</p> : null}
          </div>
          <FormField label={t("assetGovernance.template_desc_label")} htmlFor="template-description">
            <Input id="template-description" placeholder={t("assetGovernance.template_desc_placeholder")} value={templateForm.description} onChange={(event) => setTemplateForm({ ...templateForm, description: event.target.value })} />
          </FormField>
          <FormField label={t("assetGovernance.template_status_label")} htmlFor="template-status" hint={t("assetGovernance.template_status_hint")}>
            <select id="template-status" aria-label={t("assetGovernance.template_status_label")} className={selectClassName} value={templateForm.status} onChange={(event) => setTemplateForm({ ...templateForm, status: event.target.value })}>
              <option value="draft">{t("assetGovernance.status_draft")}</option>
              <option value="published">{t("assetGovernance.status_published")}</option>
            </select>
          </FormField>
          <JsonEditor
            id="template-payload"
            label={t("assetGovernance.template_payload_label")}
            hint={t("assetGovernance.template_payload_hint")}
            value={templateForm.payload_json}
            onChange={(value) => setTemplateForm({ ...templateForm, payload_json: value })}
          />
          {!templateFormValid ? <p className="text-xs text-muted-foreground">{t("assetGovernance.template_form_incomplete")}</p> : null}
        </div>
      </ScrollableDialog>

      <ScrollableDialog
        open={!!lifecycleForm}
        onOpenChange={(open) => !open && setLifecycleForm(null)}
        title={t("assetGovernance.knowledge_lifecycle")}
        description={lifecycleForm?.name}
        footer={(
          <>
            <Button variant="outline" onClick={() => setLifecycleForm(null)}>{t("ra.action.cancel")}</Button>
            <Button onClick={() => void saveLifecycle()} disabled={busy}>{t("assetGovernance.save")}</Button>
          </>
        )}
      >
        {lifecycleForm ? <div className="grid gap-3 sm:grid-cols-2">
          <FormField label={t("assetGovernance.owner")} htmlFor="lifecycle-owner">
            <select
              id="lifecycle-owner"
              className={selectClassName}
              aria-label={t("assetGovernance.owner")}
              value={lifecycleForm.owner_id}
              onChange={(event) => setLifecycleForm({ ...lifecycleForm, owner_id: event.target.value })}
            >
              <option value="">{t("assetGovernance.select_owner")}</option>
              {[...userRecords].filter((user, index, records) => records.findIndex((candidate) => candidate.id === user.id) === index).map((user) => (
                <option key={user.id} value={user.id}>{user.username}</option>
              ))}
              {lifecycleForm.owner_id && !userRecords.some((user) => user.id === lifecycleForm.owner_id) ? (
                <option value={lifecycleForm.owner_id}>{lifecycleForm.owner_id}{t("assetGovernance.current_value_suffix")}</option>
              ) : null}
            </select>
          </FormField>
          <FormField label={t("assetGovernance.owner_team")} htmlFor="lifecycle-owner-team">
            <select
              id="lifecycle-owner-team"
              className={selectClassName}
              aria-label={t("assetGovernance.owner_team")}
              value={lifecycleForm.owner_team_id}
              onChange={(event) => setLifecycleForm({ ...lifecycleForm, owner_team_id: event.target.value })}
            >
              <option value="">{t("assetGovernance.select_owner_team")}</option>
              {teamRecords.map((team) => (
                <option key={team.id} value={team.id}>{team.name}</option>
              ))}
              {lifecycleForm.owner_team_id && !teamRecords.some((team) => team.id === lifecycleForm.owner_team_id) ? (
                <option value={lifecycleForm.owner_team_id}>{lifecycleForm.owner_team_id}{t("assetGovernance.current_value_suffix")}</option>
              ) : null}
            </select>
          </FormField>
          <FormField label={t("assetGovernance.source_type_label")} htmlFor="lifecycle-source-type" hint={t("assetGovernance.source_type_hint")}>
            <Input id="lifecycle-source-type" list="lifecycle-source-type-options" placeholder={t("assetGovernance.source_type_placeholder")} value={lifecycleForm.source_type} onChange={(event) => setLifecycleForm({ ...lifecycleForm, source_type: event.target.value })} />
            <datalist id="lifecycle-source-type-options">
              <option value="manual" />
              <option value="import" />
              <option value="connector" />
              <option value="sync" />
            </datalist>
          </FormField>
          <FormField label={t("assetGovernance.business_domain_label")} htmlFor="lifecycle-business-domain">
            <Input id="lifecycle-business-domain" placeholder={t("assetGovernance.business_domain_placeholder")} value={lifecycleForm.business_domain} onChange={(event) => setLifecycleForm({ ...lifecycleForm, business_domain: event.target.value })} />
          </FormField>
          <FormField label={t("assetGovernance.sensitivity_label")} htmlFor="lifecycle-sensitivity">
            <select
              id="lifecycle-sensitivity"
              className={selectClassName}
              aria-label={t("assetGovernance.sensitivity_label")}
              value={lifecycleForm.sensitivity}
              onChange={(event) => setLifecycleForm({ ...lifecycleForm, sensitivity: event.target.value })}
            >
              {SENSITIVITY_OPTIONS.map((option) => (
                <option key={option.value} value={option.value}>{t(option.labelKey)}</option>
              ))}
              {lifecycleForm.sensitivity && !SENSITIVITY_OPTIONS.some((option) => option.value === lifecycleForm.sensitivity) ? (
                <option value={lifecycleForm.sensitivity}>{lifecycleForm.sensitivity}{t("assetGovernance.current_value_suffix")}</option>
              ) : null}
            </select>
          </FormField>
          <FormField label={t("assetGovernance.expires_at_label")} htmlFor="lifecycle-expires-at">
            <Input id="lifecycle-expires-at" type="date" value={dateValue(lifecycleForm.expires_at)} onChange={(event) => setLifecycleForm({ ...lifecycleForm, expires_at: event.target.value ? new Date(event.target.value).toISOString() : undefined })} />
          </FormField>
          <FormField label={t("assetGovernance.review_status_label")} htmlFor="lifecycle-review-status" hint={t("assetGovernance.review_status_hint")}>
            <select
              id="lifecycle-review-status"
              className={selectClassName}
              aria-label={t("assetGovernance.review_status_label")}
              value={lifecycleForm.review_status}
              onChange={(event) => setLifecycleForm({ ...lifecycleForm, review_status: event.target.value })}
            >
              <option value="none">{t("assetGovernance.lifecycle_none")}</option>
              <option value="current">{t("assetGovernance.lifecycle_current")}</option>
              <option value="due">{t("assetGovernance.lifecycle_due")}</option>
              <option value="expired">{t("assetGovernance.lifecycle_expired")}</option>
            </select>
          </FormField>
        </div> : null}
      </ScrollableDialog>
    </div>
  );
};

export const assetGovernance: ResourceProps = {
  name: "asset-governance",
  list: AssetGovernanceBoard,
  recordRepresentation: () => "资产治理",
  options: { label: "资产治理" },
  icon: Boxes,
};
