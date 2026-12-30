import { useEffect, useRef, useState } from "react";
import { SourceEditor } from "./SourceEditor";
import { ChevronRight, Plus, Play, FileUp, Search, X } from "lucide-react";
import { api, request, messageOf, type ArchiveFile, type Session } from "./api";
import type { components } from "./schema";
import { Notice } from "./common";
import {
  filterVersions,
  libraryRequest,
  previousExample,
  sourceText,
  versions,
  type Operation,
  type Receipt,
  type Revision,
} from "./libraryModel";

const status: Record<string, string> = {
  draft: "Черновик",
  ready: "Готово",
  failed: "Ошибка",
  building: "Сборка",
  queued: "В очереди",
  checking: "Проверка",
  running: "Выполняется",
  succeeded: "Завершено",
  cancelled: "Отменено",
};
const names: Record<string, string> = {
  modules: "Модули",
  rules: "Правила",
  environments: "Окружения",
  condition: "Условие",
  action: "Действие",
  yara: "YARA",
  runtime: "Python",
  environment: "Окружение",
};
const initial: Record<string, string> = {
  modules:
    'def run(file_path, metadata, previous_results):\n    return {"size": metadata["size"]}\n',
  rules:
    'rule example {\n    strings:\n        $text = "abc"\n    condition:\n        $text\n}\n',
  environments: "",
};
const errorNames: Record<string, string> = {
  runner_unavailable: "Диспетчер недоступен. Проверьте запуск ./afr runner.",
  invalid_result: "Формат результата не соответствует назначению модуля.",
  invalid_zip: "Архив повреждён или содержит неподдерживаемые записи.",
  yara_timeout: "Проверка YARA превысила лимит времени.",
  isolation_unavailable: "Не удалось подтвердить ограничения контейнера.",
  syntax_error: "Синтаксическая ошибка Python.",
  yara_syntax: "Ошибка компиляции YARA.",
  timeout: "Превышено время выполнения.",
  memory_limit: "Превышен лимит памяти.",
  output_limit: "Превышен лимит результата или распаковки.",
  module_error: "Вызов функции завершился ошибкой.",
  invalid_signature:
    "Функция run должна принимать три позиционных аргумента и возвращать результат синхронно.",
  missing_run: "Модуль должен определять функцию run.",
  pull_failed: "Не удалось загрузить образ.",
  probe_failed: "Не прошла проверка версии или импорта.",
  install_failed: "Ошибка установки пакетов.",
};
function Result({ op, stop }: { op: Operation; stop: () => void }) {
  const running = ["building", "queued", "running"].includes(op.status);
  return (
    <section className="library-output" aria-live="polite">
      <div className="lib-actions">
        <strong>{status[op.status]}</strong>
        {op.result && (
          <span>
            {op.result.duration_ms} мс · попытка {op.result.attempt}
          </span>
        )}
        {running && <button onClick={stop}>Отменить</button>}
      </div>
      {op.error_code && (
        <p className="runtime-error">
          {errorNames[op.error_code]} {op.error_code}
          {op.result?.rule_id && (
            <span>
              {" "}
              · Версия YARA <code>{op.result.rule_id}</code>
            </span>
          )}
          {op.result?.line ? " · строка " + op.result.line : ""}
        </p>
      )}
      {op.result?.payload !== undefined && (
        <pre>{JSON.stringify(op.result.payload, null, 2)}</pre>
      )}
      {op.result?.logs && (
        <details>
          <summary>Вывод модуля</summary>
          <pre>{op.result.logs}</pre>
        </details>
      )}
      <small>
        Доступно до {new Date(op.expires_at).toLocaleString("ru-RU")}
      </small>
    </section>
  );
}

export default function Library({
  section,
  session,
}: {
  section: string;
  session: Session;
}) {
  const env = section === "environments",
    modules = section === "modules",
    rules = section === "rules";
  const admin = session.user.role === "admin",
    edit = admin || (!env && session.user.role === "editor"),
    trial = session.user.role !== "viewer";
  const [items, setItems] = useState<Revision[]>([]),
    [envs, setEnvs] = useState<Revision[]>([]),
    [files, setFiles] = useState<ArchiveFile[]>([]);
  const [catalog, setCatalog] =
    useState<components["schemas"]["RuntimeCatalog"]>();
  const [error, setError] = useState(""),
    [query, setQuery] = useState(""),
    [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<Revision>(),
    [name, setName] = useState(""),
    [description, setDescription] = useState("");
  const [source, setSource] = useState(initial[section] ?? ""),
    [purpose, setPurpose] = useState("action"),
    [routes, setRoutes] = useState("");
  const [envID, setEnvID] = useState(""),
    [version, setVersion] = useState("3.12"),
    [sha, setSha] = useState("");
  const [mode, setMode] = useState("module"),
    [policy, setPolicy] = useState("ANY"),
    [additional, setAdditional] = useState<string[]>([]);
  const [previous, setPrevious] = useState("[]");
  const [revision, setRevision] = useState(0),
    [editorKey, setEditorKey] = useState(0),
    [busy, setBusy] = useState(false);
  const [watch, setWatch] = useState(""),
    [op, setOp] = useState<Operation>();
  const [disconnected, setDisconnected] = useState("");
  const changed =
    source !== (selected?.source ?? initial[section]) ||
    name !== (selected?.name ?? "") ||
    description !== (selected?.description ?? "") ||
    (env &&
      selected?.purpose === "environment" &&
      version !== String(selected.spec.python)) ||
    (modules &&
      (purpose !== (selected?.purpose ?? "action") ||
        routes !== (selected?.routes.join(", ") ?? "") ||
        envID !== (selected?.environment ?? "")));
  const dirty = edit && changed;
  const uploading = useRef<HTMLInputElement>(null);
  const pendingWrite = useRef<ReturnType<typeof libraryRequest> | undefined>(
    undefined,
  );
  const acting = useRef(false);
  const selectedID = selected?.id;
  const target = selected?.purpose === "runtime" ? "runtimes" : section;
  useEffect(() => {
    const controller = new AbortController(),
      signal = controller.signal;
    async function load() {
      const list = await versions(section, signal);
      if (env || modules) {
        const runtime = await versions("runtimes", signal);
        if (env) list.push(...runtime);
        else {
          const environments = await versions("environments", signal);
          if (signal.aborted) return;
          setEnvs(
            [...environments, ...runtime].filter((x) => x.status === "ready"),
          );
        }
      }
      if (admin && env) {
        const catalog = await request<components["schemas"]["RuntimeCatalog"]>(
          "/runtimes/catalog",
          { signal },
        );
        if (signal.aborted) return;
        setCatalog(catalog);
      }
      if (signal.aborted) return;
      setItems(list);
      if (selectedID) {
        const current = list.find((x) => x.id === selectedID);
        if (current) setSelected(current);
      }
    }
    load().catch((e) => {
      if (!signal.aborted) setError(messageOf(e));
    });
    return () => controller.abort();
  }, [section, admin, env, modules, revision, selectedID]);
  useEffect(() => {
    if (env || !trial) return;
    const c = new AbortController();
    api
      .files("", c.signal)
      .then((p) => {
        if (!c.signal.aborted) setFiles(p.items);
      })
      .catch((e) => {
        if (!c.signal.aborted) setError(messageOf(e));
      });
    return () => c.abort();
  }, [env, trial]);
  useEffect(() => {
    if (!dirty) return;
    function protect(e: BeforeUnloadEvent) {
      e.preventDefault();
      e.returnValue = true;
    }
    function leave(e: Event) {
      if (!confirm("Отменить несохранённые изменения и покинуть страницу?"))
        e.preventDefault();
    }
    window.addEventListener("beforeunload", protect);
    window.addEventListener("afr:leave", leave);
    return () => {
      window.removeEventListener("beforeunload", protect);
      window.removeEventListener("afr:leave", leave);
    };
  }, [dirty]);
  useEffect(() => {
    if (!watch) return;
    const c = new AbortController();
    let timer = 0;
    async function refresh() {
      try {
        const current = await request<Operation>("/trials/" + watch, {
          signal: c.signal,
        });
        if (c.signal.aborted) return;
        setOp(current);
        if (["building", "running", "queued"].includes(current.status))
          timer = window.setTimeout(refresh, 1000);
        else {
          setWatch("");
          setRevision((v) => v + 1);
        }
      } catch (e) {
        if (!c.signal.aborted) {
          setWatch("");
          setDisconnected(watch);
          setError(messageOf(e));
        }
      }
    }
    void refresh();
    return () => {
      c.abort();
      clearTimeout(timer);
    };
  }, [watch]);
  function open(item?: Revision) {
    pendingWrite.current = undefined;
    setDisconnected("");
    setSelected(item);
    setName(item?.name ?? "");
    setDescription(item?.description ?? "");
    setPurpose(item?.purpose ?? "action");
    setSource(item?.source ?? initial[section] ?? "");
    setRoutes(item?.routes.join(", ") ?? "");
    setEnvID(item?.environment ?? "");
    if (item?.spec.python) setVersion(String(item.spec.python));
    setEditorKey((v) => v + 1);
    setAdditional([]);
    setError("");
    setOp(undefined);
    setWatch("");
  }
  function choose(item?: Revision) {
    if (acting.current || watch) return;
    if (!dirty || confirm("Отменить несохранённые изменения?")) open(item);
  }
  async function act(run: () => Promise<void>) {
    if (acting.current) return;
    acting.current = true;
    setBusy(true);
    setDisconnected("");
    setError("");
    try {
      await run();
      pendingWrite.current = undefined;
    } catch (e) {
      setError(
        e instanceof SyntaxError
          ? "Проверьте JSON предыдущих результатов."
          : messageOf(e),
      );
    } finally {
      acting.current = false;
      setBusy(false);
    }
  }
  async function post(url: string, body: object = {}) {
    const attempt = libraryRequest(url, body, pendingWrite.current);
    pendingWrite.current = attempt;
    return request<Receipt>("/" + url, {
      method: "POST",
      headers: {
        "X-CSRF-Token": session.csrf_token,
        "Idempotency-Key": attempt.key,
        "Content-Type": "application/json",
      },
      body: attempt.body,
    });
  }
  function track(result: Receipt) {
    setOp(undefined);
    if (result.operation_id) setWatch(result.operation_id);
    setRevision((v) => v + 1);
  }
  function save(runtime = false) {
    void act(async () => {
      const dest = runtime ? "runtimes" : section;
      const body = runtime
        ? { name: "Python " + version, python: version }
        : {
            name,
            description,
            entry_id: selected?.entry_id,
            ...(env ? { requirements: source, python: version } : { source }),
            ...(modules
              ? {
                  purpose,
                  environment: envID,
                  routes:
                    purpose === "condition"
                      ? routes
                          .split(",")
                          .map((x) => x.trim())
                          .filter(Boolean)
                      : [],
                }
              : {}),
          };
      const receipt = await post(dest, body);
      const card = await request<Revision>("/" + dest + "/" + receipt.id);
      open(card);
      track(receipt);
    });
  }
  function manage(action: string) {
    if (
      action === "archive" &&
      !confirm("Архивировать все версии этой записи?")
    )
      return;
    void act(async () => {
      const result = await post(target + "/" + selectedID + "/" + action);
      if (action === "archive") open();
      track(result);
    });
  }
  function test() {
    void act(async () => {
      const body = rules
        ? { kind: "yara", rules: [selectedID, ...additional], policy }
        : mode === "module"
          ? {
              kind: purpose,
              revision: selectedID,
              previous_results: JSON.parse(previous),
            }
          : { kind: mode };
      track(await post("trials", { ...body, sha256: sha }));
    });
  }
  async function importSource(file: File) {
    if (acting.current || watch) return;
    acting.current = true;
    setBusy(true);
    setDisconnected("");
    try {
      if (file.size > 262144) throw new Error();
      const text = sourceText(await file.arrayBuffer());
      if (dirty && !confirm("Заменить текущий текст содержимым файла?")) return;
      setSource(text);
      setEditorKey((v) => v + 1);
      if (!name) setName(file.name.replace(/\.[^.]+$/, "").slice(0, 120));
      setError("");
    } catch {
      setError("Нужен файл UTF-8 размером до 256 КиБ.");
    } finally {
      acting.current = false;
      setBusy(false);
    }
  }
  const list = filterVersions(items, query, filter);
  const locked = busy || !!watch;
  const runtime = selected?.purpose === "runtime";
  const canTest =
    (modules && mode !== "module") ||
    (!!selected && !dirty && (!modules || !!envID));
  return (
    <main className="wrap library">
      <div className="lib-heading">
        <h1>{names[section]}</h1>
        {edit && (
          <button
            className="primary"
            onClick={() => choose()}
            disabled={locked}
          >
            <Plus />
            Новая запись
          </button>
        )}
      </div>
      <div className="lib-grid">
        <aside className="panel">
          <label className="lib-search">
            <Search />
            <input
              placeholder="Поиск по названию"
              aria-label="Поиск по названию"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
          </label>
          {modules && (
            <select
              aria-label="Фильтр по назначению"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            >
              <option value="">Все назначения</option>
              <option value="action">Действия</option>
              <option value="condition">Условия</option>
            </select>
          )}
          <div className="lib-list">
            {list.map((item) => (
              <button
                key={item.id}
                disabled={locked}
                onClick={() => choose(item)}
                aria-pressed={selectedID === item.id}
              >
                <span>
                  <bdi>{item.name}</bdi> · v{item.version}
                  <small>
                    {names[item.purpose]} ·{" "}
                    {item.published ? "Опубликовано" : status[item.status]}
                  </small>
                </span>
                <ChevronRight />
              </button>
            ))}
            {!list.length && (
              <p>
                {query || filter
                  ? "Ничего не найдено"
                  : "Нет сохранённых версий"}
              </p>
            )}
          </div>
        </aside>
        <div className="lib-content">
          {error && (
            <Notice
              retry={
                disconnected
                  ? () => {
                      setWatch(disconnected);
                      setDisconnected("");
                      setError("");
                    }
                  : undefined
              }
            >
              {disconnected &&
                "Не удалось обновить состояние операции. Повторите получение статуса. "}
              {error}
            </Notice>
          )}
          {admin && env && (
            <section className="panel" inert={busy}>
              <h2>Интерпретаторы</h2>
              <p>Установка в отдельный образ для модулей.</p>
              <div className="lib-actions">
                {Object.keys(catalog?.images ?? {}).map((v) => (
                  <button
                    key={v}
                    className="outline"
                    aria-pressed={version === v}
                    onClick={() => setVersion(v)}
                  >
                    Python {v}
                  </button>
                ))}
                <button
                  disabled={locked || dirty || !catalog}
                  onClick={() => save(true)}
                >
                  Установить Python {version}
                </button>
              </div>
              <details>
                <summary>Базовый образ</summary>
                <code>{catalog?.images[version]}</code>
              </details>
            </section>
          )}
          {edit || selected ? (
            <section className="panel" inert={busy}>
              <div className="lib-heading">
                <h2>
                  {selected
                    ? selected.name + " · v" + selected.version
                    : env
                      ? "Новое окружение"
                      : rules
                        ? "Новое правило YARA"
                        : "Новый модуль"}
                </h2>
                {dirty && <small>Есть изменения</small>}
              </div>
              {!runtime && (
                <>
                  <div className="lib-fields">
                    <label>
                      Название
                      <input
                        value={name}
                        maxLength={120}
                        readOnly={!!selected || !edit}
                        onChange={(e) => setName(e.target.value)}
                      />
                    </label>
                    {modules && (
                      <label>
                        Назначение
                        <select
                          disabled={!edit}
                          value={purpose}
                          onChange={(e) => setPurpose(e.target.value)}
                        >
                          <option value="action">Действие</option>
                          <option value="condition">Условие</option>
                        </select>
                      </label>
                    )}
                    {modules && (
                      <label>
                        Версия окружения
                        <select
                          disabled={!edit}
                          value={envID}
                          onChange={(e) => setEnvID(e.target.value)}
                        >
                          <option value="">Без окружения · черновик</option>
                          {envs.map((x) => (
                            <option key={x.id} value={x.id}>
                              {x.name} · v{x.version} ·{" "}
                              {String(x.manifest?.python ?? "")}
                            </option>
                          ))}
                        </select>
                      </label>
                    )}
                    {modules && purpose === "condition" && (
                      <label>
                        Маршруты через запятую
                        <input
                          readOnly={!edit}
                          placeholder="zip, document"
                          value={routes}
                          onChange={(e) => setRoutes(e.target.value)}
                        />
                      </label>
                    )}
                    <label>
                      Описание
                      <input
                        readOnly={!edit}
                        value={description}
                        onChange={(e) => setDescription(e.target.value)}
                      />
                    </label>
                  </div>
                  {modules && !envID && edit && (
                    <p className="lib-hint">
                      Для проверки и запуска выберите готовое окружение. Без
                      него можно сохранить черновик.
                      {admin && !envs.length && (
                        <>
                          {" "}
                          <a href="#/environments">Перейти к окружениям</a>
                        </>
                      )}
                    </p>
                  )}
                  {env && (
                    <>
                      <p>
                        Python {version}. По одной записи имя==версия на строку.
                        Разрешены комментарии и пустые строки. URL, пути и опции
                        не поддерживаются.
                      </p>
                      <div className="lib-actions">
                        {Object.keys(catalog?.packages ?? {}).map((pin) => (
                          <button
                            key={pin}
                            onClick={() => {
                              setSource(
                                source +
                                  (source && !source.endsWith("\n")
                                    ? "\n"
                                    : "") +
                                  pin +
                                  "\n",
                              );
                              setEditorKey((v) => v + 1);
                            }}
                          >
                            <Plus />
                            {pin}
                          </button>
                        ))}
                      </div>
                    </>
                  )}
                  <div className="lib-heading">
                    <strong>
                      {modules ? "Python" : env ? "requirements.txt" : "YARA"}
                    </strong>
                    {edit && (
                      <>
                        <input
                          hidden
                          type="file"
                          ref={uploading}
                          accept={
                            modules ? ".py" : env ? ".txt" : ".yar,.yara,.txt"
                          }
                          onChange={(e) => {
                            const f = e.target.files?.[0];
                            if (f) void importSource(f);
                            e.target.value = "";
                          }}
                        />
                        <button onClick={() => uploading.current?.click()}>
                          <FileUp />
                          Импорт UTF-8
                        </button>
                      </>
                    )}
                  </div>
                  <SourceEditor
                    key={editorKey}
                    text={source}
                    set={setSource}
                    readOnly={!edit}
                    py={modules}
                  />
                </>
              )}
              {selected && (
                <p>
                  {selected.published
                    ? "Опубликовано"
                    : status[selected.status]}{" "}
                  {selected.error_code}
                </p>
              )}
              {selected?.manifest && env && (
                <details>
                  <summary>Версия, образ и хеши пакетов</summary>
                  <pre>{JSON.stringify(selected.manifest, null, 2)}</pre>
                </details>
              )}
              <div className="lib-actions">
                {edit && !runtime && (
                  <button
                    className="primary"
                    disabled={locked || !name.trim()}
                    onClick={() => save()}
                  >
                    {env
                      ? "Собрать окружение"
                      : selected
                        ? "Сохранить новую версию"
                        : "Сохранить черновик"}
                  </button>
                )}
                {edit && !env && selected && !selected.published && (
                  <button
                    className="outline"
                    disabled={locked || dirty || (modules && !envID)}
                    onClick={() => manage("validate")}
                  >
                    Проверить
                  </button>
                )}
                {admin &&
                  !env &&
                  selected?.status === "ready" &&
                  !selected.published && (
                    <button
                      className="outline"
                      disabled={locked || dirty}
                      onClick={() => manage("publish")}
                    >
                      Опубликовать
                    </button>
                  )}
                {admin && selected && (
                  <button
                    disabled={locked || dirty}
                    onClick={() => manage("archive")}
                  >
                    В архив
                  </button>
                )}
              </div>
            </section>
          ) : (
            <p className="panel">Выберите версию в библиотеке.</p>
          )}
          {trial && !env && (
            <section className="panel" inert={busy}>
              <h2>Пробный запуск</h2>
              <p>
                Результат виден автору и администратору 24 часа. История анализа
                не изменится.
              </p>
              {modules && (
                <label>
                  Операция
                  <select
                    value={mode}
                    onChange={(e) => setMode(e.target.value)}
                  >
                    <option value="module">Выбранный модуль</option>
                    <option value="zip">Распаковать ZIP</option>
                    <option value="zip_recursive">
                      Распаковать вложенные ZIP
                    </option>
                  </select>
                </label>
              )}
              {rules && (
                <>
                  <label>
                    Режим
                    <select
                      value={policy}
                      onChange={(e) => setPolicy(e.target.value)}
                    >
                      <option value="ANY">Совпало любое правило</option>
                      <option value="ALL">Совпали все правила</option>
                    </select>
                  </label>
                  <details>
                    <summary>
                      Добавить версии правил ({additional.length})
                    </summary>
                    {items
                      .filter((v) => v.id !== selectedID)
                      .map((v) => (
                        <label key={v.id} className="lib-check">
                          <input
                            type="checkbox"
                            checked={additional.includes(v.id)}
                            onChange={(e) =>
                              setAdditional(
                                e.target.checked
                                  ? [...additional, v.id]
                                  : additional.filter((id) => id !== v.id),
                              )
                            }
                          />
                          {v.name} · v{v.version}
                        </label>
                      ))}
                  </details>
                </>
              )}
              <label>
                Образец из архива
                <input
                  list="samples"
                  value={sha}
                  onChange={(e) => setSha(e.target.value)}
                  placeholder="Выберите образец или вставьте SHA-256"
                />
              </label>
              <datalist id="samples">
                {files.map((f) => (
                  <option key={f.sha256} value={f.sha256}>
                    {f.name}
                  </option>
                ))}
              </datalist>
              {modules && mode === "module" && (
                <details>
                  <summary>Предыдущие результаты JSON</summary>
                  <textarea
                    aria-label="Предыдущие результаты"
                    rows={6}
                    value={previous}
                    onChange={(e) => setPrevious(e.target.value)}
                  />
                  <button onClick={() => setPrevious(previousExample())}>
                    Подставить пример
                  </button>
                </details>
              )}
              <button
                className="primary"
                onClick={test}
                disabled={locked || !canTest || !/^[a-f0-9]{64}$/.test(sha)}
              >
                <Play />
                Запустить пробу
              </button>
            </section>
          )}
          {op && (
            <Result
              op={op}
              stop={() =>
                void act(async () => {
                  await post("trials/" + op.id + "/cancel");
                })
              }
            />
          )}
          {!op && watch && <p role="status">Ожидание исполнителя…</p>}
          {op && !watch && (
            <button onClick={() => setOp(undefined)}>
              <X />
              Скрыть результат
            </button>
          )}
        </div>
      </div>
    </main>
  );
}
