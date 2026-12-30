import { request } from "./api";
import type { components } from "./schema";

type Schema = components["schemas"];
export type Hit = Schema["SearchHit"];
export type HitPage = Schema["SearchHitPage"];
export type Job = Schema["SearchJob"];
export type JobPage = Schema["SearchJobPage"];
export type ScanPage = Schema["SearchResultPage"];
export type Scope = Schema["SearchQuery"]["scope"];

export const tabs = {
  hashes: "Хеш",
  metadata: "Метаданные",
  results: "Результаты",
  yara: "Проверить YARA",
};
export type Tab = keyof typeof tabs;
export const tabUrl = (tab: Tab) =>
  tab === "hashes" ? "#/search" : "#/search/" + tab;
export function searchRoute(hash: string) {
  const match =
    /^#\/search(?:\/(metadata|results|yara(?:\/([a-f0-9-]{36})(?:\/([a-f0-9]{64}))?)?))?$/.exec(
      hash,
    );
  if (!match) return;
  const tab: Tab =
    match[1] === "metadata" || match[1] === "results"
      ? match[1]
      : match[1]
        ? "yara"
        : "hashes";
  return { tab, job: match[2], sha: match[3] };
}

export const fieldLabels = {
  name: "Имя файла",
  format: "Формат",
  mime: "MIME",
  header: "Заголовок",
  actor_login: "Логин отправителя",
  channel: "Канал",
  status: "Статус",
  kind: "Тип узла",
  node: "Имя узла",
  port: "Выход",
  rule: "Правило",
  result: "Результат",
  error: "Код ошибки",
  module: "Модуль",
  version: "Версия модуля",
  outcome: "Исход",
};
export const fields: Record<Scope, (keyof typeof fieldLabels)[]> = {
  files: ["name", "format", "mime", "header"],
  uploads: ["name", "actor_login", "channel", "status"],
  nodes: [
    "kind",
    "node",
    "port",
    "rule",
    "result",
    "error",
    "module",
    "version",
    "outcome",
  ],
  actions: ["module", "version", "result"],
  scans: ["rule", "error", "outcome"],
};

const completedOutcomes = {
  match: "Совпадение",
  no_match: "Без совпадений",
  error: "Ошибка",
};
export const outcomes = {
  ...completedOutcomes,
  cancelled: "Отменено",
};

export const channels = { web: "Браузер", rest: "REST API", watcher: "Папка" };
export const statuses = { new: "Новый", duplicate: "Дубликат" };

type Filter = {
  name: keyof Schema["SearchFilters"];
  label: string;
  type?: "number" | "datetime-local";
  options?: Record<string, string>;
};
export function filtersFor(scope: Scope): Filter[] {
  const fields: Filter[] = [
    { name: "sha256", label: "SHA-256 оригинала" },
    { name: "format", label: "Формат файла" },
    { name: "min_size", label: "Размер от, Б", type: "number" },
    { name: "max_size", label: "Размер до, Б", type: "number" },
    { name: "actor_id", label: "ID загрузившего" },
    { name: "channel", label: "Канал загрузки", options: channels },
    { name: "status", label: "Статус загрузки", options: statuses },
    { name: "uploaded_from", label: "Загружен с, UTC", type: "datetime-local" },
    { name: "uploaded_to", label: "Загружен до, UTC", type: "datetime-local" },
  ];
  if (scope === "nodes" || scope === "actions" || scope === "scans")
    fields.push(
      { name: "run_id", label: "ID запуска" },
      { name: "requested_by", label: "ID инициатора запуска" },
      { name: "node_id", label: "ID узла" },
    );
  if (scope === "nodes" || scope === "actions")
    fields.push(
      { name: "module_id", label: "ID модуля" },
      { name: "module_version", label: "Версия модуля", type: "number" },
    );
  if (scope === "scans")
    fields.push(
      { name: "author_id", label: "ID автора архивной проверки" },
      { name: "outcome", label: "Исход проверки", options: completedOutcomes },
      {
        name: "checked_from",
        label: "Проверен с, UTC",
        type: "datetime-local",
      },
      { name: "checked_to", label: "Проверен до, UTC", type: "datetime-local" },
    );
  return fields;
}

export function searchInput(form: FormData, scope?: Scope) {
  const value = (key: string) => String(form.get(key) ?? "");
  if (!scope) {
    const hash = value("hash").trim();
    if (!/^(?:[a-f\d]{32}|[a-f\d]{40}|[a-f\d]{64})$/i.test(hash))
      throw new Error(
        "Введите полный MD5, SHA-1 или SHA-256. В хеше должно быть 32, 40 или 64 шестнадцатеричных символа.",
      );
    return { url: "/search/hashes", body: { hash } };
  }
  const query = value("query");
  const mode = value("mode");
  const filters: Record<string, string | number> = {};
  for (const { name, type } of filtersFor(scope)) {
    const raw = value(name).trim();
    if (raw)
      filters[name] =
        type === "number"
          ? Number(raw)
          : type === "datetime-local"
            ? new Date(raw + "Z").toISOString()
            : raw;
  }
  if (
    filters.min_size !== undefined &&
    filters.max_size !== undefined &&
    filters.min_size > filters.max_size
  )
    throw new Error(
      "Минимальный размер файла не может превышать максимальный.",
    );
  for (const [from, to] of [
    [filters.uploaded_from, filters.uploaded_to],
    [filters.checked_from, filters.checked_to],
  ]) {
    if (from && to && from >= to)
      throw new Error("Начало интервала должно быть раньше окончания.");
  }
  if (
    filters.author_id &&
    (filters.run_id || filters.requested_by || filters.node_id)
  )
    throw new Error(
      "Выберите либо автора архивной проверки, либо фильтры запуска и узла.",
    );
  if (!query.trim() && (query || !Object.keys(filters).length))
    throw new Error("Введите текст или укажите хотя бы один фильтр.");
  if (
    query &&
    mode === "fuzzy" &&
    (query.match(/[\p{L}\p{Nd}]/gu)?.length ?? 0) < 3
  )
    throw new Error(
      "Нужны хотя бы три буквы или цифры. Для короткого запроса выберите режим «Подстрока».",
    );
  return {
    url: "/search/query",
    body: {
      scope,
      filters,
      ...(query && {
        query,
        mode,
        field: value("field") || undefined,
        threshold: mode === "fuzzy" ? Number(value("threshold")) : undefined,
      }),
    },
  };
}

export function hitLink(
  hit: Pick<
    Hit,
    "sha256" | "activation_id" | "run_id" | "batch_id" | "position" | "job_id"
  >,
) {
  if (hit.job_id) return tabUrl("yara") + "/" + hit.job_id + "/" + hit.sha256;
  const params = new URLSearchParams();
  if (hit.batch_id && hit.position != null) {
    params.set("batch", hit.batch_id);
    params.set("position", String(hit.position));
  } else if (hit.run_id && hit.activation_id) {
    params.set("run", hit.run_id);
    params.set("step", hit.activation_id);
  }
  params.set("from", "search");
  return "#/files/" + hit.sha256 + "?" + params;
}

export function searchPost<T>(
  url: string,
  csrf: string,
  body: object,
  signal: AbortSignal,
  key?: string,
) {
  return request<T>(url, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "X-CSRF-Token": csrf,
      ...(key && { "Idempotency-Key": key }),
    },
    body: JSON.stringify(body),
    signal,
  });
}
