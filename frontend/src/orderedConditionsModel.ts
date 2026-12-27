import { requestKey } from "./api";
import type { components } from "./schema";

type Document = components["schemas"]["GraphDocument"];
type Edge = components["schemas"]["GraphEdge"];
type EdgeTarget = Omit<Edge, "id">;
type Node = components["schemas"]["GraphNode"];
type OrderedSet = components["schemas"]["OrderedSet"];

export type ConditionKind = "YaraCondition" | "PythonCondition";

export class OrderedConditionsError extends Error {
  constructor(
    message: string,
    readonly nodeId?: string,
    readonly edgeId?: string,
  ) {
    super(message);
  }
}

function key(nodeId: string, port: string) {
  return JSON.stringify([nodeId, port]);
}

function links(document: Document) {
  const outgoing = new Map<string, Edge[]>();
  const incoming = new Map<string, Edge[]>();
  for (const edge of document.edges) {
    const port = key(edge.from_id, edge.port);
    const outputs = outgoing.get(port) ?? [];
    outputs.push(edge);
    outgoing.set(port, outputs);
    const inputs = incoming.get(edge.to_id) ?? [];
    inputs.push(edge);
    incoming.set(edge.to_id, inputs);
  }
  return { outgoing, incoming };
}

function branch(set: OrderedSet, index: number) {
  return set.conditions[index + 1] ?? set.fallback_id;
}

function assertTarget(document: Document, id: string) {
  const node = document.nodes.find((node) => node.id === id);
  if (!node || node.kind === "Start" || document.entry_id === id) {
    throw new OrderedConditionsError("Выберите допустимый целевой узел.", id);
  }
}

function assertSet(document: Document, set: OrderedSet) {
  const { incoming, outgoing } = links(document);
  const nodes = new Map(document.nodes.map((node) => [node.id, node]));
  const list = new Set(set.conditions);
  const entry = outgoing.get(key(set.from_id, set.port)) ?? [];
  if (
    !nodes.has(set.from_id) ||
    list.size === 0 ||
    list.size !== set.conditions.length ||
    list.has(set.from_id) ||
    list.has(set.fallback_id) ||
    entry.length !== 1 ||
    entry[0]?.to_id !== set.conditions[0]
  ) {
    throw new OrderedConditionsError(
      "Проверьте начало таблицы и конечный Default.",
      set.from_id,
      entry[0]?.id,
    );
  }
  assertTarget(document, set.fallback_id);
  const otherRows = new Set(
    document.ordered_sets
      .filter((other) => other.id !== set.id)
      .flatMap((other) => other.conditions),
  );
  for (const [index, id] of set.conditions.entries()) {
    const kind = nodes.get(id)?.kind;
    if (
      otherRows.has(id) ||
      (kind !== "YaraCondition" && kind !== "PythonCondition")
    ) {
      throw new OrderedConditionsError(
        "Строке нужен отдельный узел условия.",
        id,
      );
    }
    const next = outgoing.get(key(id, "Default")) ?? [];
    if (next.length !== 1 || next[0]?.to_id !== branch(set, index)) {
      throw new OrderedConditionsError(
        "Исправьте переход Default в этой строке.",
        id,
        next[0]?.id,
      );
    }
    const inputs = incoming.get(id) ?? [];
    if (index > 0 && inputs.length !== 1) {
      const previous = set.conditions[index - 1];
      const external = inputs.find(
        (edge) => edge.from_id !== previous || edge.port !== "Default",
      );
      throw new OrderedConditionsError(
        "Середина таблицы имеет внешний вход.",
        id,
        external?.id,
      );
    }
    const crossed = inputs.find(
      (edge) => edge.port !== "Default" && list.has(edge.from_id),
    );
    if (crossed) {
      throw new OrderedConditionsError(
        "Между строками допустим только переход Default.",
        id,
        crossed.id,
      );
    }
  }
}

function assertAcyclic(document: Document) {
  const counts = new Map(document.nodes.map((node) => [node.id, 0]));
  const targets = new Map<string, string[]>();
  for (const edge of document.edges) {
    if (!counts.has(edge.from_id) || !counts.has(edge.to_id)) continue;
    counts.set(edge.to_id, (counts.get(edge.to_id) ?? 0) + 1);
    const outgoing = targets.get(edge.from_id) ?? [];
    outgoing.push(edge.to_id);
    targets.set(edge.from_id, outgoing);
  }
  const queue = [...counts]
    .filter(([, count]) => count === 0)
    .map(([id]) => id);
  for (let cursor = 0; cursor < queue.length; cursor++) {
    const id = queue[cursor]!;
    for (const target of targets.get(id) ?? []) {
      const count = (counts.get(target) ?? 0) - 1;
      counts.set(target, count);
      if (count === 0) queue.push(target);
    }
  }
  if (queue.length !== counts.size) {
    throw new OrderedConditionsError(
      "В схеме есть цикл. Проверьте переходы перед правкой таблицы.",
    );
  }
}

function writeEdges(document: Document, updates: EdgeTarget[]) {
  const replacements = new Map(
    updates.map((edge) => [key(edge.from_id, edge.port), edge]),
  );
  const edges = document.edges.map((edge) => {
    const port = key(edge.from_id, edge.port);
    const updated = replacements.get(port);
    if (!updated) return edge;
    replacements.delete(port);
    return edge.to_id === updated.to_id
      ? edge
      : { ...edge, to_id: updated.to_id };
  });
  return [
    ...edges,
    ...[...replacements.values()].map((edge) => ({
      ...edge,
      id: requestKey(),
    })),
  ];
}

function edgeTarget(fromId: string, port: string, toId: string): EdgeTarget {
  return { from_id: fromId, port, to_id: toId };
}

function applySet(document: Document, set: OrderedSet): Document {
  const edges = writeEdges(document, [
    edgeTarget(set.from_id, set.port, set.conditions[0]!),
    ...set.conditions.map((id, index) =>
      edgeTarget(id, "Default", branch(set, index)),
    ),
  ]);
  const exists = document.ordered_sets.some((other) => other.id === set.id);
  const orderedSets = exists
    ? document.ordered_sets.map((other) => (other.id === set.id ? set : other))
    : [...document.ordered_sets, set];
  const candidate = { ...document, edges, ordered_sets: orderedSets };
  assertSet(candidate, set);
  assertAcyclic(candidate);
  return candidate;
}

export function appendCondition(
  document: Document,
  parentId: string,
  port: string,
  kind: ConditionKind,
  fallbackId: string,
) {
  const parent = document.nodes.find((node) => node.id === parentId);
  if (!parent || !port)
    throw new OrderedConditionsError("Выберите выход родительского узла.");
  if (
    port === "Default" &&
    document.ordered_sets.some((set) => set.conditions.includes(parentId))
  ) {
    throw new OrderedConditionsError(
      "Этот Default уже входит в таблицу.",
      parentId,
    );
  }
  const existing = document.ordered_sets.find(
    (set) => set.from_id === parentId && set.port === port,
  );
  const attachedEdges = document.edges.filter(
    (edge) => edge.from_id === parentId && edge.port === port,
  );
  if (attachedEdges.length > 1) {
    throw new OrderedConditionsError(
      "У этого выхода несколько переходов.",
      parentId,
    );
  }
  const fallback =
    existing?.fallback_id ?? attachedEdges[0]?.to_id ?? fallbackId;
  assertTarget(document, fallback);
  if (existing) assertSet(document, existing);
  const previous =
    document.nodes.find((node) => node.id === existing?.conditions.at(-1)) ??
    parent;
  const id = requestKey();
  const node: Node = {
    id,
    kind,
    name: kind === "YaraCondition" ? "Условие YARA" : "Условие Python",
    area_id: previous.area_id,
    x: (previous.x ?? 0) + 240,
    y: previous.y ?? 0,
    ...(kind === "YaraCondition" ? { policy: "ANY", rule_ids: [] } : {}),
  };
  const set: OrderedSet = {
    id: existing?.id ?? requestKey(),
    from_id: parentId,
    port,
    conditions: [...(existing?.conditions ?? []), id],
    fallback_id: fallback,
  };
  return applySet({ ...document, nodes: [...document.nodes, node] }, set);
}

export function reorderCondition(
  document: Document,
  setId: string,
  rowId: string,
  position: number,
) {
  const set = document.ordered_sets.find((candidate) => candidate.id === setId);
  if (!set) throw new OrderedConditionsError("Таблица не найдена.");
  const from = set.conditions.indexOf(rowId);
  if (
    from < 0 ||
    !Number.isInteger(position) ||
    position < 0 ||
    position >= set.conditions.length
  ) {
    throw new OrderedConditionsError(
      "Выберите допустимую позицию строки.",
      rowId,
    );
  }
  if (from === position) return document;
  assertSet(document, set);
  const conditions = [...set.conditions];
  conditions.splice(from, 1);
  conditions.splice(position, 0, rowId);
  return applySet(document, { ...set, conditions });
}

export function conditionFallback(
  document: Document,
  setId: string,
  targetId: string,
) {
  const set = document.ordered_sets.find((candidate) => candidate.id === setId);
  if (!set) throw new OrderedConditionsError("Таблица не найдена.");
  assertSet(document, set);
  if (
    document.ordered_sets.some(
      (other) => other.conditions.indexOf(targetId) > 0,
    )
  ) {
    throw new OrderedConditionsError(
      "Нельзя добавлять внешний вход в середину таблицы.",
      targetId,
    );
  }
  return applySet(document, { ...set, fallback_id: targetId });
}

export function rewireConditions(
  document: Document,
  setId: string,
  rowIds: ReadonlySet<string>,
  port: string,
  targetId: string,
) {
  const set = document.ordered_sets.find((candidate) => candidate.id === setId);
  if (!set) throw new OrderedConditionsError("Таблица не найдена.");
  assertSet(document, set);
  assertTarget(document, targetId);
  if (!rowIds.size || port === "Default" || set.conditions.includes(targetId)) {
    throw new OrderedConditionsError(
      "Выберите строки и цель вне их таблицы.",
      targetId,
    );
  }
  if (
    document.ordered_sets.some(
      (other) => other.conditions.indexOf(targetId) > 0,
    )
  ) {
    throw new OrderedConditionsError(
      "Нельзя добавлять внешний вход в середину таблицы.",
      targetId,
    );
  }
  const { outgoing } = links(document);
  const order = new Map(set.conditions.map((id, index) => [id, index + 1]));
  const changes = [];
  for (const id of rowIds) {
    const priority = order.get(id);
    const existing = outgoing.get(key(id, port)) ?? [];
    if (
      !priority ||
      existing.length > 1 ||
      document.ordered_sets.some(
        (other) => other.from_id === id && other.port === port,
      )
    ) {
      throw new OrderedConditionsError(
        "Этот переход уже используется в схеме.",
        id,
      );
    }
    if (existing[0]?.to_id !== targetId) {
      changes.push({
        rowId: id,
        priority,
        previousId: existing[0]?.to_id,
        targetId,
      });
    }
  }
  changes.sort((a, b) => a.priority - b.priority);
  if (!changes.length) return { document, changes };
  const edges = writeEdges(
    document,
    changes.map(({ rowId }) => edgeTarget(rowId, port, targetId)),
  );
  const candidate = { ...document, edges };
  assertAcyclic(candidate);
  return { document: candidate, changes };
}
