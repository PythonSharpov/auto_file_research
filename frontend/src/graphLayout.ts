import type { GraphDocument, GraphNode } from "./editorGraphModel";

const stepWidth = 174;
const horizontalGap = 74;
const verticalGap = 48;
type Rect = { x: number; y: number; width: number; height: number };
type Link = [string, string];

// Longest incoming path wins. Iterate, rather than recursing through a
// potentially long Default chain, and keep cyclic drafts editable.
function columns(ids: string[], links: Link[]) {
  const sources = new Map(ids.map((id) => [id, 0]));
  const targets = new Map(ids.map((id) => [id, [] as string[]]));
  for (const [from, to] of links) {
    if (!sources.has(from) || !sources.has(to)) continue;
    targets.get(from)!.push(to);
    sources.set(to, sources.get(to)! + 1);
  }
  const queue = ids.filter((id) => sources.get(id) === 0);
  const rank = new Map<string, number>();
  for (const id of queue) {
    const next = (rank.get(id) ?? 0) + 1;
    for (const to of targets.get(id)!) {
      rank.set(to, Math.max(rank.get(to) ?? 0, next));
      const remaining = sources.get(to)! - 1;
      sources.set(to, remaining);
      if (remaining === 0) queue.push(to);
    }
  }
  const result: string[][] = [];
  for (const id of ids) {
    (result[rank.get(id) ?? 0] ??= []).push(id);
  }
  return result;
}

function stack(boxes: Map<string, Rect>, links: Link[], inset: number) {
  let x = inset;
  let bottom = 0;
  for (const items of columns([...boxes.keys()], links)) {
    let y = inset ? 58 : 0;
    let width = 0;
    for (const id of items) {
      const box = boxes.get(id)!;
      box.x = x;
      box.y = y;
      width = Math.max(width, box.width);
      bottom = Math.max(bottom, y + box.height);
      y += box.height + verticalGap;
    }
    x += width + horizontalGap;
  }
  return {
    x: 0,
    y: 0,
    width: Math.max(260, x - horizontalGap + inset),
    height: Math.max(190, bottom + inset),
  };
}

// A node's position is relative to its area. First arrange each area's
// contents, then place the areas using their incoming and outgoing links.
export function arrangeGraph(
  document: GraphDocument,
  ports: (node: GraphNode) => string[],
): GraphDocument {
  const buckets = new Map(
    document.areas.map(({ id }) => [
      id,
      { boxes: new Map<string, Rect>(), links: [] as Link[] },
    ]),
  );
  const outer = new Map<string, Rect>();
  const root = { boxes: new Map<string, Rect>(), links: [] as Link[] };
  const membership = new Map<string, string>();
  for (const node of document.nodes) {
    const group = node.area_id && buckets.has(node.area_id) ? node.area_id : "";
    membership.set(node.id, group);
    const outputs = ports(node);
    const titleLines = Math.ceil((node.name || node.id).length / 15);
    const portLines = outputs.reduce(
      (count, label) => count + Math.max(1, Math.ceil(label.length / 16)),
      0,
    );
    (buckets.get(group) ?? root).boxes.set(node.id, {
      x: 0,
      y: 0,
      width: stepWidth,
      height: 68 + Math.min(titleLines, 3) * 21 + portLines * 21,
    });
  }
  const across: Link[] = [];
  for (const edge of document.edges) {
    const source = membership.get(edge.from_id);
    const target = membership.get(edge.to_id);
    if (source === undefined || target === undefined) continue;
    if (source === target)
      (buckets.get(source) ?? root).links.push([edge.from_id, edge.to_id]);
    else across.push([source, target]);
  }
  for (const [id, bucket] of buckets)
    outer.set(id, stack(bucket.boxes, bucket.links, 36));
  if (root.boxes.size) outer.set("", stack(root.boxes, root.links, 0));
  stack(outer, across, 0);
  return {
    ...document,
    areas: document.areas.map((area) => ({ ...area, ...outer.get(area.id)! })),
    nodes: document.nodes.map((node) => {
      const area = buckets.get(node.area_id ?? "");
      const box = (area ?? root).boxes.get(node.id)!;
      const offset = area ? undefined : outer.get("");
      return {
        ...node,
        x: box.x + (offset?.x ?? 0),
        y: box.y + (offset?.y ?? 0),
      };
    }),
  };
}

// Filling a gap after deletion must not reuse an occupied position.
export function nextStepPosition(doc: GraphDocument, areaId?: string) {
  const area = doc.areas.find((item) => item.id === areaId);
  const local = doc.nodes.filter(
    (node) => (node.area_id || undefined) === areaId,
  );
  const left = area ? 24 : 36;
  const stride = area ? 212 : 244;
  const count = area
    ? Math.max(1, Math.floor((area.width - left - stepWidth) / stride) + 1)
    : 4;
  const occupied = new Set<string>();
  for (const node of local) {
    // Manually positioned nodes may straddle two adjacent slots.
    const dx = (node.x ?? 0) - left;
    const dy = (node.y ?? 0) - 70;
    const first = Math.floor(dx / stride);
    const top = Math.floor(dy / 182);
    for (const col of [first, first + 1])
      for (const row of [top, top + 1])
        if (
          Math.abs(dx - col * stride) < stepWidth + 18 &&
          Math.abs(dy - row * 182) < 175
        )
          occupied.add(col + "/" + row);
  }
  for (let index = 0; ; ++index) {
    const col = index % count;
    const row = Math.floor(index / count);
    if (!occupied.has(col + "/" + row))
      return { x: left + stride * col, y: 70 + 182 * row };
  }
}
