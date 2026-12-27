import { describe, expect, it } from "vitest";
import {
  appendCondition,
  conditionFallback,
  reorderCondition,
  rewireConditions,
} from "./orderedConditionsModel";
import type { components } from "./schema";

type Document = components["schemas"]["GraphDocument"];

function fixture(count = 2): Document {
  const rows = Array.from({ length: count }, (_, index) => `row-${index}`);
  return {
    graph_id: "example",
    schema_version: "Graph/v1",
    revision: 3,
    areas: [],
    starts: [{ id: "start", active: true }],
    nodes: [
      { id: "start", kind: "Start" },
      ...rows.map((id) => ({
        id,
        kind: "YaraCondition",
        policy: "ALL",
        rule_ids: ["a", "b"],
      })),
      { id: "fallback", kind: "End", outcome: "success" },
      { id: "match", kind: "End", outcome: "success" },
      { id: "error", kind: "End", outcome: "failure" },
    ],
    ordered_sets: [
      {
        id: "set",
        from_id: "start",
        port: "Next",
        conditions: rows,
        fallback_id: "fallback",
      },
    ],
    edges: [
      { id: "entry", from_id: "start", port: "Next", to_id: rows[0]! },
      ...rows.flatMap((id, index) => [
        {
          id: `${id}-next`,
          from_id: id,
          port: "Default",
          to_id: rows[index + 1] ?? "fallback",
        },
        { id: `${id}-match`, from_id: id, port: "Match", to_id: "match" },
        { id: `${id}-error`, from_id: id, port: "Error", to_id: "error" },
      ]),
    ],
  };
}

describe("ordered conditions", () => {
  it("E09 reorders existing rows and retains IDs, configuration, other ports and fallback", () => {
    const graph = fixture();
    const moved = reorderCondition(graph, "set", "row-1", 0);
    expect(moved.nodes).toBe(graph.nodes);
    expect(moved.ordered_sets[0]).toMatchObject({
      conditions: ["row-1", "row-0"],
      fallback_id: "fallback",
    });
    expect(moved.edges.find((edge) => edge.id === "entry")?.to_id).toBe(
      "row-1",
    );
    expect(moved.edges.find((edge) => edge.id === "row-1-next")?.to_id).toBe(
      "row-0",
    );
    expect(moved.edges.find((edge) => edge.id === "row-0-next")?.to_id).toBe(
      "fallback",
    );
    expect(
      moved.edges.filter(
        (edge) => edge.port === "Match" || edge.port === "Error",
      ),
    ).toEqual(
      graph.edges.filter(
        (edge) => edge.port === "Match" || edge.port === "Error",
      ),
    );
    expect(graph.ordered_sets[0]?.conditions).toEqual(["row-0", "row-1"]);
  });

  it("E09 rejects a move that would put an external edge in the middle", () => {
    const graph = fixture();
    graph.nodes.push({ id: "jump", kind: "Jump" });
    graph.edges.push({
      id: "external",
      from_id: "jump",
      port: "Next",
      to_id: "row-0",
    });
    expect(() => reorderCondition(graph, "set", "row-0", 1)).toThrow(
      "Середина таблицы имеет внешний вход.",
    );
    graph.edges[graph.edges.length - 1]!.to_id = "row-1";
    expect(() => reorderCondition(graph, "set", "row-0", 1)).toThrow(
      "Середина таблицы имеет внешний вход.",
    );
  });

  it("starts a table from a linked port and appends without dropping the existing destination", () => {
    const graph = fixture();
    graph.nodes = graph.nodes.filter((node) => !node.id.startsWith("row-"));
    graph.ordered_sets = [];
    graph.edges = [
      { id: "entry", from_id: "start", port: "Next", to_id: "fallback" },
    ];
    const first = appendCondition(
      graph,
      "start",
      "Next",
      "PythonCondition",
      "",
    );
    const second = appendCondition(first, "start", "Next", "YaraCondition", "");
    const set = second.ordered_sets[0]!;
    expect(set.fallback_id).toBe("fallback");
    expect(set.conditions).toHaveLength(2);
    expect(set.id).toBe(first.ordered_sets[0]?.id);
    expect(second.edges[0]).toMatchObject({
      id: "entry",
      to_id: set.conditions[0],
    });
    expect(second.edges[1]).toMatchObject({
      id: first.edges[1]?.id,
      from_id: set.conditions[0],
      to_id: set.conditions[1],
    });
    expect(second.edges[2]).toMatchObject({
      from_id: set.conditions[1],
      to_id: "fallback",
    });
  });

  it("E10 previews 1000 safe updates without changing the prior snapshot", () => {
    const graph = fixture(1000);
    const ordered = graph.ordered_sets[0]!.conditions;
    const targets = new Set([...ordered].reverse());
    const result = rewireConditions(graph, "set", targets, "Match", "fallback");
    expect(result.changes).toHaveLength(1000);
    expect(result.changes.at(-1)).toMatchObject({
      rowId: "row-999",
      priority: 1000,
      previousId: "match",
      targetId: "fallback",
    });
    expect(result.document.ordered_sets).toBe(graph.ordered_sets);
    expect(
      result.document.edges.find((edge) => edge.id === "row-999-match")?.to_id,
    ).toBe("fallback");
    expect(graph.edges.find((edge) => edge.id === "row-999-match")?.to_id).toBe(
      "match",
    );
  });

  it("rejects a fallback that would return to the parent through another area", () => {
    const graph = fixture();
    graph.nodes.push({ id: "before", kind: "Jump", area_id: "far" });
    graph.edges.push({
      id: "cycle",
      from_id: "before",
      port: "Next",
      to_id: "start",
    });
    // Inside a group or behind a condition, the parent can have incoming edges.
    graph.nodes[0]!.kind = "Jump";
    expect(() => conditionFallback(graph, "set", "before")).toThrow(
      "В схеме есть цикл.",
    );
  });
});
