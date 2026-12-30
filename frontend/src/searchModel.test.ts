import { afterEach, describe, expect, it, vi } from "vitest";
import { hitLink, searchInput, searchPost, searchRoute } from "./searchModel";

const sha256 = "d".repeat(64);
const id = "445552f4-b82c-41d9-af1a-c218595b02d3";

function form(values: Record<string, string>) {
  const data = new FormData();
  for (const [key, value] of Object.entries(values)) data.set(key, value);
  return data;
}

afterEach(() => vi.unstubAllGlobals());

describe("archive search requests", () => {
  it("explains truncated hashes and backwards ranges before sending a request", () => {
    expect(() => searchInput(form({ hash: sha256.slice(0, 12) }))).toThrow(
      "полный",
    );
    const md5 = "A".repeat(32);
    expect(searchInput(form({ hash: md5 })).body).toEqual({ hash: md5 });
    expect(() =>
      searchInput(form({ min_size: "1", max_size: "0" }), "files"),
    ).toThrow("размер");
    expect(() =>
      searchInput(
        form({
          checked_from: "2026-03-01T22:00",
          checked_to: "2026-03-01T22:00",
        }),
        "scans",
      ),
    ).toThrow("интервала");
  });
  it("uses only the complete trimmed hash on the hash tab", () => {
    expect(
      searchInput(
        form({ hash: "  " + sha256 + "\n", mode: "fuzzy", query: "old" }),
      ),
    ).toEqual({
      url: "/search/hashes",
      body: { hash: sha256 },
    });
  });
  it("keeps all structural filters on the same event, including zero and UTC boundaries", () => {
    const input = searchInput(
      form({
        min_size: "0",
        actor_id: id,
        channel: "watcher",
        uploaded_from: "2026-03-01T22:00",
        uploaded_to: "2026-03-02T00:00",
        mode: "fuzzy",
        field: "name",
        module_id: id,
      }),
      "uploads",
    );
    expect(input.body).toEqual({
      scope: "uploads",
      filters: {
        min_size: 0,
        actor_id: id,
        channel: "watcher",
        uploaded_from: "2026-03-01T22:00:00.000Z",
        uploaded_to: "2026-03-02T00:00:00.000Z",
      },
    });
  });
  it("keeps initiator, uploader and archive scan author distinct", () => {
    const archive = {
      actor_id: id,
      author_id: "7b202402-c444-4a2d-b1ef-5a864b9cbb04",
      outcome: "match",
    };
    const combined = {
      ...archive,
      requested_by: "65f9e00e-adde-4736-99a8-771fc24c9356",
    };
    expect(searchInput(form(archive), "scans").body).toEqual({
      scope: "scans",
      filters: archive,
    });
    expect(() => searchInput(form(combined), "scans")).toThrow(
      "автора архивной проверки",
    );
    expect(searchInput(form(combined), "actions").body).toEqual({
      scope: "actions",
      filters: { requested_by: combined.requested_by, actor_id: id },
    });
  });
  it("rejects empty requests and suggests literal search for short fuzzy strings", () => {
    expect(() => searchInput(form({ query: "  " }), "files")).toThrow("фильтр");
    expect(() =>
      searchInput(form({ query: "к%_1", mode: "fuzzy" }), "files"),
    ).toThrow("Подстрока");
    expect(
      searchInput(
        form({ query: "ко1", mode: "fuzzy", threshold: "0" }),
        "files",
      ).body,
    ).toMatchObject({ threshold: 0 });
  });
  it("sends untrusted text only as JSON and propagates abort", async () => {
    const fetch = vi.fn().mockResolvedValue(Response.json({ items: [] }));
    vi.stubGlobal("fetch", fetch);
    const signal = new AbortController();
    const query = " <img src=x>%_\\ ";
    const { url, body } = searchInput(
      form({ query, field: "result", mode: "literal", threshold: "1" }),
      "actions",
    );
    await searchPost(url, "csrf", body, signal.signal);
    signal.abort();
    const [path, opts] = fetch.mock.calls[0]!;
    expect(path).toBe("/api/v1/search/query");
    expect(opts.signal.aborted).toBe(true);
    expect(opts.headers["X-CSRF-Token"]).toBe("csrf");
    expect(JSON.parse(opts.body)).toEqual({
      scope: "actions",
      filters: {},
      query,
      field: "result",
      mode: "literal",
    });
  });
  it("keeps the rule out of URLs and preserves the caller's key", async () => {
    const fetch = vi
      .fn()
      .mockResolvedValue(Response.json({ job_id: id }, { status: 202 }));
    vi.stubGlobal("fetch", fetch);
    const source = "rule inert { condition: false }";
    await searchPost(
      "/search/yara",
      "csrf",
      { source },
      new AbortController().signal,
      id,
    );
    const [path, opts] = fetch.mock.calls[0]!;
    expect(path).toBe("/api/v1/search/yara");
    expect(opts.headers["Idempotency-Key"]).toBe(id);
    expect(JSON.parse(opts.body)).toEqual({ source });
  });
});

describe("links to exact sources", () => {
  it("links to the correct occurrence of an upload or step", () => {
    expect(hitLink({ sha256, batch_id: id, position: 0 })).toBe(
      "#/files/" + sha256 + "?batch=" + id + "&position=0&from=search",
    );
    const a = hitLink({ sha256, run_id: id, activation_id: "step1" });
    const b = hitLink({ sha256, run_id: id, activation_id: "step2" });
    expect(a).toContain("?run=" + id + "&step=step1");
    expect(a).not.toBe(b);
  });
  it("round-trips an archive scan and the selected original on reload", () => {
    const link = hitLink({ sha256, job_id: id });
    expect(searchRoute(link)).toEqual({ tab: "yara", job: id, sha: sha256 });
    expect(searchRoute("#/search/yara/../bad")).toBeUndefined();
    expect(searchRoute("#/search?query=text")).toBeUndefined();
  });
});
