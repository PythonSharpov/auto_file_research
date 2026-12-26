import type { components } from "./schema";
import { request } from "./api";

export type Revision = components["schemas"]["Revision"];
export type Operation = components["schemas"]["Operation"];
export type Receipt = components["schemas"]["LibraryReceipt"];

export function separator(text: string) {
  return text.includes("\r\n") ? "\r\n" : text.includes("\r") ? "\r" : "\n";
}

export function sourceText(buffer: ArrayBuffer) {
  return new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(
    buffer,
  );
}

// Shared by the library and the future graph editor. Bind to the version ID.
export async function versions(section: string, signal: AbortSignal) {
  const items: Revision[] = [];
  let url = "/" + section;
  for (;;) {
    const page = await request<components["schemas"]["RevisionPage"]>(url, {
      signal,
    });
    items.push(...page.items);
    if (!page.next_cursor) return items;
    url = "/" + section + "?cursor=" + encodeURIComponent(page.next_cursor);
  }
}
export function filterVersions(
  list: Revision[],
  query: string,
  purpose: string,
) {
  return list.filter(
    (item) =>
      item.name
        .toLocaleLowerCase()
        .includes(query.trim().toLocaleLowerCase()) &&
      (!purpose || item.purpose === purpose),
  );
}
export function previousExample() {
  return JSON.stringify(
    [
      {
        activation_id: "step-1",
        artifact_id: "original",
        node_id: "first",
        instance_path: [],
        module_id: "demo",
        module_version: 1,
        kind: "json",
        value: { size: 3 },
      },
    ],
    null,
    2,
  );
}
