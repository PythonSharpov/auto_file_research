import type { components, paths } from "./schema";

type JSONBody<R> = R extends { content: { "application/json": infer T } }
  ? T
  : never;
type Get<P extends keyof paths> = paths[P] extends {
  get: { responses: { 200: infer R } };
}
  ? JSONBody<R>
  : never;
type Post<P extends keyof paths> = paths[P] extends {
  post: { responses: infer R };
}
  ? JSONBody<R[keyof R & (200 | 201 | 202)]>
  : never;

export type FilePage = Get<"/api/v1/files">;
export type ArchiveFile = FilePage["items"][number];
export type RunPage = Get<"/api/v1/files/{sha256}/runs">;
export type Run = RunPage["items"][number];
export type Services = Get<"/api/v1/status">;
export type Batch = Post<"/api/v1/files">;
export type Session = Get<"/api/v1/auth/session">;
export type User = Session["user"];
export type UserChanges = components["schemas"]["UpdateUser"];
export type PersonalKey = Get<"/api/v1/keys">["items"][number];
export type UploadItem = Get<"/api/v1/files/{sha256}/uploads">["items"][number];

const root = "/api/v1";
// Requests from a previous login may finish after a new session has opened.
let sessionGeneration = 0;

function assertCurrent(signal: AbortSignal, generation: number) {
  signal.throwIfAborted();
  if (generation !== sessionGeneration)
    throw new DOMException("Session changed", "AbortError");
}
const networkMessage =
  "Нет ответа от сервера. Проверьте соединение и повторите запрос.";

export class ApiError extends Error {
  readonly status: number;
  constructor(
    status: number,
    body?: { message?: string; request_id?: string } | null,
  ) {
    const fallback: Record<number, string> = {
      401: "Проверьте логин и пароль.",
      403: "Доступ запрещён. Попробуйте войти снова.",
      404: "Запись не найдена.",
      409: "Запрос конфликтует с предыдущей операцией.",
      413: "Превышен размер одной загрузки. Отправьте файлы небольшими группами.",
      422: "Проверьте отправленные данные.",
      429: "Слишком много попыток. Попробуйте позже.",
    };
    const message = body?.message || fallback[status] || networkMessage;
    super(body?.request_id ? message + " · ID " + body.request_id : message);
    this.status = status;
  }
}

function failure(status: number, url: string, body: unknown) {
  if (status === 401 && !url.startsWith("/auth/"))
    window.dispatchEvent(new Event("afr:expired"));
  if (
    (status === 403 || status === 401) &&
    url !== "/auth/session" &&
    url !== "/auth/login"
  )
    window.dispatchEvent(new Event("afr:refresh-session"));
  return new ApiError(status, typeof body === "object" ? body : null);
}

export function messageOf(cause: unknown) {
  return cause instanceof ApiError ? cause.message : networkMessage;
}

// crypto.randomUUID is unavailable on the isolated HTTP host used by Compose tests.
export function requestKey() {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  bytes[6] = ((bytes[6] ?? 0) & 15) | 64;
  bytes[8] = ((bytes[8] ?? 0) & 63) | 128;
  return Array.from(
    bytes,
    (n, i) =>
      ([4, 6, 8, 10].includes(i) ? "-" : "") + n.toString(16).padStart(2, "0"),
  ).join("");
}

export async function request<T>(
  url: string,
  options: RequestInit = {},
): Promise<T> {
  const timeout = AbortSignal.timeout(30000);
  const generation = sessionGeneration;
  const signal = options.signal
    ? AbortSignal.any([options.signal, timeout])
    : timeout;
  const response = await fetch(root + url, {
    ...options,
    cache: "no-store",
    signal,
  });
  if (!response.ok) {
    const body = await response.json().catch(() => null);
    assertCurrent(signal, generation);
    throw failure(response.status, url, body);
  }
  const result = response.status === 204 ? undefined : await response.json();
  assertCurrent(signal, generation);
  if (
    url === "/auth/login" ||
    url === "/auth/logout" ||
    url === "/auth/password"
  )
    sessionGeneration++;
  return result as T;
}

function post<T>(url: string, csrf: string, key?: string) {
  return request<T>(url, {
    method: "POST",
    headers: {
      "X-CSRF-Token": csrf,
      ...(key ? { "Idempotency-Key": key } : {}),
    },
  });
}

function write<T>(url: string, csrf: string, body: object, method = "POST") {
  return request<T>(url, {
    method,
    headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
    body: JSON.stringify(body),
  });
}

export const api = {
  session: (signal?: AbortSignal) =>
    request<Session>("/auth/session", { signal }),
  login(login: string, password: string) {
    return request<Session>("/auth/login", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ login, password }),
    });
  },
  logout: (csrf: string) => post<void>("/auth/logout", csrf),
  changePassword: (
    csrf: string,
    body: components["schemas"]["PasswordChange"],
  ) => write<void>("/auth/password", csrf, body),
  users: (signal: AbortSignal) =>
    request<Get<"/api/v1/users">>("/users", { signal }),
  createUser: (csrf: string, body: components["schemas"]["CreateUser"]) =>
    write<User>("/users", csrf, body),
  updateUser: (csrf: string, id: string, body: UserChanges) =>
    write<User>("/users/" + id, csrf, body, "PATCH"),
  keys: (signal: AbortSignal) =>
    request<Get<"/api/v1/keys">>("/keys", { signal }),
  createKey: (csrf: string, body: components["schemas"]["CreateKey"]) =>
    write<Post<"/api/v1/keys">>("/keys", csrf, body),
  revokeKey: (csrf: string, id: string) =>
    request<void>("/keys/" + id, {
      method: "DELETE",
      headers: { "X-CSRF-Token": csrf },
    }),
  status: (signal: AbortSignal) => request<Services>("/status", { signal }),
  files: (cursor: string, signal: AbortSignal) =>
    request<FilePage>("/files" + pageQuery(cursor), { signal }),
  file: (sha: string, signal: AbortSignal) =>
    request<Get<"/api/v1/files/{sha256}">>("/files/" + sha, { signal }),
  runs: (sha: string, cursor: string, signal: AbortSignal) =>
    request<RunPage>("/files/" + sha + "/runs" + pageQuery(cursor), { signal }),
  uploads: (sha: string, cursor: string, signal: AbortSignal) =>
    request<Get<"/api/v1/files/{sha256}/uploads">>(
      "/files/" + sha + "/uploads" + pageQuery(cursor),
      { signal },
    ),
  reanalyze: (sha: string, csrf: string, key: string) =>
    post<Post<"/api/v1/files/{sha256}/reanalyze">>(
      "/files/" + sha + "/reanalyze",
      csrf,
      key,
    ),
};

function pageQuery(cursor: string) {
  return "?limit=25" + (cursor ? "&cursor=" + encodeURIComponent(cursor) : "");
}

export function upload(
  files: File[],
  csrf: string,
  key: string,
  onProgress: (percent: number) => void,
  signal: AbortSignal,
) {
  return new Promise<Batch>((resolve, reject) => {
    const generation = sessionGeneration;
    signal.throwIfAborted();
    const data = new FormData();
    for (const file of files) data.append("files", file);
    const xhr = new XMLHttpRequest();
    xhr.open("POST", root + "/files");
    xhr.responseType = "json";
    xhr.timeout = 180000;
    xhr.setRequestHeader("X-CSRF-Token", csrf);
    xhr.setRequestHeader("Idempotency-Key", key);
    xhr.upload.onprogress = ({ loaded, total, lengthComputable }) => {
      if (lengthComputable && total > 0)
        onProgress(Math.round((loaded * 100) / total));
    };
    xhr.onload = () => {
      try {
        assertCurrent(signal, generation);
      } catch (error) {
        reject(error);
        return;
      }
      if (
        xhr.status >= 200 &&
        xhr.status < 300 &&
        xhr.response?.items?.length === files.length
      )
        resolve(xhr.response);
      else reject(failure(xhr.status, "/files", xhr.response));
    };
    xhr.ontimeout = xhr.onerror = xhr.onabort = () => reject(new ApiError(0));
    const abort = () => xhr.abort();
    signal.addEventListener("abort", abort, { once: true });
    xhr.onloadend = () => signal.removeEventListener("abort", abort);
    xhr.send(data);
  });
}
