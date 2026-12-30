import { describe, expect, it } from "vitest";
import { arrangeGraph, nextStepPosition } from "./graphLayout";
import {
  areaBoundary,
  branchVisibility,
  connectGraph,
  connectionIssue,
  disconnectGraph,
  groupContentCounts,
  instanceKey,
  moveNodesToArea,
  nodePorts,
  planGroupExtraction,
  removeArea,
  replaceWithGroup,
  resolveInstance,
  type GraphDocument,
  type GraphEdge,
  type GraphNode,
} from "./editorGraphModel";

function node(
  id: string,
  kind: string,
  fields: Partial<GraphNode> = {},
): GraphNode {
  return { id, kind, ...fields };
}

function edge(
  id: string,
  from_id: string,
  to_id: string,
  port = "Next",
): GraphEdge {
  return { id, from_id, port, to_id };
}

function graph(
  nodes: GraphNode[],
  edges: GraphEdge[],
  fields: Partial<GraphDocument> = {},
): GraphDocument {
  return {
    graph_id: "example",
    revision: 3,
    schema_version: "Graph/v1",
    areas: [],
    ordered_sets: [],
    starts: nodes
      .filter((item) => item.kind === "Start")
      .map((item) => ({ id: item.id, active: true })),
    nodes,
    edges,
    ...fields,
  };
}

describe("graph layout", () => {
  it("orders the flow inside each area without changing the saved route or IDs", () => {
    const doc = graph(
      [
        node("end", "End", { area_id: "b" }),
        node("gate", "YaraCondition", { area_id: "a" }),
        node("root", "Start", { area_id: "a" }),
        node("bad", "End", { area_id: "a" }),
        node("skip", "End", { area_id: "a" }),
      ],
      [
        edge("s", "root", "gate"),
        edge("m", "gate", "end", "Match"),
        edge("d", "gate", "skip", "Default"),
        edge("e", "gate", "bad", "Error"),
      ],
      {
        areas: ["a", "b"].map((id) => ({
          id,
          name: id,
          x: 0,
          y: 0,
          width: 440,
          height: 350,
        })),
      },
    );
    const placed = arrangeGraph(doc, nodePorts);
    expect(placed.edges).toBe(doc.edges);
    expect(placed.starts).toBe(doc.starts);
    expect(placed.nodes.map((n) => n.id)).toEqual(doc.nodes.map((n) => n.id));
    const [a, b] = placed.areas;
    expect(b!.x).toBeGreaterThan(a!.x + a!.width);
    const [, gate, root, bad, skip] = placed.nodes;
    expect(gate!.x!).toBeGreaterThan(root!.x! + 174);
    expect(skip!.y!).toBeGreaterThan(bad!.y! + 60);
    expect(doc.nodes[1]!.x).toBeUndefined();
    expect(arrangeGraph(placed, nodePorts)).toEqual(placed);
  });

  it("does not reuse a filled slot after deleting an earlier node or adding another area", () => {
    const doc = graph(
      [
        node("a", "End", { x: 280, y: 70 }),
        node("b", "End", { area_id: "box", x: 24, y: 70 }),
      ],
      [],
      {
        areas: [
          { id: "box", name: "Box", x: 0, y: 0, width: 440, height: 350 },
        ],
      },
    );
    expect(nextStepPosition(doc)).toEqual({ x: 36, y: 70 });
    expect(nextStepPosition(doc, "box")).toEqual({ x: 236, y: 70 });
  });
});

describe("typed graph connections", () => {
  it("reconnects a port with the original edge ID across areas and refuses cycles or inputs to Start", () => {
    const document = graph(
      [
        node("root", "Start"),
        node("jump", "Jump", { area_id: "a" }),
        node("merge", "Merge", { area_id: "b" }),
        node("finish", "End"),
      ],
      [edge("first", "root", "jump"), edge("route", "jump", "merge")],
    );
    expect(connectionIssue(document, "jump", "Next", "root")).toMatch(/вход/);
    expect(connectionIssue(document, "merge", "Next", "jump")).toMatch(/цикл/);
    expect(connectionIssue(document, "jump", "Error", "finish")).toMatch(
      /выход/,
    );
    expect(connectGraph(document, "jump", "Next", "finish").edges).toEqual([
      edge("first", "root", "jump"),
      edge("route", "jump", "finish"),
    ]);
    expect(document.edges[1]?.to_id).toBe("merge");
  });

  it("uses named ports and protects ordered table edges", () => {
    const document = graph(
      [
        node("root", "Start"),
        node("a", "PythonCondition"),
        node("b", "YaraCondition"),
        node("merge", "Merge"),
      ],
      [edge("entry", "root", "a"), edge("default-a", "a", "b", "Default")],
      {
        ordered_sets: [
          {
            id: "cases",
            from_id: "root",
            port: "Next",
            conditions: ["a", "b"],
            fallback_id: "merge",
          },
        ],
      },
    );
    const ports = nodePorts(document.nodes[1]!, ["custom"]);
    expect(ports).toEqual(["Match", "Default", "Error", "custom"]);
    expect(connectionIssue(document, "merge", "Next", "b")).toMatch(/таблиц/);
    expect(connectionIssue(document, "a", "custom", "b", ports)).toMatch(
      /таблиц/,
    );
    expect(
      connectionIssue(document, "a", "custom", "merge", ports),
    ).toBeUndefined();
    expect(() => disconnectGraph(document, "default-a")).toThrow(/таблиц/);
  });
});

describe("areas and branch folding", () => {
  it("moves nodes between local coordinate spaces without changing links", () => {
    const document = graph(
      [
        node("jump", "Jump", { area_id: "a", x: 25, y: 30 }),
        node("target", "End", { area_id: "b", x: 10, y: 20 }),
      ],
      [edge("to-target", "jump", "target")],
      {
        areas: [
          { id: "a", name: "Одна", x: 100, y: 300, width: 400, height: 300 },
          { id: "b", name: "Две", x: 200, y: 300, width: 400, height: 300 },
        ],
      },
    );
    expect(areaBoundary(document, "b").incoming.map((link) => link.id)).toEqual(
      ["to-target"],
    );
    const moved = moveNodesToArea(document, ["jump"], "b");
    expect(moved.nodes[0]).toMatchObject({ area_id: "b", x: -75, y: 30 });
    expect(areaBoundary(moved, "b")).toEqual({ incoming: [], outgoing: [] });
    const ungrouped = removeArea(moved, "b");
    expect(ungrouped.nodes[0]).toMatchObject({ x: 125, y: 330 });
    expect(ungrouped.nodes[0]?.area_id).toBeUndefined();
    expect(ungrouped.edges).toBe(document.edges);
  });

  it("keeps a shared tail open from either start and counts hidden nodes once", () => {
    const document = graph(
      [
        node("first", "Start"),
        node("second", "Start"),
        node("one", "YaraCondition", { rule_ids: ["a", "b"] }),
        node("two", "Action"),
        node("shared", "PythonCondition"),
        node("finish", "End"),
        node("unattached", "Jump"),
      ],
      [
        edge("first-route", "first", "one"),
        edge("second-route", "second", "two"),
        edge("join-one", "one", "shared", "Match"),
        edge("join-two", "two", "shared"),
        edge("tail", "shared", "finish", "Default"),
        edge("pending", "unattached", "shared"),
      ],
    );
    const path = ["call"];
    const first = instanceKey(path, "first-route");
    const second = instanceKey(path, "second-route");
    const descendant = instanceKey(path, "join-one");
    const single = branchVisibility(
      document,
      path,
      new Set([first, descendant]),
    );
    expect(single.visibleNodeIds.has("shared")).toBe(true);
    expect(single.hiddenByEdge.get("first-route")).toEqual({
      nodes: 1,
      rules: 2,
      conditions: 1,
      actions: 0,
    });
    expect(single.hiddenByEdge.has("join-one")).toBe(false);

    const both = branchVisibility(
      document,
      path,
      new Set([first, second, descendant]),
    );
    expect(both.visibleNodeIds.has("shared")).toBe(false);
    expect(both.hidden).toEqual({
      nodes: 4,
      rules: 2,
      conditions: 2,
      actions: 1,
    });
    expect(both.visibleNodeIds.has("unattached")).toBe(true);

    const reopened = branchVisibility(document, path, new Set([second]));
    expect(reopened.visibleNodeIds.has("shared")).toBe(true);
    expect(reopened.hidden).toEqual({
      nodes: 1,
      rules: 0,
      conditions: 0,
      actions: 1,
    });
    expect(
      branchVisibility(document, ["other-call"], new Set([first, second]))
        .hidden.nodes,
    ).toBe(0);
  });
});

it("counts a common hidden tail once per source with two folded exits", () => {
  const document = graph(
    [node("root", "Start"), node("scan", "YaraCondition"), node("tail", "End")],
    [
      edge("first", "root", "scan"),
      edge("match", "scan", "tail", "Match"),
      edge("default", "scan", "tail", "Default"),
    ],
  );
  const folded = new Set([
    instanceKey([], "match"),
    instanceKey([], "default"),
  ]);
  const visibility = branchVisibility(document, [], folded);
  expect(visibility.hiddenByEdge.get("match")?.nodes).toBe(1);
  expect(visibility.hiddenByEdge.get("default")?.nodes).toBe(1);
  expect(visibility.hiddenBySource.get("scan")?.nodes).toBe(1);
});

describe("group extraction and instances", () => {
  it("preserves boundary edge IDs and outcomes while moving one range into a pinned group", () => {
    const document = graph(
      [
        node("root", "Start"),
        node("extract", "Action", { x: 5, y: 30 }),
        node("done", "End", { outcome: "success" }),
        node("error", "End", { outcome: "failure" }),
      ],
      [
        edge("entry", "root", "extract"),
        edge("ok", "extract", "done"),
        edge("fail", "extract", "error", "Error"),
      ],
    );
    const plan = planGroupExtraction(
      document,
      ["extract", "done"],
      "Извлечение",
    );
    expect(plan.group.entry_id).toBe("extract");
    expect(plan.group.outputs).toEqual(["out_1", "out_2"]);
    expect(plan.group.nodes.map((item) => item.kind)).toEqual([
      "Action",
      "Return",
      "Return",
    ]);
    expect(plan.group.edges.map((item) => item.id)).toEqual(["ok", "fail"]);
    expect(plan.incoming.map((item) => item.id)).toEqual(["entry"]);
    const updated = replaceWithGroup(document, plan, "pinned-version");
    expect(updated.nodes).toContainEqual({
      ...plan.call,
      group_id: "pinned-version",
    });
    expect(updated.nodes).toContainEqual(
      node("done", "End", { outcome: "success" }),
    );
    expect(updated.edges).toEqual([
      edge("entry", "root", plan.call.id),
      edge("ok", plan.call.id, "done", "out_1"),
      edge("fail", plan.call.id, "error", "out_2"),
    ]);
    expect(() =>
      replaceWithGroup({ ...document }, plan, "pinned-version"),
    ).toThrow(/изменилась/);
  });

  it("rejects selection when different nodes receive external links", () => {
    const document = graph(
      [
        node("root", "Start"),
        node("other", "Start"),
        node("a", "Action"),
        node("b", "Action"),
        node("done", "End"),
      ],
      [
        edge("entry", "root", "a"),
        edge("extra", "other", "b"),
        edge("inside", "a", "b"),
        edge("exit", "b", "done"),
      ],
    );
    expect(() => planGroupExtraction(document, ["a", "b"], "Секция")).toThrow(
      /точку входа/,
    );
  });

  it("counts two occurrences independently and detects a recursive version without a depth limit", () => {
    const leaf = graph(
      [node("rule", "YaraCondition", { rule_ids: ["demo"] })],
      [],
    );
    const root = graph(
      [
        node("call-a", "Group", { group_id: "one" }),
        node("call-b", "Group", { group_id: "one" }),
      ],
      [],
    );
    expect(groupContentCounts(root, { one: leaf })).toEqual({
      nodes: 4,
      rules: 2,
      conditions: 2,
      actions: 0,
    });
    expect(resolveInstance(root, { one: leaf }, ["call-b"]).document).toBe(
      leaf,
    );
    const groups: Record<string, GraphDocument> = { "258": leaf };
    for (let index = 257; index >= 0; index--) {
      groups[String(index)] = graph(
        [node("nested", "Group", { group_id: String(index + 1) })],
        [],
      );
    }
    expect(
      resolveInstance(groups["0"]!, groups, Array<string>(258).fill("nested"))
        .document,
    ).toBe(leaf);
    const cycle = { one: root };
    expect(resolveInstance(root, cycle, ["call-a", "call-b"]).error).toMatch(
      /цикл/,
    );
    expect(instanceKey(["call", "a,b"], "x")).not.toBe(
      instanceKey(["call,a", "b"], "x"),
    );
  });
});
