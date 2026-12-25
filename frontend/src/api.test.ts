import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, api, requestKey } from "./api";
import { sizeOf, explain, fieldName, formatName, when } from "./format";

afterEach(() => vi.unstubAllGlobals());

describe("request contract", () => {
  it("encodes cursors without changing the route", async () => {
    const fetch = vi
      .fn()
      .mockResolvedValue(Response.json({ items: [], next_cursor: null }));
    vi.stubGlobal("fetch", fetch);
    const abort = new AbortController();
    await api.files("a &b?c", abort.signal);
    expect(fetch.mock.calls[0]?.[0]).toBe(
      "/api/v1/files?limit=25&cursor=a%20%26b%3Fc",
    );
    abort.abort();
    expect(fetch.mock.calls[0]?.[1].signal.aborted).toBe(true);
  });
  it("sends both operator CSRF and a stable operation key on retry", async () => {
    const fetch = vi
      .fn()
      .mockRejectedValueOnce(new TypeError())
      .mockResolvedValueOnce(Response.json({ run_id: "one" }, { status: 202 }));
    vi.stubGlobal("fetch", fetch);
    const key = requestKey();
    expect(key).toMatch(
      /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/,
    );
    expect(requestKey()).not.toBe(key);
    const repeat = () => api.reanalyze("abc", "csrf", key);
    await expect(repeat()).rejects.toThrow();
    await expect(repeat()).resolves.toEqual({ run_id: "one" });
    for (const [url, options] of fetch.mock.calls) {
      expect(url).toBe("/api/v1/files/abc/reanalyze");
      expect(options).toMatchObject({
        method: "POST",
        headers: { "X-CSRF-Token": "csrf", "Idempotency-Key": key },
      });
    }
  });
  it("surfaces API request IDs without exposing error details", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        Response.json(
          {
            message: "Недоступно",
            details: { path: "private" },
            request_id: "abc",
          },
          { status: 503 },
        ),
      ),
    );
    await expect(api.session()).rejects.toThrow("Недоступно · ID abc");
  });
  it("handles a body-less logout response", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(new Response(null, { status: 204 })),
    );
    await expect(api.logout("value")).resolves.toBeUndefined();
  });
  it("explains whole-request rejection even without JSON", () => {
    expect(new ApiError(413).message).toContain("размер");
    expect(explain("file_too_large")).toContain("лимит");
  });
});

describe("file presentation", () => {
  it("keeps empty and unknown samples distinct", () => {
    expect(formatName("EMPTY")).toBe("Пустой");
    expect(formatName("UNKNOWN")).toBe("Неизвестный");
    expect(when(null)).toBe("—");
  });
  it("uses binary size units", () => {
    expect(sizeOf(0)).toBe("0 Б");
    expect(sizeOf(1536)).toBe("1,5 КиБ");
    expect(sizeOf(1048576)).toBe("1 МиБ");
  });
  it("preserves new parser fields and diagnostic codes for future versions", () => {
    expect(fieldName("width")).toBe("Ширина");
    expect(fieldName("new_field")).toBe("new_field");
    expect(explain("new_code")).toBe("new_code");
  });
});
