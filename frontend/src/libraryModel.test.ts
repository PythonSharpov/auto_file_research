import { expect, it } from "vitest";
import { EditorState } from "@codemirror/state";
import {
  libraryRequest,
  separator,
  sourceText,
  previousExample,
} from "./libraryModel";

it("replays only an unacknowledged library write with identical input", () => {
  const draft = { name: "alpha", source: "sample" };
  const lost = libraryRequest("modules", draft);
  expect(libraryRequest("modules", { ...draft }, lost).key).toBe(lost.key);
  expect(libraryRequest("rules", draft, lost).key).not.toBe(lost.key);
  expect(
    libraryRequest("modules", { ...draft, source: "edited" }, lost).key,
  ).not.toBe(lost.key);
  expect(libraryRequest("modules", draft).key).not.toBe(lost.key);
});

it("keeps the original UTF-8 CRLF text on import and edit", () => {
  const src = "rule test {\r\n  condition: true\r\n}\r\n";
  const doc = sourceText(new TextEncoder().encode(src).buffer);
  const state = EditorState.create({
    doc,
    extensions: [EditorState.lineSeparator.of(separator(doc))],
  });
  expect(state.sliceDoc()).toBe(src);
  expect(
    state
      .update({ changes: { from: 5, to: 9, insert: "sample" } })
      .state.sliceDoc(),
  ).toBe(src.replace("test", "sample"));
});
it("rejects malformed UTF-8", () => {
  expect(() => sourceText(new Uint8Array([0xff]).buffer)).toThrow();
});
it("provides a typed previous value bound to an artifact", () => {
  expect(JSON.parse(previousExample())[0]).toMatchObject({
    artifact_id: "original",
    kind: "json",
    value: { size: 3 },
  });
});
