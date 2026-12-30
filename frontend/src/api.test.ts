import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, api, requestKey } from "./api";
import {
  actorName,
  sizeOf,
  explain,
  fieldName,
  formatName,
  when,
} from "./format";

afterEach(() => vi.unstubAllGlobals());

describe("request contract", () => {
  it("ignores an old unauthorized response after a new login", async () => {
    const dispatchEvent = vi.fn();
    vi.stubGlobal("window", { dispatchEvent });
    let respond!: (response: Response) => void;
    const late = new Promise<Response>((resolve) => {
      respond = resolve;
    });
    vi.stubGlobal(
      "fetch",
      vi
        .fn()
        .mockReturnValueOnce(late)
        .mockResolvedValueOnce(Response.json({ csrf_token: "new" })),
    );
    const files = api.files("", new AbortController().signal);
    await api.login("viewer", "example-password");
    respond(Response.json({}, { status: 401 }));
    await expect(files).rejects.toMatchObject({ name: "AbortError" });
    expect(dispatchEvent).not.toHaveBeenCalled();
  });
  it("does not refresh the role from an abandoned request", async () => {
    const dispatchEvent = vi.fn();
    vi.stubGlobal("window", { dispatchEvent });
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(Response.json({}, { status: 403 })),
    );
    const c = new AbortController();
    const response = api.users(c.signal);
    c.abort();
    await expect(response).rejects.toMatchObject({ name: "AbortError" });
    expect(dispatchEvent).not.toHaveBeenCalled();
  });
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
  it("authenticates with a named account without credentials in the URL", async () => {
    const fetch = vi
      .fn()
      .mockResolvedValue(
        Response.json({ csrf_token: "csrf", user: { login: "viewer" } }),
      );
    vi.stubGlobal("fetch", fetch);
    await api.login("viewer", "example-password");
    const [url, options] = fetch.mock.calls[0]!;
    expect(url).toBe("/api/v1/auth/login");
    expect(options.cache).toBe("no-store");
    expect(JSON.parse(options.body)).toEqual({
      login: "viewer",
      password: "example-password",
    });
  });
  it("includes the session CSRF header for every account change", async () => {
    const fetch = vi
      .fn()
      .mockImplementation(() => Promise.resolve(Response.json({})));
    vi.stubGlobal("fetch", fetch);
    await api.createUser("csrf", {
      login: "user",
      password: "example-password",
      role: "viewer",
    });
    await api.updateUser("csrf", "user-id", { enabled: false });
    await api.changePassword("csrf", {
      current_password: "demo-current",
      new_password: "demo-new-password",
    });
    await api.createKey("csrf", { label: "example", days: 30 });
    await api.revokeKey("csrf", "key-id");
    expect(
      fetch.mock.calls.map(([url, options]) => [url, options.method]),
    ).toEqual([
      ["/api/v1/users", "POST"],
      ["/api/v1/users/user-id", "PATCH"],
      ["/api/v1/auth/password", "POST"],
      ["/api/v1/keys", "POST"],
      ["/api/v1/keys/key-id", "DELETE"],
    ]);
    for (const [, options] of fetch.mock.calls) {
      expect(options.headers["X-CSRF-Token"]).toBe("csrf");
      expect(options.headers.Authorization).toBeUndefined();
    }
  });
  it("pages upload events independently of runs", async () => {
    const fetch = vi
      .fn()
      .mockResolvedValue(Response.json({ items: [], next_cursor: null }));
    vi.stubGlobal("fetch", fetch);
    await api.uploads("file", "a+b", new AbortController().signal);
    expect(fetch.mock.calls[0]?.[0]).toBe(
      "/api/v1/files/file/uploads?limit=25&cursor=a%2Bb",
    );
  });
  it("explains whole-request rejection even without JSON", () => {
    expect(new ApiError(413).message).toContain("размер");
    expect(explain("file_too_large")).toContain("лимит");
  });
});

describe("file presentation", () => {
  it("does not attribute old records to the current account", () => {
    expect(actorName("legacy_unknown")).toBe("До перехода на учётные записи");
    expect(actorName("watcher")).toBe("Наблюдатель папки");
    expect(actorName("reviewer")).toBe("reviewer");
  });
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
