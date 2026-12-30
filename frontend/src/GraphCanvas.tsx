import { useEffect, useMemo, useRef, useState } from "react";
import {
  Background,
  BaseEdge,
  Controls,
  getSmoothStepPath,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  useUpdateNodeInternals,
  type Connection,
  type Edge,
  type EdgeProps,
  type Node,
  type NodeProps,
  type NodeTypes,
  type OnNodesChange,
  type ReactFlowInstance,
  type Viewport,
  type XYPosition,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";
import { branchVisibility, instanceKey, nodePorts } from "./editorGraphModel";
import type { GraphDocument } from "./graphEditorApi";
import type { components } from "./schema";

export const kindLabels: Record<string, string> = {
  Start: "Старт",
  YaraCondition: "Условие YARA",
  PythonCondition: "Условие Python",
  Action: "Действие",
  Jump: "Переход",
  Merge: "Схождение",
  Group: "Группа",
  End: "Завершение",
  Return: "Возврат",
};

export function portClass(port: string) {
  return ["Match", "Default", "Error", "Next"].includes(port)
    ? port.toLowerCase()
    : "custom";
}

type StepData = {
  title: string;
  kind: string;
  active: boolean;
  traced: boolean;
  connectable: boolean;
  ports: string[];
  folded?: {
    nodes: number;
    rules: number;
    conditions: number;
    actions: number;
  };
};
type AreaData = { title: string; hidden: number };
type FlowStep = Node<StepData, "step">;
type FlowArea = Node<AreaData, "area">;
type FlowNode = FlowStep | FlowArea;

function StepNode({ id, data }: NodeProps<FlowStep>) {
  const updateNodeInternals = useUpdateNodeInternals();
  const previousPorts = useRef(data.ports);
  useEffect(() => {
    // A new group or module can rename a port without resizing the node.
    const previous = previousPorts.current;
    if (
      previous.length !== data.ports.length ||
      data.ports.some((port, index) => port !== previous[index])
    ) {
      previousPorts.current = data.ports;
      updateNodeInternals(id);
    }
  }, [data.ports, id, updateNodeInternals]);

  return (
    <div
      className={`graph-step ${data.traced ? "traced" : ""}`}
      data-kind={data.kind}
    >
      {data.kind !== "Start" && (
        <Handle
          type="target"
          position={Position.Left}
          isConnectable={data.connectable}
        />
      )}
      <small>{kindLabels[data.kind] ?? data.kind}</small>
      <strong title={data.title}>{data.title}</strong>
      {data.kind === "Start" && !data.active && <small>Выключен</small>}
      {data.folded && (
        <small>
          Скрыто узлов · {data.folded.nodes}, правил · {data.folded.rules},
          условий · {data.folded.conditions}, действий · {data.folded.actions}
        </small>
      )}
      <div className="graph-step-ports">
        {data.ports.map((port) => (
          <div className={`graph-port ${portClass(port)}`} key={port}>
            {port}
            <Handle
              type="source"
              id={port}
              position={Position.Right}
              isConnectable={data.connectable}
            />
          </div>
        ))}
      </div>
    </div>
  );
}

function AreaNode({ data }: NodeProps<FlowArea>) {
  return (
    <div className="graph-area-body">
      <Handle type="target" position={Position.Left} isConnectable={false} />
      <Handle type="source" position={Position.Right} isConnectable={false} />
      <strong className="graph-area-title">{data.title}</strong>
      {data.hidden > 0 && <small>Скрыто · {data.hidden}</small>}
    </div>
  );
}

const nodeTypes: NodeTypes = { step: StepNode, area: AreaNode };

// Keep long forward links out of the intermediate columns. The two vertical
// segments occupy the gaps immediately after/before their respective nodes.
type Bounds = { x: number; y: number; width: number; height: number };
function BranchEdge(edge: EdgeProps) {
  const { sourceX, sourceY, targetX, targetY, sourceHandleId: port } = edge;
  const [direct, labelX, labelY] = getSmoothStepPath({
    ...edge,
    borderRadius: 9,
    offset: 12,
    stepPosition: port === "Error" ? 0.75 : port === "Default" ? 0.55 : 0.32,
  });
  let path = direct;
  const boxes = edge.data?.boxes as Bounds[] | undefined;
  if (boxes && targetX - sourceX > 190) {
    const between = boxes.filter(
      (box) => box.x > sourceX && box.x + box.width < targetX,
    );
    if (between.length) {
      const lower =
        port === "Error" || (port !== "Default" && targetY > sourceY);
      const lane = lower
        ? Math.max(
            ...between.map((box) => box.y + box.height),
            sourceY,
            targetY,
          ) + 22
        : Math.min(...between.map((box) => box.y), sourceY, targetY) - 22;
      const offset = lower ? 24 : 36;
      path = `M${sourceX},${sourceY} h${offset} V${lane} H${targetX - offset} V${targetY} H${targetX}`;
    }
  }
  return (
    <BaseEdge
      id={edge.id}
      path={path}
      markerEnd={edge.markerEnd}
      label={edge.label}
      labelX={labelX}
      labelY={labelY}
      interactionWidth={12}
    />
  );
}
const edgeTypes = { branch: BranchEdge };
const fitOptions = { maxZoom: 1, padding: "7%" } as const;

export type CenterRequest = {
  node?: string;
  area?: string;
  viewport?: Viewport;
};
export type CanvasPosition = {
  id: string;
  area: boolean;
  position: XYPosition;
};

type Props = {
  document: GraphDocument;
  instancePath: string[];
  groups: Record<string, GraphDocument>;
  library: Record<string, components["schemas"]["GraphDependency"]>;
  selected: string[];
  selectedArea: string;
  folded: ReadonlySet<string>;
  foldedAreas: ReadonlySet<string>;
  traceEdges: ReadonlySet<string>;
  tracedNodes: ReadonlySet<string>;
  editable: boolean;
  viewport?: Viewport;
  center?: CenterRequest;
  onSelect: (ids: string[]) => void;
  onSelectArea: (id: string) => void;
  onConnect: (from: string, port: string, to: string) => void;
  onPosition: (changes: CanvasPosition[]) => void;
  onViewport: (value: Viewport) => void;
  onEdge: (id: string) => void;
};

const areaFlowId = (id: string) => `area/${id}`;

export function GraphCanvas({
  document,
  instancePath,
  groups,
  library,
  selected,
  selectedArea,
  folded,
  foldedAreas,
  traceEdges,
  tracedNodes,
  editable,
  viewport,
  center,
  onSelect,
  onSelectArea,
  onConnect,
  onPosition,
  onViewport,
  onEdge,
}: Props) {
  const [flow, setFlow] = useState<ReactFlowInstance<FlowNode, Edge>>();
  const [positions, setPositions] = useState<Record<string, XYPosition>>({});
  const [measurements, setMeasurements] = useState(
    () => new Map<string, NonNullable<FlowNode["measured"]>>(),
  );
  const visibility = useMemo(
    () => branchVisibility(document, instancePath, folded, groups),
    [document, instancePath, folded, groups],
  );
  const selectedIds = useMemo(() => new Set(selected), [selected]);
  const membership = useMemo(
    () => new Map(document.nodes.map((node) => [node.id, node.area_id])),
    [document.nodes],
  );
  const connections = useMemo(() => {
    const active = new Map(
      document.starts.map((start) => [start.id, start.active]),
    );
    const children = new Map<string, number>();
    for (const area of membership.values()) {
      if (area) children.set(area, (children.get(area) ?? 0) + 1);
    }
    const folds = visibility.hiddenBySource;
    const names = new Map(
      document.nodes.map((item) => [item.id, item.name || item.id]),
    );
    const edges: Edge[] = [];
    for (const edge of visibility.visibleEdges) {
      const fromArea = membership.get(edge.from_id);
      const toArea = membership.get(edge.to_id);
      const fromHidden =
        !!fromArea && foldedAreas.has(instanceKey(instancePath, fromArea));
      const toHidden =
        !!toArea && foldedAreas.has(instanceKey(instancePath, toArea));
      const source = fromHidden ? areaFlowId(fromArea) : edge.from_id;
      const target = toHidden ? areaFlowId(toArea) : edge.to_id;
      if (source !== target) {
        const traced = traceEdges.has(edge.id);
        const color = traced
          ? "#254be1"
          : edge.port === "Error"
            ? "#b83252"
            : edge.port === "Match"
              ? "#08725b"
              : "#657995";
        edges.push({
          id: edge.id,
          type: "branch",
          source,
          sourceHandle: fromHidden ? null : edge.port,
          target,
          className: traced
            ? "graph-edge-trace"
            : `graph-edge-${portClass(edge.port)}`,
          // Each visible source port already carries its own label.
          label: fromHidden ? edge.port : undefined,
          ariaLabel: `${names.get(edge.from_id)} · ${edge.port} → ${names.get(edge.to_id)}`,
          markerEnd: {
            type: MarkerType.ArrowClosed,
            width: 12,
            height: 12,
            color,
          },
          zIndex: traced ? 2 : 1,
        });
      }
    }
    return { active, children, folds, edges };
  }, [document, foldedAreas, instancePath, membership, traceEdges, visibility]);
  const nodes = useMemo<FlowNode[]>(() => {
    const areas = new Set(document.areas.map((area) => area.id));
    const boxes: FlowArea[] = document.areas.map((area) => {
      const collapsed = foldedAreas.has(instanceKey(instancePath, area.id));
      const id = areaFlowId(area.id);
      return {
        id,
        type: "area",
        measured: measurements.get(id),
        selected: area.id === selectedArea,
        position: positions[id] ?? { x: area.x, y: area.y },
        style: {
          width: collapsed ? 210 : area.width,
          height: collapsed ? 62 : area.height,
        },
        dragHandle: ".graph-area-title",
        data: {
          title: area.name,
          hidden: collapsed ? (connections.children.get(area.id) ?? 0) : 0,
        },
        zIndex: 0,
      };
    });
    const steps: FlowStep[] = [];
    for (const node of document.nodes) {
      const parent =
        node.area_id && areas.has(node.area_id) ? node.area_id : undefined;
      if (parent && foldedAreas.has(instanceKey(instancePath, parent)))
        continue;
      if (!visibility.visibleNodeIds.has(node.id) && !selectedIds.has(node.id))
        continue;
      steps.push({
        id: node.id,
        type: "step",
        measured: measurements.get(node.id),
        position: positions[node.id] ?? { x: node.x ?? 0, y: node.y ?? 0 },
        parentId: parent ? areaFlowId(parent) : undefined,
        selected: selectedIds.has(node.id),
        zIndex: selectedIds.has(node.id) ? 4 : 3,
        data: {
          title: node.name || node.id,
          kind: node.kind,
          active: connections.active.get(node.id) ?? false,
          traced: tracedNodes.has(node.id),
          connectable: editable,
          ports: nodePorts(
            node,
            library[node.module_id ?? ""]?.routes,
            groups[node.group_id ?? ""]?.outputs,
          ),
          folded: connections.folds.get(node.id),
        },
      });
    }
    return [...boxes, ...steps];
  }, [
    document,
    instancePath,
    foldedAreas,
    visibility,
    selectedIds,
    positions,
    measurements,
    connections,
    tracedNodes,
    editable,
    library,
    groups,
    selectedArea,
  ]);

  const edges = useMemo(() => {
    // Avoid a full obstacle scan per link on large, virtualized tables.
    if (nodes.length > 150) return connections.edges;
    const parents = new Map(nodes.map((node) => [node.id, node.position]));
    const boxes: Bounds[] = [];
    for (const node of nodes) {
      if (node.type !== "step") continue;
      const parent = node.parentId ? parents.get(node.parentId) : undefined;
      boxes.push({
        x: (parent?.x ?? 0) + node.position.x,
        y: (parent?.y ?? 0) + node.position.y,
        width: node.measured?.width ?? 174,
        height: node.measured?.height ?? 100,
      });
    }
    return connections.edges.map((edge) => ({ ...edge, data: { boxes } }));
  }, [connections.edges, nodes]);

  useEffect(() => {
    if (!center || !flow) return;
    if (center.viewport) {
      void flow.setViewport(center.viewport, { duration: 230 });
      return;
    }
    const id =
      center.node ?? (center.area ? areaFlowId(center.area) : undefined);
    const frame = requestAnimationFrame(() => {
      void flow.fitView({
        nodes: id ? [{ id }] : undefined,
        duration: 260,
        maxZoom: id ? 1.15 : 1,
        padding: fitOptions.padding,
      });
    });
    return () => cancelAnimationFrame(frame);
  }, [center, flow]);

  const change: OnNodesChange<FlowNode> = (changes) => {
    // Controlled nodes must retain React Flow's measurements across renders.
    // Keep them local to this canvas, outside the document and its undo history.
    const sizes = changes.getByType("dimensions");
    if (sizes.length) {
      setMeasurements((prior) => {
        const next = new Map(prior);
        for (const { id, dimensions } of sizes) {
          if (dimensions) next.set(id, dimensions);
        }
        return next;
      });
    }
    const moved = changes
      .getByType("position")
      .filter((change) => change.position);
    if (moved.length && editable) {
      // Arrow keys and the end of a drag both emit a final position.
      // Keep intermediate drag frames out of the draft and its undo history.
      const finished: CanvasPosition[] = [];
      for (const { id, position, dragging } of moved) {
        if (dragging || !position) continue;
        const area = id.startsWith("area/");
        finished.push({ id: area ? id.slice(5) : id, area, position });
      }
      if (finished.length) onPosition(finished);
      setPositions((prior) => {
        const next = { ...prior };
        for (const { id, position, dragging } of moved) {
          if (dragging && position) next[id] = position;
          else delete next[id];
        }
        return next;
      });
    }
    const selection = changes
      .getByType("select")
      .filter((change) => !change.id.startsWith("area/"));
    if (selection.length) {
      const next = new Set(selectedIds);
      for (const change of selection) {
        if (change.selected) next.add(change.id);
        else next.delete(change.id);
      }
      onSelect([...next]);
    }
  };

  function connect(connection: Connection) {
    if (connection.source && connection.sourceHandle && connection.target)
      onConnect(connection.source, connection.sourceHandle, connection.target);
  }

  return (
    <div className="graph-canvas" aria-label="Полотно графа">
      <ReactFlow<FlowNode, Edge>
        nodes={nodes}
        edges={edges}
        edgeTypes={edgeTypes}
        zIndexMode="manual"
        nodeTypes={nodeTypes}
        defaultViewport={viewport}
        fitView={!viewport}
        fitViewOptions={fitOptions}
        onInit={setFlow}
        onNodesChange={change}
        onNodeClick={(event, node) => {
          if (node.type === "area") onSelectArea(node.id.slice(5));
          else if (!event.shiftKey && !event.ctrlKey && !event.metaKey)
            onSelect([node.id]);
        }}
        onPaneClick={() => onSelect([])}
        onEdgeClick={(_, edge) => onEdge(edge.id)}
        onConnect={connect}
        onMoveEnd={(_, value) => onViewport(value)}
        nodesDraggable={editable}
        nodesConnectable={editable}
        edgesReconnectable={false}
        deleteKeyCode={null}
        selectionOnDrag={editable}
        panOnDrag={editable ? [1, 2] : true}
        minZoom={0.12}
        maxZoom={2.2}
        proOptions={{ hideAttribution: true }}
        onlyRenderVisibleElements={nodes.length > 200}
        ariaLabelConfig={{
          "controls.ariaLabel": "Масштаб и положение схемы",
          "controls.zoomIn.ariaLabel": "Приблизить",
          "controls.zoomOut.ariaLabel": "Отдалить",
          "controls.fitView.ariaLabel": "Вписать схему",
        }}
      >
        <Background gap={20} size={1.2} color="#bac3d5" />
        <MiniMap pannable zoomable ariaLabel="Миникарта схемы" />
        <Controls showInteractive={false} fitViewOptions={fitOptions} />
      </ReactFlow>
    </div>
  );
}
