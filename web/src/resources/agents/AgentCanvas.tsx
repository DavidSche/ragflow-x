import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent } from "react";
import {
  ReactFlow,
  ReactFlowProvider,
  Background,
  BackgroundVariant,
  Controls,
  MiniMap,
  useEdgesState,
  useNodesState,
  useReactFlow,
  addEdge,
  Handle,
  Position,
  MarkerType,
  NodeResizeControl,
  type Connection,
  type Edge,
  type Node,
  type NodeChange,
  type NodeMouseHandler,
  type NodeProps,
  type OnNodeDrag,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";
import { useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ChevronLeft, ChevronRight, LayoutGrid, Maximize2, Trash2 } from "lucide-react";
import {
  DATAFLOW_COMPILER_FORM,
  DATAFLOW_EXTRACTOR_FORM,
  DATAFLOW_PARSER_FORM,
  DATAFLOW_TOKENIZER_FORM,
  cloneSeedForm,
  computeLayeredPositions,
  detectCycle,
  dslToGraph,
  graphToDsl,
  isBeginLikeLabel,
  isTerminalLabel,
  nodeColor,
  newNodeId,
  paletteFor,
  validateConnection,
} from "./dslUtils";
import { OperatorParamForm } from "./OperatorParamForm";
import {
  defaultParams,
  normalizeBeginMode,
  operatorFormFor,
  seedWebhookDefaults,
  type OperatorFormDef,
} from "./operatorForms";
import { modelNameOf } from "./agentAuthoringOptions";
import { AgentIcon } from "./agentIcons";
import { PipelineOperatorForm, hasDedicatedPipelineForm } from "./PipelineForms";

/**
 * AgentCanvas — production-oriented RAGFlow agent workflow editor.
 *
 * - Left palette: click or drag-to-drop operators onto the canvas.
 * - Canvas: React-Flow with drag/custom node, connection validation
 *   (no self-loop / duplicate / cycle, Begin/Answer boundary rules),
 *   keyboard delete, MiniMap + Controls + auto layout.
 * - Right inspector: node title + operator-specific property form.
 * - DSL bridge: imports `graph` from the live RAGFlow DSL and exports a
 *   rebuilt `graph` + `components` (engine topology) on every change.
 */

interface Props {
  dsl: Record<string, any>;
  disabled?: boolean;
  onChange: (next: Record<string, any>) => void;
  category?: string;
  agentTitle?: string;
  onAgentTitleChange?: (title: string) => void;
  viewportClassName?: string;
}

/**
 * doc/399 §8.1 (G12). The canvas used to be a fixed 520px box, which on a laptop
 * with a 700px-tall window pushed the node palette and the bottom of the graph off
 * screen, and on a tall monitor wasted half the page. It now follows the viewport
 * between a usable floor and a ceiling: below 420px a node's ports do not fit, and
 * past 720px the canvas stops gaining anything an operator can see at once. The
 * `min-h-[420px]` next to it is the fallback for a browser that cannot parse
 * `clamp()`; a caller that passes `viewportClassName` still wins outright.
 */
export const defaultViewportClassName = "h-[clamp(420px,58dvh,720px)]";

/** A caller that sized the canvas itself (a full-height tab) keeps that choice. */
export const canvasViewportClass = (override?: string) =>
  override && override.trim() !== "" ? override : defaultViewportClassName;

export function AgentCanvas({
  dsl,
  disabled,
  onChange,
  category,
  agentTitle = "",
  onAgentTitleChange,
  viewportClassName,
}: Props) {
  return (
    <ReactFlowProvider>
      <AgentCanvasInner
        dsl={dsl}
        disabled={disabled}
        onChange={onChange}
        category={category}
        agentTitle={agentTitle}
        onAgentTitleChange={onAgentTitleChange}
        viewportClassName={viewportClassName}
      />
    </ReactFlowProvider>
  );
}

export const nodeTypes = {
  agentNode: AgentFlowNode,
  iterationNode: IterationNodeComponent,
  iterationStartNode: IterationStartNodeComponent,
  exitLoopNode: ExitLoopNodeComponent,
};

function AgentCanvasInner({
  dsl,
  disabled = false,
  onChange,
  category,
  agentTitle = "",
  onAgentTitleChange,
  viewportClassName,
}: Props) {
  const t = useTranslate();
  const notify = useNotify();
  const reactFlow = useReactFlow();
  const wrapperRef = useRef<HTMLDivElement>(null);
  const isDataflow = category === "dataflow_canvas";

  // Pipeline nodes whose engine contract carries parameters that a palette seed
  // cannot guess (per-format parse setups, a required retrieval mode, a
  // template id). Without these a node added from the palette starts out
  // unrunnable — that is what the save-time validator now reports.
  const PIPELINE_SEEDS: Record<string, Record<string, any>> = {
    Parser: DATAFLOW_PARSER_FORM,
    Tokenizer: DATAFLOW_TOKENIZER_FORM,
    Extractor: DATAFLOW_EXTRACTOR_FORM,
    Compiler: DATAFLOW_COMPILER_FORM,
  };
  const seedFormFor = useCallback(
    (label: string): Record<string, any> => {
      const pipelineSeed = PIPELINE_SEEDS[label];
      if (pipelineSeed) return cloneSeedForm(pipelineSeed);
      return defaultParams(label);
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  );

  const initial = useMemo(() => dslToGraph(dsl), [dsl]);
  const [nodes, setNodes, onNodesChange] = useNodesState(initial.nodes);
  const [edges, setEdges, onEdgesChange] = useEdgesState(initial.edges);

  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [titleDraft, setTitleDraft] = useState("");
  const [formValues, setFormValues] = useState<Record<string, any>>({});
  const [formDef, setFormDef] = useState<OperatorFormDef | undefined>(undefined);
  const [paletteCollapsed, setPaletteCollapsed] = useState(false);

  const prevDslRef = useRef<Record<string, any>>(dsl);
  const mountedRef = useRef(false);

  // Re-import when the outer dsl changes from an external reload (e.g. AgentShow
  // refreshes the detail after save). Our own emits are skipped via the ref.
  useEffect(() => {
    if (!mountedRef.current) {
      mountedRef.current = true;
      prevDslRef.current = dsl;
      return;
    }
    if (prevDslRef.current === dsl) return;
    const graph = dslToGraph(dsl);
    setNodes(graph.nodes);
    setEdges(graph.edges);
    setSelectedId(null);
    prevDslRef.current = dsl;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dsl, setNodes, setEdges]);

  const emit = useCallback(
    (nds: Node[], eds: Edge[]) => {
      const next = graphToDsl(nds, eds, prevDslRef.current);
      prevDslRef.current = next;
      onChange(next);
    },
    [onChange],
  );

  const cycleInfo = useMemo(() => detectCycle(nodes, edges), [nodes, edges]);

  // ─── graph mutations ─────────────────────────────────────────────────

  const handleNodesChange = useCallback(
    (changes: NodeChange[]) => onNodesChange(changes),
    [onNodesChange],
  );

  const onConnect = useCallback(
    (conn: Connection) => {
      if (disabled) return;
      const sourceNode = nodes.find((n) => n.id === conn.source);
      const targetNode = nodes.find((n) => n.id === conn.target);
      const check = validateConnection(sourceNode, targetNode, edges, nodes);
      if (!check.ok) {
        notify(
          check.reason ? t(`agents.canvas_connect_${check.reason}`) : t("agents.canvas_connect_rejected"),
          { type: "error" },
        );
        return;
      }
      const edge: Edge = {
        id: `${conn.source}->${conn.target}-${Date.now()}`,
        source: conn.source!,
        target: conn.target!,
        sourceHandle: conn.sourceHandle,
        targetHandle: conn.targetHandle,
        animated: true,
      };
      const nextEdges = addEdge(edge, edges);
      setEdges(nextEdges);
      emit(nodes, nextEdges);
    },
    [disabled, nodes, edges, notify, emit, setEdges],
  );

  const onNodeDragStop: OnNodeDrag = useCallback(() => {
    if (disabled) return;
    emit(reactFlow.getNodes(), reactFlow.getEdges());
  }, [disabled, emit, reactFlow]);

  const handleNodesDelete = useCallback(() => {
    if (disabled) return;
    setSelectedId(null);
    setFormDef(undefined);
    emit(reactFlow.getNodes(), reactFlow.getEdges());
  }, [disabled, emit, reactFlow, setSelectedId]);

  const handleEdgesDelete = useCallback(() => {
    if (disabled) return;
    emit(reactFlow.getNodes(), reactFlow.getEdges());
  }, [disabled, emit, reactFlow]);

  const addOperator = useCallback(
    (label: string) => {
      if (disabled) return;
      const center = reactFlow.screenToFlowPosition({
        x: window.innerWidth / 2,
        y: window.innerHeight / 2,
      });
      const id = newNodeId("node");

      // Iteration nodes are group containers: create the container + a child IterationItem start node
      if (label === "Iteration") {
        const startId = newNodeId("start");
        const iterationNode: Node = {
          id,
          type: "iterationNode",
          position: { x: center.x - 140, y: center.y - 90 },
          data: {
            label,
            name: "iteration",
            form: seedFormFor(label),
          },
          style: { width: 280, height: 180 },
        };
        const startNode: Node = {
          id: startId,
          type: "iterationStartNode",
          position: { x: 20, y: 40 },
          parentId: id,
          extent: "parent" as const,
          data: {
            label: "IterationItem",
            name: "iteration_item",
            form: {},
          },
        };
        const next = [...nodes, iterationNode, startNode];
        setNodes(next);
        setSelectedId(id);
        setTitleDraft(label);
        const def = operatorFormFor(label);
        setFormDef(def);
        setFormValues({ ...seedFormFor(label) });
        emit(next, edges);
        return;
      }

      const newNode: Node = {
        id,
        type: "agentNode",
        position: { x: center.x - 90, y: center.y - 30 },
        data: {
          label,
          name: label.toLowerCase().replace(/\s+/g, "_"),
          form: seedFormFor(label),
        },
      };
      const next = [...nodes, newNode];
      setNodes(next);
      setSelectedId(id);
      setTitleDraft(label);
      const def = operatorFormFor(label);
      setFormDef(def);
      setFormValues({ ...seedFormFor(label) });
      emit(next, edges);
    },
    [disabled, nodes, edges, emit, reactFlow, setNodes],
  );

  const onDrop = useCallback(
    (ev: DragEvent<HTMLDivElement>) => {
      ev.preventDefault();
      if (disabled) return;
      const label = ev.dataTransfer.getData("application/x-ragflow-x-operator");
      if (!label) return;
      const pos = reactFlow.screenToFlowPosition({ x: ev.clientX, y: ev.clientY });
      const id = newNodeId("node");
      const newNode: Node = {
        id,
        type: "agentNode",
        position: { x: pos.x - 90, y: pos.y - 30 },
        data: {
          label,
          name: label.toLowerCase().replace(/\s+/g, "_"),
          form: seedFormFor(label),
        },
      };
      const next = [...nodes, newNode];
      setNodes(next);
      setSelectedId(id);
      setTitleDraft(label);
      const def = operatorFormFor(label);
      setFormDef(def);
      setFormValues({ ...seedFormFor(label) });
      emit(next, edges);
    },
    [disabled, nodes, edges, emit, reactFlow, setNodes],
  );

  const deleteSelected = useCallback(() => {
    if (!selectedId || disabled) return;
    const nds = nodes.filter((n) => n.id !== selectedId);
    const eds = edges.filter((e) => e.source !== selectedId && e.target !== selectedId);
    setNodes(nds);
    setEdges(eds);
    setSelectedId(null);
    setFormDef(undefined);
    emit(nds, eds);
  }, [selectedId, disabled, nodes, edges, setNodes, setEdges, emit, setSelectedId]);

  const autoLayout = useCallback(() => {
    if (disabled) return;
    const positions = computeLayeredPositions(nodes, edges);
    const nds = nodes.map((n) => ({ ...n, position: positions[n.id] ?? n.position }));
    setNodes(nds);
    emit(nds, edges);
    setTimeout(() => reactFlow.fitView({ padding: 0.2, duration: 300 }), 50);
  }, [disabled, nodes, edges, setNodes, emit, reactFlow]);

  // ─── inspector ───────────────────────────────────────────────────────

  const onNodeClick: NodeMouseHandler = useCallback(
    (_, node) => {
      if (disabled) return;
      const label = String(node.data?.label ?? "");
      const def = operatorFormFor(label);
      setFormDef(def);
      const existing: Record<string, any> = node.data?.form ?? {};
      const seed: Record<string, any> = { ...seedFormFor(label) };
      for (const f of def?.fields ?? []) {
        if (f.name in existing) seed[f.name] = existing[f.name];
      }
      for (const k of Object.keys(existing)) {
        if (!(k in seed)) seed[k] = existing[k];
      }
      // A Begin saved before this panel knew about webhooks carries the
      // lowercase `mode` and none of the webhook parameters. Normalise the word
      // and fill in the fields the panel is about to show, so what the operator
      // sees is what "apply" writes: leaving `security` absent while rendering
      // its default value is the same lie this slice is fixing, one layer up.
      if (label === "Begin") {
        seed.mode = normalizeBeginMode(seed.mode);
        Object.assign(seed, seedWebhookDefaults(seed));
      }
      setFormValues(seed);
      setTitleDraft(typeof node.data?.title === "string" ? node.data.title : label);
      setSelectedId(node.id);
    },
    [disabled],
  );

  const applyDraft = useCallback(() => {
    if (!selectedId || disabled) return;
    // 只写回用户真正改过的字段：种子默认值不落盘，否则一次编辑会让差异视图冒出
    // 一堆与用户无关的 form.* 变更（也把默认值固化进了版本 DSL）。
    const nds = nodes.map((n) => {
      if (n.id !== selectedId) return n;
      const existing = (n.data?.form as Record<string, any>) ?? {};
      const seed = seedFormFor(String((n.data as any)?.label ?? ""));
      const changed: Record<string, any> = { ...existing };
      for (const [k, v] of Object.entries(formValues)) {
        const before = k in existing ? existing[k] : seed[k];
        if (JSON.stringify(v) !== JSON.stringify(before)) changed[k] = v;
      }
      return {
        ...n,
        data: {
          ...n.data,
          ...(titleDraft.trim() ? { title: titleDraft.trim() } : {}),
          form: changed,
        },
      };
    });
    setNodes(nds);
    emit(nds, edges);
  }, [selectedId, disabled, nodes, edges, titleDraft, formValues, setNodes, emit]);

  const selectedNode = useMemo(
    () => nodes.find((n) => n.id === selectedId) ?? null,
    [nodes, selectedId],
  );

  // ─── render ──────────────────────────────────────────────────────────

  return (
    <div className={`grid gap-3 ${paletteCollapsed ? "lg:grid-cols-[2.5rem_minmax(0,1fr)_18rem]" : "lg:grid-cols-[15rem_minmax(0,1fr)_18rem]"}`}>
      {/* Operator palette */}
      {paletteCollapsed ? (
        <aside className="flex flex-col items-center gap-1 overflow-y-auto rounded border bg-background p-1.5">
          <button
            type="button"
            onClick={() => setPaletteCollapsed(false)}
            title={t("agents.canvas_palette_expand", {
              name: t(isDataflow ? "agents.canvas_library_components" : "agents.canvas_library_operators"),
            })}
            className="mb-1 flex size-8 items-center justify-center rounded border hover:bg-muted"
          >
            <ChevronRight className="size-4" aria-hidden="true" />
          </button>
          {paletteFor(category).flatMap((g) => g.items).map((op) => (
            <button
              key={op.label}
              type="button"
              disabled={disabled}
              onClick={() => addOperator(op.label)}
              title={t(op.description)}
              className="flex size-8 items-center justify-center rounded border hover:bg-muted disabled:opacity-50"
            >
              <AgentIcon label={op.label} color={op.color} className="size-4" />
            </button>
          ))}
        </aside>
      ) : (
        <aside className="overflow-y-auto rounded border bg-background p-2">
          <div className="flex items-center justify-between gap-2 px-1 pb-2">
            <span className="text-xs font-semibold text-muted-foreground">
              {t("agents.canvas_palette_hint", {
                name: t(isDataflow ? "agents.canvas_library_components" : "agents.canvas_library_operators"),
              })}
            </span>
            <button
              type="button"
              onClick={() => setPaletteCollapsed(true)}
              title={t("agents.canvas_palette_collapse", {
                name: t(isDataflow ? "agents.canvas_library_components" : "agents.canvas_library_operators"),
              })}
              className="rounded p-0.5 hover:bg-muted"
            >
              <ChevronLeft className="size-4" aria-hidden="true" />
            </button>
          </div>
          {paletteFor(category).map((group) => (
            <div key={group.category} className="mb-2">
              <div className="px-1 py-0.5 text-[11px] uppercase tracking-wide text-muted-foreground">
                {t(group.category)}
              </div>
              <div className="flex flex-col gap-1">
                {group.items.map((op) => (
                  <button
                    key={op.label}
                    type="button"
                    disabled={disabled}
                    draggable={!disabled}
                    onDragStart={(e) => {
                      e.dataTransfer.setData("application/x-ragflow-x-operator", op.label);
                      e.dataTransfer.effectAllowed = "copy";
                    }}
                    onClick={() => addOperator(op.label)}
                    title={t(op.description)}
                    className="flex items-center gap-2.5 rounded border px-2 py-1.5 text-left text-xs hover:bg-muted disabled:opacity-50"
                  >
                    <AgentIcon label={op.label} color={op.color} className="size-4" />
                    <span className="font-medium">{op.label}</span>
                  </button>
                ))}
              </div>
            </div>
          ))}
        </aside>
      )}

      {/* Toolbar + canvas */}
      <div className="min-w-0 space-y-2">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded border px-2 py-1.5 text-xs text-muted-foreground">
          <span>{t("agents.canvas_nodes_count", { count: nodes.length })}</span>
          <span>{t("agents.canvas_edges_count", { count: edges.length })}</span>
          <span className={cycleInfo.hasCycle ? "font-semibold text-red-500" : "text-green-600"}>
            {cycleInfo.hasCycle ? t("agents.canvas_cycle_detected") : t("agents.canvas_cycle_ok")}
          </span>
          <div className="ml-auto flex gap-1">
            <Button
              variant="outline"
              size="sm"
              onClick={() => reactFlow.fitView({ padding: 0.2, duration: 300 })}
              disabled={disabled}
            >
              <Maximize2 className="size-3.5" aria-hidden="true" />
              {t("agents.canvas_fit_view")}
            </Button>
            <Button variant="outline" size="sm" onClick={autoLayout} disabled={disabled}>
              <LayoutGrid className="size-3.5" aria-hidden="true" />
              {t("agents.canvas_auto_layout")}
            </Button>
            <Button
              variant="outline"
              size="sm"
              onClick={deleteSelected}
              disabled={disabled || !selectedId}
              className="text-destructive"
            >
              <Trash2 className="size-3.5" aria-hidden="true" />
              {t("agents.canvas_delete")}
            </Button>
          </div>
        </div>

        <div
          ref={wrapperRef}
          className={`${canvasViewportClass(viewportClassName)} min-h-[420px] overflow-hidden rounded border bg-background`}
          onDrop={onDrop}
          onDragOver={(e) => {
            if (!disabled) e.preventDefault();
          }}
        >
          <ReactFlow
            nodes={nodes}
            edges={edges}
            nodeTypes={nodeTypes}
            onNodesChange={handleNodesChange}
            onEdgesChange={onEdgesChange}
            onNodeClick={onNodeClick}
            onPaneClick={() => setSelectedId(null)}
            onConnect={onConnect}
            onNodeDragStop={onNodeDragStop}
            onNodesDelete={handleNodesDelete}
            onEdgesDelete={handleEdgesDelete}
            fitView
            fitViewOptions={{ padding: 0.2 }}
            nodesDraggable={!disabled}
            nodesConnectable={!disabled}
            elementsSelectable={!disabled}
            deleteKeyCode={disabled ? null : ["Backspace", "Delete"]}
            proOptions={{ hideAttribution: true }}
            defaultEdgeOptions={{
              animated: true,
              style: { stroke: "#94a3b8", strokeWidth: 1.5 },
              markerEnd: { type: MarkerType.ArrowClosed, color: "#94a3b8" },
            }}
          >
            <Background variant={BackgroundVariant.Dots} gap={18} size={1} />
            <Controls showInteractive={!disabled} />
            <MiniMap
              pannable
              zoomable
              nodeColor={(n) => nodeColor(String((n.data as any)?.label ?? ""))}
            />
          </ReactFlow>
        </div>
      </div>

      {/* Inspector */}
      <aside className="space-y-3 rounded border bg-background p-3">
        <div className="flex items-center justify-between">
          <Label className="text-sm">
            {selectedNode
              ? t("agents.canvas_node_props")
              : t(isDataflow ? "agents.canvas_pipeline_props" : "agents.canvas_agent_props")}
          </Label>
          {selectedNode ? (
            <span
              className="text-[11px] font-medium"
              style={{ color: nodeColor(String((selectedNode.data as any)?.label ?? "")) }}
            >
              {String((selectedNode.data as any)?.label ?? "")}
            </span>
          ) : null}
        </div>
        {selectedNode ? (
          <>
            <div className="space-y-1">
              <Label className="text-xs">{t("agents.canvas_title")}</Label>
              <Input
                className="h-8 text-sm"
                value={titleDraft}
                onChange={(e) => setTitleDraft(e.target.value)}
                disabled={disabled}
              />
            </div>
            {hasDedicatedPipelineForm(String((selectedNode.data as any)?.label ?? "")) ? (
              <PipelineOperatorForm
                label={String((selectedNode.data as any)?.label ?? "")}
                values={formValues}
                disabled={disabled}
                onChange={(name, value) => setFormValues((p) => ({ ...p, [name]: value }))}
              />
            ) : (
              <OperatorParamForm
                fields={formDef?.fields ?? []}
                values={formValues}
                disabled={disabled}
                onChange={(name, value) =>
                  setFormValues((p) => {
                    const next = { ...p, [name]: value };
                    // Switching to Webhook must produce a runnable canvas in one
                    // action: the engine fail-closes an empty security block, so
                    // a mode change that leaves the rest of the form untouched
                    // would save an agent no external caller can reach.
                    return name === "mode" ? seedWebhookDefaults(next) : next;
                  })
                }
              />
            )}
            <div className="grid grid-cols-2 gap-2">
              <Button className="w-full" onClick={applyDraft} disabled={disabled}>
                {t("agents.canvas_apply")}
              </Button>
              <Button
                variant="destructive"
                className="w-full"
                onClick={deleteSelected}
                disabled={disabled}
              >
                <Trash2 className="size-3" aria-hidden="true" />
                {t("agents.canvas_delete")}
              </Button>
            </div>
          </>
        ) : (
          <div className="space-y-3">
            <div className="flex items-center gap-2">
              <AgentIcon label="Agent" color="#64748b" className="size-5" />
              <span className="text-xs text-muted-foreground">
                {t(isDataflow ? "agents.canvas_pipeline_scope" : "agents.canvas_agent_scope")}
              </span>
            </div>
            <div className="space-y-1">
              <Label className="text-xs">{t("agents.canvas_name")}</Label>
              <Input
                className="h-8 text-sm"
                value={agentTitle}
                disabled={disabled}
                onChange={(e) => onAgentTitleChange?.(e.target.value)}
                placeholder={t("agents.canvas_name_placeholder")}
              />
            </div>
            <p className="text-xs text-muted-foreground">
              {t(isDataflow ? "agents.canvas_empty_hint_pipeline" : "agents.canvas_empty_hint_agent")}
            </p>
          </div>
        )}
      </aside>
    </div>
  );
}

function AgentFlowNode({ data, selected }: NodeProps) {
  const t = useTranslate();
  const label = String((data as any)?.label ?? "Node");
  const color = nodeColor(label);
  const isBegin = isBeginLikeLabel(label);
  const isAnswer = isTerminalLabel(label);
  const form = (data as any)?.form ?? {};

  // Dynamic output handles for Categorize (one per category item)
  const isCategorize = label === "Categorize";
  const categorizeItems: any[] = Array.isArray(form.items) ? form.items : [];

  // Dynamic output handles for Switch (one per condition + else)
  const isSwitch = label === "Switch";
  const switchConditions: any[] = Array.isArray(form.conditions) ? form.conditions : [];

  return (
    <div
      className="min-w-40 rounded-lg border bg-white px-3 py-2 text-slate-800 shadow-sm"
      style={{
        borderColor: selected ? color : "#e2e8f0",
        borderTop: `4px solid ${color}`,
        boxShadow: selected ? `0 0 0 2px ${color}33` : undefined,
      }}
    >
      {!isBegin && (
        <Handle type="target" position={Position.Left} className="!h-2.5 !w-2.5 !border !border-slate-300 !bg-slate-400" />
      )}
      <div className="text-sm font-medium" title={(data as any)?.title || label}>
        {(data as any)?.title || label}
      </div>
      <span
        className="mt-0.5 inline-block rounded px-1.5 py-0.5 text-[10px] font-medium text-white"
        style={{ background: color }}
      >
        {label}
      </span>

      {/* Form summary for Begin node */}
      {isBegin && form.mode && (
        <div className="mt-1.5 text-[10px] text-slate-500">
          <span className="rounded bg-slate-100 px-1 py-0.5">{form.mode}</span>
          {Array.isArray(form.inputs) && form.inputs.length > 0 && (
            <div className="mt-1 space-y-0.5">
              {form.inputs.slice(0, 3).map((inp: any, i: number) => (
                <div key={i} className="flex items-center gap-1 truncate text-[9px]">
                  <span className="text-slate-400">▸</span>
                  <span className="font-mono text-slate-500">{inp.key || inp.name}</span>
                  <span className="text-slate-400">:</span>
                  <span className="text-slate-400">{inp.type}</span>
                </div>
              ))}
              {form.inputs.length > 3 && (
                <div className="text-[9px] text-slate-400">…+{form.inputs.length - 3}</div>
              )}
            </div>
          )}
        </div>
      )}

      {/* Form summary for Knowledge/Retrieval node */}
      {(label === "Knowledge" || label === "Retrieval") && (
        <div className="mt-1.5 space-y-0.5 text-[10px] text-slate-500">
          {form.retrieval_from && (
            <div>
              <span className="text-slate-400">{t("agents.canvas_retrieval_source")}</span>{" "}
              {t(form.retrieval_from === "memory" ? "agents.canvas_source_memory" : "agents.canvas_source_kb")}
            </div>
          )}
          {Array.isArray(form.kb_ids) && form.kb_ids.length > 0 && (
            <div className="truncate">
              <span className="text-slate-400">{t("agents.canvas_kb_label")}</span>{" "}
              {t("agents.canvas_kb_count", { count: form.kb_ids.length })}
            </div>
          )}
          {form.top_n && (
            <div><span className="text-slate-400">TopN:</span> {form.top_n}</div>
          )}
        </div>
      )}

      {/* Form summary for Generate/LLM node */}
      {(label === "Generate" || label === "LLM") && form.llm_id && (
        <div className="mt-1.5 text-[10px] text-slate-500 truncate">
          <span className="text-slate-400">{t("agents.canvas_model")}</span> {modelNameOf(String(form.llm_id))}
        </div>
      )}

      {/* Form summary for Categorize node: show items as labels */}
      {isCategorize && categorizeItems.length > 0 && (
        <div className="mt-1.5 space-y-1">
          {categorizeItems.map((item: any, i: number) => (
            <div key={item.uuid || i} className="relative">
              <div className="rounded bg-slate-100 px-1.5 py-0.5 text-[10px] text-slate-600 truncate">
                {item.name || t("agents.canvas_branch", { index: i + 1 })}
              </div>
              <Handle
                type="source"
                position={Position.Right}
                id={item.uuid}
                className="!h-2 !w-2 !border !border-slate-300 !bg-slate-400"
                style={{ top: `${24 + i * 24}px` }}
              />
            </div>
          ))}
        </div>
      )}

      {/* Form summary for Switch node: show conditions */}
      {isSwitch && (
        <div className="mt-1.5 space-y-1">
          {switchConditions.map((cond: any, i: number) => (
            <div key={cond.uuid || i} className="relative">
              <div className="rounded bg-slate-100 px-1.5 py-0.5 text-[10px] text-slate-600 truncate">
                {i === 0 ? "If" : i === switchConditions.length - 1 ? "Else" : "ElseIf"}
                {cond.items?.[0]?.operator && (
                  <span className="ml-1 text-slate-400">{cond.items[0].operator}</span>
                )}
              </div>
              <Handle
                type="source"
                position={Position.Right}
                id={cond.uuid}
                className="!h-2 !w-2 !border !border-slate-300 !bg-slate-400"
                style={{ top: `${24 + i * 24}px` }}
              />
            </div>
          ))}
          {/* Else handle */}
          <div className="relative">
            <div className="rounded bg-slate-100 px-1.5 py-0.5 text-[10px] text-slate-600">
              Else
            </div>
            <Handle
              type="source"
              position={Position.Right}
              id="end_cpn_ids"
              className="!h-2 !w-2 !border !border-slate-300 !bg-slate-400"
              style={{ top: `${24 + switchConditions.length * 24}px` }}
            />
          </div>
        </div>
      )}

      {/* Form summary for Message node */}
      {label === "Message" && Array.isArray(form.content) && form.content.length > 0 && (
        <div className="mt-1.5 text-[10px] text-slate-500 truncate">
          {String(form.content[0]).slice(0, 40)}{String(form.content[0]).length > 40 ? "…" : ""}
        </div>
      )}

      {/* Form summary for Code node */}
      {label === "Code" && form.language && (
        <div className="mt-1.5 text-[10px] text-slate-500">
          <span className="rounded bg-slate-100 px-1 py-0.5 font-mono">{form.language}</span>
        </div>
      )}

      {!isAnswer && !isCategorize && !isSwitch && (
        <Handle type="source" position={Position.Right} className="!h-2.5 !w-2.5 !border !border-slate-300 !bg-slate-400" />
      )}
    </div>
  );
}

// ─── Iteration sub-canvas node types ───────────────────────────────────

/**
 * IterationNodeComponent — a group-like container node.
 * Renders a header bar at the top and a resizeable body area.
 * Child nodes (with parentId = this node's id) are rendered inside
 * by ReactFlow's built-in group node support.
 */
function IterationNodeComponent({ id, data, selected }: NodeProps) {
  const t = useTranslate();
  const color = nodeColor("Iteration");
  const form = (data as any)?.form ?? {};
  return (
    <div
      className="relative flex flex-col rounded-lg border bg-white/60 shadow-sm"
      style={{
        borderColor: selected ? color : "#e2e8f0",
        minHeight: 180,
        minWidth: 280,
      }}
    >
      {/* Header bar */}
      <div
        className="flex items-center gap-2 rounded-t-lg px-3 py-1.5 text-xs font-medium text-white"
        style={{ background: color }}
      >
        <span>↻ Iteration</span>
        {form.items_ref && (
          <span className="ml-auto truncate text-[10px] text-white/70 max-w-[120px]">
            {form.items_ref}
          </span>
        )}
      </div>
      {/* Body area — child nodes rendered here by ReactFlow */}
      <div className="relative flex-1 p-2">
        {/* Target handle on left */}
        <Handle type="target" position={Position.Left} className="!h-2.5 !w-2.5 !border !border-slate-300 !bg-slate-400" />
        {/* Source handle on right */}
        <Handle type="source" position={Position.Right} className="!h-2.5 !w-2.5 !border !border-slate-300 !bg-slate-400" />
        {/* Hint text when empty */}
        <div className="pointer-events-none absolute inset-0 flex items-center justify-center text-[10px] text-slate-300">
          {t("agents.canvas_loop_body_hint")}
        </div>
      </div>
    </div>
  );
}

/**
 * IterationStartNodeComponent — the entry point inside an Iteration container.
 * This is the "IterationItem" / "LoopItem" that marks where the loop body begins.
 */
function IterationStartNodeComponent({ data, selected }: NodeProps) {
  const t = useTranslate();
  return (
    <div
      className="flex items-center gap-1.5 rounded border bg-white px-2 py-1 text-[10px] text-slate-600 shadow-sm"
      style={{
        borderColor: selected ? "#b45309" : "#e2e8f0",
        minWidth: 80,
      }}
    >
      <span className="text-[10px]">▸</span>
      <span className="font-medium">{(data as any)?.title || t("agents.canvas_node_begin")}</span>
      <Handle type="source" position={Position.Right} className="!h-2 !w-2 !border !border-slate-300 !bg-slate-400" />
    </div>
  );
}

/**
 * ExitLoopNodeComponent — the exit point inside an Iteration container.
 * Marks where the loop body ends.
 */
function ExitLoopNodeComponent({ data, selected }: NodeProps) {
  const t = useTranslate();
  return (
    <div
      className="flex items-center gap-1.5 rounded border bg-white px-2 py-1 text-[10px] text-slate-600 shadow-sm"
      style={{
        borderColor: selected ? "#b45309" : "#e2e8f0",
        minWidth: 80,
      }}
    >
      <Handle type="target" position={Position.Left} className="!h-2 !w-2 !border !border-slate-300 !bg-slate-400" />
      <span className="font-medium">{(data as any)?.title || t("agents.canvas_node_exit")}</span>
    </div>
  );
}
