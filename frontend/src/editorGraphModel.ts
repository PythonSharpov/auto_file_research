import { requestKey } from "./api";
import type { components } from "./schema";

type Schemas = components["schemas"];
export type GraphDocument = Schemas["GraphDocument"];
export type GraphNode = Schemas["GraphNode"];
export type GraphEdge = Schemas["GraphEdge"];
export type GraphArea = Schemas["GraphArea"];
export type GroupDocuments = Readonly<Record<string, GraphDocument>>;

export function nodePorts(
  node: GraphNode,
  moduleRoutes: readonly string[] = [],
  groupOutputs: readonly string[] = [],
): string[] {
  switch (node.kind) {
    case "Start":
    case "Jump":
    case "Merge":
      return ["Next"];
    case "YaraCondition":
      return ["Match", "Default", "Error"];
    case "PythonCondition":
      return ["Match", "Default", "Error", ...moduleRoutes];
    case "Action":
      return ["Next", "Error"];
    case "Group":
      return [...groupOutputs];
    default:
      return [];
  }
}

export function instanceKey(path: readonly string[], id: string): string {
  return JSON.stringify([...path, id]);
}

export function resolveInstance(
  root: GraphDocument,
  groups: GroupDocuments,
  path: readonly string[],
):
  | { document: GraphDocument; error?: never }
  | { document?: never; error: string } {
  const visited = new Set<string>();
  let document = root;
  for (const id of path) {
    const node = document.nodes.find((item) => item.id === id);
    if (node?.kind !== "Group" || !node.group_id || !groups[node.group_id]) {
      return { error: "Версия группы для этого вхождения не найдена." };
    }
    if (visited.has(node.group_id)) {
      return { error: "Вложенная группа ссылается на свою версию по циклу." };
    }
    visited.add(node.group_id);
    document = groups[node.group_id]!;
  }
  return { document };
}

function indexEdges(
  edges: readonly GraphEdge[],
  direction: "from_id" | "to_id",
) {
  const index = new Map<string, GraphEdge[]>();
  for (const edge of edges) {
    const id = edge[direction];
    const existing = index.get(id);
    if (existing) existing.push(edge);
    else index.set(id, [edge]);
  }
  return index;
}

function reach(
  startIds: readonly string[],
  edgesByNode: ReadonlyMap<string, readonly GraphEdge[]>,
  next: "from_id" | "to_id",
  follows: (edge: GraphEdge) => boolean = () => true,
): Set<string> {
  const visited = new Set<string>();
  const pending = [...startIds];
  while (pending.length) {
    const id = pending.pop()!;
    if (visited.has(id)) continue;
    visited.add(id);
    for (const edge of edgesByNode.get(id) ?? []) {
      if (follows(edge) && !visited.has(edge[next])) pending.push(edge[next]);
    }
  }
  return visited;
}

export function connectionIssue(
  document: GraphDocument,
  fromId: string,
  port: string,
  toId: string,
  allowedPorts?: readonly string[],
): string | undefined {
  const source = document.nodes.find((node) => node.id === fromId);
  const target = document.nodes.find((node) => node.id === toId);
  if (!source || !target) return "Выберите два существующих узла.";
  if (!(allowedPorts ?? nodePorts(source)).includes(port))
    return "У узла нет такого выхода.";
  if (target.kind === "Start" || document.entry_id === target.id) {
    return "У точки входа не может быть входящих рёбер.";
  }
  const existing = document.edges.find(
    (edge) => edge.from_id === fromId && edge.port === port,
  );
  if (existing?.to_id === toId) return;
  for (const table of document.ordered_sets) {
    const sourceRow = table.conditions.indexOf(fromId);
    const targetRow = table.conditions.indexOf(toId);
    if (
      (table.from_id === fromId && table.port === port) ||
      (sourceRow >= 0 && (port === "Default" || targetRow >= 0)) ||
      targetRow > 0
    ) {
      return "Измените переход в таблице условий.";
    }
  }
  const edges = document.edges.filter((edge) => edge !== existing);
  if (reach([toId], indexEdges(edges, "from_id"), "to_id").has(fromId)) {
    return "Этот переход образует цикл.";
  }
}

export function connectGraph(
  document: GraphDocument,
  fromId: string,
  port: string,
  toId: string,
  allowedPorts?: readonly string[],
): GraphDocument {
  const issue = connectionIssue(document, fromId, port, toId, allowedPorts);
  if (issue) throw new Error(issue);
  const existing = document.edges.find(
    (edge) => edge.from_id === fromId && edge.port === port,
  );
  if (existing?.to_id === toId) return document;
  const edges = existing
    ? document.edges.map((edge) =>
        edge === existing ? { ...edge, to_id: toId } : edge,
      )
    : [
        ...document.edges,
        { id: requestKey(), from_id: fromId, port, to_id: toId },
      ];
  return { ...document, edges };
}

export function disconnectGraph(
  document: GraphDocument,
  edgeId: string,
): GraphDocument {
  const edge = document.edges.find((item) => item.id === edgeId);
  if (!edge) return document;
  if (
    document.ordered_sets.some(
      (table) =>
        (table.from_id === edge.from_id && table.port === edge.port) ||
        (edge.port === "Default" && table.conditions.includes(edge.from_id)),
    )
  ) {
    throw new Error("Измените переход в таблице условий.");
  }
  return { ...document, edges: document.edges.filter((item) => item !== edge) };
}

export function removeNodes(
  document: GraphDocument,
  ids: Iterable<string>,
): GraphDocument {
  const removed = new Set(ids);
  return {
    ...document,
    entry_id: removed.has(document.entry_id ?? "")
      ? undefined
      : document.entry_id,
    starts: document.starts.filter((start) => !removed.has(start.id)),
    nodes: document.nodes.filter((node) => !removed.has(node.id)),
    edges: document.edges.filter(
      (edge) => !removed.has(edge.from_id) && !removed.has(edge.to_id),
    ),
    ordered_sets: document.ordered_sets.filter(
      (table) =>
        !removed.has(table.from_id) &&
        !removed.has(table.fallback_id) &&
        !table.conditions.some((id) => removed.has(id)),
    ),
  };
}

export function moveNodesToArea(
  document: GraphDocument,
  ids: Iterable<string>,
  areaId?: string,
): GraphDocument {
  const selected = new Set(ids);
  const areas = new Map(document.areas.map((area) => [area.id, area]));
  const target = areaId ? areas.get(areaId) : undefined;
  if (areaId && !target) throw new Error("Целевая область удалена.");
  return {
    ...document,
    nodes: document.nodes.map((node) => {
      if (!selected.has(node.id) || node.area_id === areaId) return node;
      const source = areas.get(node.area_id ?? "");
      return {
        ...node,
        area_id: areaId,
        x: (node.x ?? 0) + (source?.x ?? 0) - (target?.x ?? 0),
        y: (node.y ?? 0) + (source?.y ?? 0) - (target?.y ?? 0),
      };
    }),
  };
}

export function removeArea(
  document: GraphDocument,
  areaId: string,
): GraphDocument {
  const ids = document.nodes
    .filter((node) => node.area_id === areaId)
    .map((node) => node.id);
  return {
    ...moveNodesToArea(document, ids),
    areas: document.areas.filter((area) => area.id !== areaId),
  };
}

export function areaBoundary(document: GraphDocument, areaId: string) {
  const memberIds = new Set(
    document.nodes
      .filter((node) => node.area_id === areaId)
      .map((node) => node.id),
  );
  return {
    incoming: document.edges.filter(
      (edge) => !memberIds.has(edge.from_id) && memberIds.has(edge.to_id),
    ),
    outgoing: document.edges.filter(
      (edge) => memberIds.has(edge.from_id) && !memberIds.has(edge.to_id),
    ),
  };
}

export type HiddenCounts = {
  nodes: number;
  rules: number;
  conditions: number;
  actions: number;
};

function emptyCounts(): HiddenCounts {
  return { nodes: 0, rules: 0, conditions: 0, actions: 0 };
}

function addCounts(total: HiddenCounts, part: HiddenCounts) {
  total.nodes += part.nodes;
  total.rules += part.rules;
  total.conditions += part.conditions;
  total.actions += part.actions;
}

function countNode(counts: HiddenCounts, node: GraphNode) {
  counts.nodes++;
  if (node.kind === "Action") counts.actions++;
  if (node.kind === "YaraCondition" || node.kind === "PythonCondition")
    counts.conditions++;
  if (node.kind === "YaraCondition") counts.rules += node.rule_ids?.length ?? 0;
}

// Each version is counted once. Its cached count is added once per call, even
// when two different call nodes refer to the same published version.
function groupCounter(groups: GroupDocuments) {
  const counts = new Map<string, HiddenCounts>();
  return (versionId: string): HiddenCounts => {
    const root = groups[versionId];
    if (!root) return emptyCounts();
    const visited = new Set([versionId]);
    const stack = [
      { id: versionId, document: root, index: 0, total: emptyCounts() },
    ];
    while (stack.length > 0 && !counts.has(versionId)) {
      const frame = stack.at(-1)!;
      const node = frame.document.nodes[frame.index];
      if (!node) {
        counts.set(frame.id, frame.total);
        visited.delete(frame.id);
        stack.pop();
        continue;
      }
      const childId = node.kind === "Group" ? node.group_id : undefined;
      const child = childId ? groups[childId] : undefined;
      const cached = childId ? counts.get(childId) : undefined;
      if (childId && child && !cached && !visited.has(childId)) {
        visited.add(childId);
        stack.push({
          id: childId,
          document: child,
          index: 0,
          total: emptyCounts(),
        });
        continue;
      }
      countNode(frame.total, node);
      if (cached) addCounts(frame.total, cached);
      frame.index++;
    }
    return counts.get(versionId) ?? emptyCounts();
  };
}

export function branchVisibility(
  document: GraphDocument,
  path: readonly string[],
  folded: ReadonlySet<string>,
  groups: GroupDocuments = {},
) {
  const nodes = new Map(document.nodes.map((node) => [node.id, node]));
  const edges = document.edges.filter(
    (edge) => nodes.has(edge.from_id) && nodes.has(edge.to_id),
  );
  const unfolded = (edge: GraphEdge) => !folded.has(instanceKey(path, edge.id));
  const outgoing = indexEdges(edges, "from_id");
  const roots = document.entry_id
    ? [document.entry_id]
    : document.starts.map((start) => start.id);
  const allReached = reach(roots, outgoing, "to_id");
  // Keep unattached draft nodes editable. An existing root's arm is hidden
  // only when none of the currently open root paths reaches it.
  const visibleNodeIds = reach(roots, outgoing, "to_id", unfolded);
  for (const id of nodes.keys()) {
    if (!allReached.has(id)) visibleNodeIds.add(id);
  }
  const hiddenNodeIds = new Set(
    [...nodes.keys()].filter((id) => !visibleNodeIds.has(id)),
  );
  const visibleEdges = edges.filter(
    (edge) =>
      visibleNodeIds.has(edge.from_id) &&
      visibleNodeIds.has(edge.to_id) &&
      unfolded(edge),
  );
  const groupCounts = groupCounter(groups);
  const count = (ids: Iterable<string>) => {
    const total = emptyCounts();
    for (const id of ids) {
      const node = nodes.get(id);
      if (!node) continue;
      countNode(total, node);
      if (node.kind === "Group" && node.group_id)
        addCounts(total, groupCounts(node.group_id));
    }
    return total;
  };
  const hiddenByEdge = new Map<string, HiddenCounts>();
  const hiddenIdsBySource = new Map<string, Set<string>>();
  for (const edge of edges) {
    if (unfolded(edge) || !visibleNodeIds.has(edge.from_id)) continue;
    const hiddenBelow = hiddenNodeIds.has(edge.to_id)
      ? reach([edge.to_id], outgoing, "to_id", (link) =>
          hiddenNodeIds.has(link.to_id),
        )
      : [];
    hiddenByEdge.set(edge.id, count(hiddenBelow));
    const hiddenFromSource =
      hiddenIdsBySource.get(edge.from_id) ?? new Set<string>();
    for (const id of hiddenBelow) hiddenFromSource.add(id);
    hiddenIdsBySource.set(edge.from_id, hiddenFromSource);
  }
  return {
    visibleNodeIds,
    visibleEdges,
    hiddenNodeIds,
    hiddenByEdge,
    hiddenBySource: new Map(
      [...hiddenIdsBySource].map(([id, ids]) => [id, count(ids)]),
    ),
    hidden: count(hiddenNodeIds),
  };
}

export function groupContentCounts(
  document: GraphDocument,
  groups: GroupDocuments = {},
): HiddenCounts {
  const count = emptyCounts();
  const groupCounts = groupCounter(groups);
  for (const node of document.nodes) {
    countNode(count, node);
    if (node.kind === "Group" && node.group_id)
      addCounts(count, groupCounts(node.group_id));
  }
  return count;
}

export type GroupExtraction = {
  source: GraphDocument;
  group: GraphDocument;
  call: GraphNode;
  selected: ReadonlySet<string>;
  incoming: GraphEdge[];
  outgoing: { edge: GraphEdge; port: string }[];
};

export function planGroupExtraction(
  document: GraphDocument,
  selectedIds: Iterable<string>,
  name: string,
  entryId?: string,
): GroupExtraction {
  if (!name.trim()) throw new Error("Укажите название группы.");
  const selection = new Set(selectedIds);
  const chosen = document.nodes.filter((node) => selection.has(node.id));
  if (chosen.some((node) => node.kind === "Start")) {
    throw new Error("Оставьте Start во внешней схеме.");
  }
  // Terminal vertices stay outside the call. A Return added inside the call
  // preserves both that terminal vertex and its existing outcome or port.
  const nodes = chosen.filter(
    (node) => node.kind !== "End" && node.kind !== "Return",
  );
  if (nodes.length === 0) throw new Error("Выберите узлы для новой группы.");
  const selected = new Set(nodes.map((node) => node.id));
  const incoming = document.edges.filter(
    (edge) => !selected.has(edge.from_id) && selected.has(edge.to_id),
  );
  const internal = document.edges.filter(
    (edge) => selected.has(edge.from_id) && selected.has(edge.to_id),
  );
  const outgoing = document.edges
    .filter((edge) => selected.has(edge.from_id) && !selected.has(edge.to_id))
    .map((edge, index) => ({ edge, port: `out_${index + 1}` }));
  const withLocalInputs = new Set(internal.map((edge) => edge.to_id));
  const entries = nodes.filter((node) => !withLocalInputs.has(node.id));
  const entry = entries[0];
  if (
    !entry ||
    entries.length !== 1 ||
    (entryId && entryId !== entry.id) ||
    incoming.some((edge) => edge.to_id !== entry.id)
  ) {
    throw new Error(
      "Выделение должно иметь одну точку входа для всех внешних связей.",
    );
  }
  if (entry.kind === "Merge") {
    throw new Error(
      "Оставьте узел схождения на внешней схеме, чтобы сохранить его входы.",
    );
  }
  if (!outgoing.length || outgoing.length > 64) {
    throw new Error("Для группы нужно от 1 до 64 внешних выходов.");
  }
  const fromEntry = reach([entry.id], indexEdges(internal, "from_id"), "to_id");
  const toExit = reach(
    outgoing.map(({ edge }) => edge.from_id),
    indexEdges(internal, "to_id"),
    "from_id",
  );
  if (fromEntry.size !== selected.size || toExit.size !== selected.size) {
    throw new Error(
      "Каждый выбранный узел должен лежать на пути от входа к выходу группы.",
    );
  }
  const tables = document.ordered_sets.filter((table) => {
    const related = [table.from_id, ...table.conditions, table.fallback_id];
    const inside = related.filter((id) => selected.has(id)).length;
    if (inside && inside !== related.length) {
      throw new Error(
        "Таблица условий должна целиком находиться внутри или снаружи группы.",
      );
    }
    return inside > 0;
  });
  const returns = outgoing.map(({ edge, port }, index) => {
    const source = nodes.find((node) => node.id === edge.from_id)!;
    const terminal: GraphNode = {
      id: requestKey(),
      kind: "Return",
      name: port,
      port,
      area_id: source.area_id,
      x: (source.x ?? 0) + 230,
      y: (source.y ?? 0) + index * 64,
    };
    return { terminal, edge: { ...edge, to_id: terminal.id } };
  });
  const areaIds = new Set(nodes.map((node) => node.area_id));
  return {
    source: document,
    selected,
    incoming,
    outgoing,
    call: {
      id: requestKey(),
      name: name.trim(),
      kind: "Group",
      x: entry.x,
      y: entry.y,
      area_id: entry.area_id,
    },
    group: {
      schema_version: document.schema_version,
      graph_id: "",
      revision: 0,
      starts: [],
      entry_id: entry.id,
      outputs: outgoing.map(({ port }) => port),
      nodes: [...nodes, ...returns.map(({ terminal }) => terminal)],
      edges: [...internal, ...returns.map(({ edge }) => edge)],
      areas: document.areas.filter((area) => areaIds.has(area.id)),
      ordered_sets: tables,
    },
  };
}

export function replaceWithGroup(
  document: GraphDocument,
  plan: GroupExtraction,
  versionId: string,
): GraphDocument {
  if (!versionId) throw new Error("Выберите опубликованную версию группы.");
  if (document !== plan.source) {
    throw new Error(
      "Схема изменилась. Сформируйте предпросмотр группы заново.",
    );
  }
  const call = { ...plan.call, group_id: versionId };
  const ports = new Map(plan.outgoing.map(({ edge, port }) => [edge.id, port]));
  const edges: GraphEdge[] = [];
  for (const edge of document.edges) {
    const port = ports.get(edge.id);
    if (port) {
      edges.push({ ...edge, from_id: call.id, port });
    } else if (!plan.selected.has(edge.from_id)) {
      edges.push(
        plan.selected.has(edge.to_id) ? { ...edge, to_id: call.id } : edge,
      );
    }
  }
  return {
    ...document,
    entry_id: plan.selected.has(document.entry_id ?? "")
      ? call.id
      : document.entry_id,
    nodes: [
      ...document.nodes.filter((node) => !plan.selected.has(node.id)),
      call,
    ],
    edges,
    ordered_sets: document.ordered_sets.filter(
      (table) => !plan.group.ordered_sets.includes(table),
    ),
  };
}
