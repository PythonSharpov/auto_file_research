import { useCallback, useMemo, useState } from "react";
import { api, messageOf } from "./api";
import { Loading, Modal, Notice, Pagination, Refresh } from "./common";
import { explain, formatName, sizeOf, statusLabel } from "./format";
import {
  graphReads,
  type GraphDocument,
  type GraphDraft,
  type GraphPreview,
} from "./graphEditorApi";
import { useCursor, useData } from "./useData";
import "./graphEditorDialogs.css";

type WithId = { id: string };
type Difference = { id: string; local?: unknown; remote?: unknown };

function comparable(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(comparable);
  if (!value || typeof value !== "object") return value;
  return Object.fromEntries(
    Object.entries(value)
      .sort(([left], [right]) => left.localeCompare(right))
      .map(([key, item]) => [key, comparable(item)]),
  );
}

function differences(local: WithId[], remote: WithId[]) {
  const left = new Map(local.map((item) => [item.id, item]));
  const right = new Map(remote.map((item) => [item.id, item]));
  const changes: Difference[] = [];
  for (const id of new Set([...left.keys(), ...right.keys()])) {
    const local = left.get(id);
    const remote = right.get(id);
    if (
      JSON.stringify(comparable(local)) !== JSON.stringify(comparable(remote))
    ) {
      changes.push({ id, local, remote });
    }
  }
  return changes;
}

function DifferenceList({
  name,
  items,
}: {
  name: string;
  items: Difference[];
}) {
  const [limit, setLimit] = useState(30);
  return (
    <details>
      <summary>
        {name} · {items.length}
      </summary>
      <ul className="editor-conflict-list">
        {items.slice(0, limit).map((item) => (
          <li key={item.id}>
            <details>
              <summary>
                <bdi>{item.id}</bdi> ·{" "}
                {item.local === undefined
                  ? "Только на сервере"
                  : item.remote === undefined
                    ? "Только у вас"
                    : "Различается"}
              </summary>
              <div className="editor-conflict-values">
                <section>
                  <h3>У вас</h3>
                  <TextValue value={item.local} />
                </section>
                <section>
                  <h3>На сервере</h3>
                  <TextValue value={item.remote} />
                </section>
              </div>
            </details>
          </li>
        ))}
      </ul>
      {items.length > limit && (
        <button type="button" onClick={() => setLimit(limit + 30)}>
          Показать ещё различия
        </button>
      )}
    </details>
  );
}

export function DraftConflict({
  local,
  remote,
  copyName,
  busy,
  onCopy,
  onReload,
  onClose,
}: {
  local: GraphDocument;
  remote: GraphDraft;
  copyName: string;
  busy: boolean;
  onCopy: (name: string) => void;
  onReload: () => void;
  onClose: () => void;
}) {
  const [name, setName] = useState(copyName);
  const server = remote.document;
  const comparison = useMemo(() => {
    const settings = (document: GraphDocument) => ({
      id: "Корни и выходы",
      entry_id: document.entry_id,
      outputs: document.outputs,
      starts: document.starts,
    });
    return [
      { name: "Узлы", items: differences(local.nodes, server.nodes) },
      { name: "Переходы", items: differences(local.edges, server.edges) },
      { name: "Области", items: differences(local.areas, server.areas) },
      {
        name: "Таблицы условий",
        items: differences(local.ordered_sets, server.ordered_sets),
      },
      {
        name: "Настройки схемы",
        items: differences([settings(local)], [settings(server)]),
      },
    ].filter((entry) => entry.items.length);
  }, [local, server]);

  return (
    <Modal title="Конфликт сохранения" busy={busy} onClose={onClose}>
      <div className="editor-dialog-content">
        <p>
          Ваши правки основаны на ревизии <strong>{local.revision}</strong>. На
          сервере уже ревизия <strong>{remote.revision}</strong>.
        </p>
        {comparison.length ? (
          <div className="editor-conflict-groups">
            {comparison.map((entry) => (
              <DifferenceList key={entry.name} {...entry} />
            ))}
          </div>
        ) : (
          <p>Содержимое схемы совпадает.</p>
        )}
        <form
          className="editor-dialog-actions"
          onSubmit={(event) => {
            event.preventDefault();
            if (!busy && name.trim()) onCopy(name.trim());
          }}
        >
          <label>
            Имя копии
            <input
              value={name}
              onChange={(event) => setName(event.target.value)}
              required
              maxLength={120}
              disabled={busy}
            />
          </label>
          <button
            type="submit"
            className="primary"
            disabled={busy || !name.trim()}
          >
            Сохранить мои правки в копию
          </button>
          <button type="button" disabled={busy} onClick={onReload}>
            Заменить мои правки серверной ревизией
          </button>
        </form>
      </div>
    </Modal>
  );
}

function TextValue({ value }: { value: unknown }) {
  const [length, setLength] = useState(4096);
  const text =
    typeof value === "string" ? value : JSON.stringify(value, null, 2);
  if (text === undefined) return <p>—</p>;
  return (
    <>
      <pre className="editor-dialog-value">{text.slice(0, length)}</pre>
      {text.length > length && (
        <button type="button" onClick={() => setLength(length + 4096)}>
          Показать ещё
        </button>
      )}
    </>
  );
}

function Samples({
  value,
  onSelect,
  busy,
}: {
  value: string;
  onSelect: (sha: string) => void;
  busy: boolean;
}) {
  const nav = useCursor();
  const load = useCallback(
    (signal: AbortSignal) => api.files(nav.cursor, signal),
    [nav.cursor],
  );
  const { data, error, loading, refresh } = useData(load);
  return (
    <fieldset className="editor-dialog-samples" disabled={busy}>
      <legend>Образец из архива</legend>
      {error && <Notice retry={refresh}>{error}</Notice>}
      {loading && <Loading />}
      {!loading && data?.items.length === 0 && (
        <p>В архиве пока нет образцов для пробы.</p>
      )}
      {!loading && !!data?.items.length && (
        <>
          <ul>
            {data.items.map((file) => (
              <li key={file.sha256}>
                <label>
                  <input
                    type="radio"
                    name="sample"
                    checked={value === file.sha256}
                    onChange={() => onSelect(file.sha256)}
                  />
                  <span>
                    <bdi>{file.name}</bdi> · {formatName(file.format)} ·{" "}
                    {sizeOf(file.size)}
                    <code>{file.sha256}</code>
                  </span>
                </label>
              </li>
            ))}
          </ul>
          <Pagination nav={nav} next={data.next_cursor} />
        </>
      )}
    </fieldset>
  );
}

function previewStatus(value: string) {
  switch (value) {
    case "queued":
    case "running":
    case "succeeded":
    case "failed":
      return statusLabel[value];
    case "cancelled":
      return "Отменён";
    default:
      return value || "—";
  }
}

const previewPending = (preview: GraphPreview) =>
  preview.status === "queued" || preview.status === "running";

function PreviewTrace({ id, sha }: { id: string; sha: string }) {
  const nav = useCursor();
  const load = useCallback(
    (signal: AbortSignal) => graphReads.preview(id, nav.cursor, signal),
    [id, nav.cursor],
  );
  const { data, error, loading, paused, refresh } = useData(
    load,
    previewPending,
  );
  const results = new Map(
    data?.results.map((result) => [result.activation_id, result]) ?? [],
  );
  return (
    <>
      <section className="editor-preview-status" aria-label="Состояние пробы">
        <p>
          Образец <code>{sha}</code>
        </p>
        <p>
          Проба <code>{id}</code>
        </p>
        {data && (
          <p role="status">
            <span className={`badge ${data.status}`}>
              {previewStatus(data.status)}
            </span>
            <span className="subtle"> Снимок {data.version}</span>
          </p>
        )}
        <Refresh busy={loading} onClick={refresh} />
      </section>
      {error && <Notice retry={refresh}>{error}</Notice>}
      {paused && (
        <Notice warning retry={refresh}>
          Автообновление приостановлено.
        </Notice>
      )}
      {data?.error_code && <Notice warning>{explain(data.error_code)}</Notice>}
      {loading && <Loading />}
      {!loading && !error && !data?.items.length && (
        <p>
          {data && previewPending(data)
            ? "Ожидаем первые шаги пробы."
            : "В трассе пока нет шагов."}
        </p>
      )}
      {!loading && !error && !!data?.items.length && (
        <>
          <ol className="editor-preview-steps" start={data.items[0]?.seq}>
            {data.items.map((step) => {
              const action = results.get(step.activation_id);
              return (
                <li key={step.activation_id}>
                  <details>
                    <summary>
                      <bdi>{step.node_id}</bdi> · {step.kind} ·{" "}
                      {previewStatus(step.status)}
                      {step.port ? ` · ${step.port}` : ""}
                    </summary>
                    <dl>
                      <dt>Старт</dt>
                      <dd>{step.start_id}</dd>
                      <dt>Вхождение артефакта</dt>
                      <dd>
                        <code>{step.artifact_id}</code>
                      </dd>
                      {step.parent_activation_id && (
                        <>
                          <dt>Родительский шаг</dt>
                          <dd>
                            <code>{step.parent_activation_id}</code>
                          </dd>
                        </>
                      )}
                      {!!step.instance_path?.length && (
                        <>
                          <dt>Путь группы</dt>
                          <dd>{step.instance_path.join(" / ")}</dd>
                        </>
                      )}
                      {step.module_name && (
                        <>
                          <dt>Модуль</dt>
                          <dd>
                            {step.module_name}
                            {step.module_version === null
                              ? ""
                              : ` · v${step.module_version}`}
                          </dd>
                        </>
                      )}
                    </dl>
                    {step.error_code && (
                      <Notice warning>{explain(step.error_code)}</Notice>
                    )}
                    {step.output !== null && step.output !== undefined && (
                      <>
                        <h3>Выход узла</h3>
                        <TextValue value={step.output} />
                      </>
                    )}
                    {action && (
                      <>
                        <h3>Результат действия · {action.kind}</h3>
                        <TextValue value={action.value} />
                      </>
                    )}
                  </details>
                </li>
              );
            })}
          </ol>
          <Pagination nav={nav} next={data.next_cursor} />
        </>
      )}
    </>
  );
}

export function PreviewDialog({
  onStart,
  onClose,
}: {
  onStart: (sha: string) => Promise<string | undefined>;
  onClose: () => void;
}) {
  const [sha, setSha] = useState("");
  const [launch, setLaunch] = useState<{ id: string; sha: string }>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const normalized = sha.trim().toLowerCase();
  const valid = /^[0-9a-f]{64}$/.test(normalized);

  async function start() {
    setBusy(true);
    setError("");
    try {
      const id = await onStart(normalized);
      if (id) setLaunch({ id, sha: normalized });
    } catch (cause) {
      setError(messageOf(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal title="Проба черновика" busy={busy} onClose={onClose}>
      <div className="editor-dialog-content">
        {launch ? (
          <PreviewTrace id={launch.id} sha={launch.sha} />
        ) : (
          <>
            <p>
              Проба выполнится отдельно на выбранном архивном файле. Активная
              версия сохранится.
            </p>
            <Samples value={normalized} onSelect={setSha} busy={busy} />
            {error && <Notice>{error}</Notice>}
            <form
              className="editor-dialog-actions"
              onSubmit={(event) => {
                event.preventDefault();
                if (!busy && valid) void start();
              }}
            >
              <label>
                SHA-256 образца
                <input
                  value={sha}
                  onChange={(event) => setSha(event.target.value)}
                  spellCheck={false}
                  disabled={busy}
                />
              </label>
              <button
                type="submit"
                className="primary"
                disabled={busy || !valid}
              >
                {busy ? "Подготовка пробы…" : "Запустить пробу"}
              </button>
            </form>
          </>
        )}
      </div>
    </Modal>
  );
}
