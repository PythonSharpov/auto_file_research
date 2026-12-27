import { describe, expect, it } from "vitest";
import { chooseYaraEdge, yaraSourceFile } from "./yaraPathModel";

describe("YARA path export", () => {
  it("preserves the concrete instance when choosing a predecessor", () => {
    const resolved = [{ edge_id: "after", instance_path: [] }];
    const path = chooseYaraEdge(resolved, {
      edge_id: "same-local-edge",
      instance_path: ["second-group-call"],
      area_id: "analysis",
      from_id: "rule",
      port: "Default",
    });
    expect(path).toEqual([
      ...resolved,
      { edge_id: "same-local-edge", instance_path: ["second-group-call"] },
    ]);
    expect(resolved).toHaveLength(1);
  });

  it("downloads the backend text as UTF-8 including repeats, CRLF and spaces", async () => {
    const c = " rule C { condition: true }\r\n";
    const b = "rule B { condition: true }  ";
    const text = [c, b, c, "/* русский */\r\n"].join("\n\n");
    const bytes = new Uint8Array(await yaraSourceFile(text).arrayBuffer());
    expect(bytes).toEqual(new TextEncoder().encode(text));
  });
});
