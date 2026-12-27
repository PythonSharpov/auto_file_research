import { ApiError, request, requestKey } from "./api";
import type { components } from "./schema";

type Schemas = components["schemas"];
export type GraphCategory = "graphs" | "groups";
export type GraphCard = Schemas["GraphCard"];
export type GraphDraft = Schemas["GraphDraft"];
export type GraphDocument = Schemas["GraphDocument"];
export type GraphIssue = Schemas["GraphIssue"];
export type GraphVersion = Schemas["GraphVersion"];
export type GraphVersionInfo = Schemas["GraphVersionInfo"];
export type GraphHit = Schemas["GraphHit"];
export type GraphStep = Schemas["GraphStep"];
export type GraphStepDetail = {
  step: GraphStep;
  artifacts: Schemas["GraphArtifact"][];
  snapshot: Schemas["GraphSnapshot"];
};
export type GraphPreview = Schemas["Preview"];
export type GraphSelection = { version_id: string } | { revision: number };

type Page<T> = { items: T[]; next_cursor: string | null };

export const documentPath = (category: GraphCategory, id: string) =>
  `/${category}/${encodeURIComponent(id)}`;

async function pages<T>(path: string, signal?: AbortSignal): Promise<T[]> {
  const items: T[] = [];
  let cursor = "";
  do {
    const query = new URLSearchParams({ limit: "100" });
    if (cursor) query.set("cursor", cursor);
    const page: Page<T> = await request(`${path}?${query}`, { signal });
    items.push(...page.items);
    cursor = page.next_cursor ?? "";
  } while (cursor);
  return items;
}

export const graphReads = {
  cards: (category: GraphCategory, signal?: AbortSignal) =>
    pages<GraphCard>(`/${category}`, signal),
  versions: (path: string, signal?: AbortSignal) =>
    pages<GraphVersionInfo>(`${path}/versions`, signal),
  card: (path: string, signal?: AbortSignal) =>
    request<GraphCard>(path, { signal }),
  draft: (path: string, signal?: AbortSignal) =>
    request<GraphDraft>(`${path}/draft`, { signal }),
  version: (path: string, id: string, signal?: AbortSignal) =>
    request<GraphVersion>(`${path}/versions/${encodeURIComponent(id)}`, {
      signal,
    }),
  find: (
    path: string,
    selection: GraphSelection,
    q: string,
    cursor: string,
    signal?: AbortSignal,
  ) => {
    const query = new URLSearchParams({ q, limit: "25" });
    if (cursor) query.set("cursor", cursor);
    for (const [key, value] of Object.entries(selection)) {
      query.set(key, String(value));
    }
    return request<Page<GraphHit>>(`${path}/find?${query}`, { signal });
  },
  preview: (id: string, cursor: string, signal?: AbortSignal) =>
    request<GraphPreview>(
      `/previews/${encodeURIComponent(id)}?limit=25${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`,
      { signal },
    ),
  step: (run: string, step: string, signal?: AbortSignal) =>
    request<GraphStepDetail>(
      `/runs/${encodeURIComponent(run)}/steps/${encodeURIComponent(step)}`,
      { signal },
    ),
};

export function graphWrites(csrf: string) {
  const pending = new Map<string, string>();
  async function write<T>(path: string, body: object, method = "POST") {
    const json = JSON.stringify(body);
    const operation = JSON.stringify([method, path, json]);
    const key = pending.get(operation) ?? requestKey();
    pending.set(operation, key);
    try {
      const result = await request<T>(path, {
        method,
        body: json,
        headers: {
          "Content-Type": "application/json",
          "X-CSRF-Token": csrf,
          "Idempotency-Key": key,
        },
      });
      pending.delete(operation);
      return result;
    } catch (cause) {
      if (cause instanceof ApiError && cause.status < 500) {
        pending.delete(operation);
      }
      throw cause;
    }
  }
  return {
    create: (
      category: GraphCategory,
      name: string,
      source?: { document: GraphDocument } | { from_version_id: string },
    ) => write<GraphDraft>(`/${category}`, { name, ...source }),
    save: (path: string, revision: number, document: GraphDocument) =>
      write<GraphDraft>(`${path}/draft`, { revision, document }, "PUT"),
    validate: (path: string, revision: number) =>
      write<{ valid: boolean; issues: GraphIssue[] }>(`${path}/validate`, {
        revision,
      }),
    publish: (path: string, revision: number) =>
      write<GraphVersionInfo>(`${path}/publish`, { revision }),
    activate: (path: string, version: string, expected: string | null) =>
      write<{ version_id: string }>(
        `${path}/versions/${encodeURIComponent(version)}/activate`,
        { expected_version_id: expected ?? "" },
      ),
    preview: (graph_id: string, revision: number, sha256: string) =>
      write<{ id: string }>(`/previews`, { graph_id, revision, sha256 }),
  };
}
