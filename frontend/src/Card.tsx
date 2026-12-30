import { useCallback, useRef, useState } from "react";
import { ArrowLeft, ChevronDown, Flag, RotateCw } from "lucide-react";
import {
  api,
  messageOf,
  request,
  requestKey,
  type ArchiveFile,
  type Batch,
  type Run,
  type RunPage,
  type UploadItem,
} from "./api";
import {
  CopyHash,
  FileGlyph,
  Loading,
  Modal,
  Notice,
  Pagination,
  Refresh,
  RunStatus,
} from "./common";
import {
  explain,
  actorName,
  fieldName,
  formatName,
  pending,
  sizeOf,
  when,
} from "./format";
import { useCursor, useData } from "./useData";
import { GraphHistory } from "./GraphHistory";

const parseLabels: Record<string, string> = {
  ok: "Успешно",
  invalid: "Ошибка заголовка",
  incomplete: "Частичный",
  empty: "Пустой файл",
  unknown: "Формат неизвестен",
};

function Metadata({ file }: { file: ArchiveFile }) {
  return (
    <section className="panel metadata">
      <h2>Сведения о файле</h2>
      <dl className="pairs">
        <dt>Формат</dt>
        <dd>{formatName(file.format)}</dd>
        <dt>MIME</dt>
        <dd>{file.mime}</dd>
        <dt>Размер</dt>
        <dd>
          {sizeOf(file.size)}{" "}
          {file.size >= 1024 && "(" + file.size.toLocaleString("ru-RU") + " Б)"}
        </dd>
        <dt>Добавлен</dt>
        <dd>{when(file.created_at)}</dd>
      </dl>
      <h3>Контрольные суммы</h3>
      <dl>
        <CopyHash name="SHA-256" value={file.sha256} />
        <CopyHash name="SHA-1" value={file.sha1} />
        <CopyHash name="MD5" value={file.md5} />
      </dl>
      <h3>Заголовок</h3>
      {file.warning && <Notice warning>{explain(file.warning)}</Notice>}
      <dl className="pairs">
        <dt>Разбор</dt>
        <dd>{parseLabels[file.parse_status] ?? file.parse_status}</dd>
        {Object.entries(file.header).map(([field, value]) => (
          <div key={field}>
            <dt>{fieldName(field)}</dt>
            <dd>{typeof value === "string" ? value : JSON.stringify(value)}</dd>
          </div>
        ))}
      </dl>
    </section>
  );
}

function Analysis({
  run,
  csrf,
  initialOpen,
  activationId,
}: {
  run: Run;
  csrf?: string;
  initialOpen?: boolean;
  activationId?: string;
}) {
  return (
    <li className="run">
      <div className="row">
        <strong>
          {run.reason === "manual" ? "Повторный анализ" : "Первичный анализ"}
        </strong>
        <RunStatus run={run} />
      </div>
      <time dateTime={run.created_at}>{when(run.created_at)}</time>
      <span className="version" title={run.requested_by}>
        Инициатор · <bdi>{actorName(run.requested_by_login)}</bdi>
      </span>
      {run.error_code && <Notice>{explain(run.error_code)}</Notice>}
      {run.version === "initial-v1" ? (
        <>
          <p>Начальный конвейер без действий</p>
          <span className="version">
            Версия <code>{run.version}</code>
          </span>
          {run.trace.length > 0 && (
            <div className="trace">
              <Flag />
              Трасса{" "}
              {run.trace.map((node, index) => (
                <code key={index} title={node.node_id}>
                  {node.kind}
                </code>
              ))}
            </div>
          )}
        </>
      ) : (
        <GraphHistory
          run={run}
          csrf={csrf}
          initialOpen={initialOpen}
          activationId={activationId}
        />
      )}
      <details>
        <summary>
          Подробности запуска <ChevronDown />
        </summary>
        <dl className="pairs">
          <dt>ID</dt>
          <dd>
            <code>{run.run_id}</code>
          </dd>
          <dt>Начало</dt>
          <dd>{when(run.started_at)}</dd>
          <dt>Окончание</dt>
          <dd>{when(run.finished_at)}</dd>
        </dl>
      </details>
    </li>
  );
}

function shouldPoll({ file, runs }: { file: ArchiveFile; runs: RunPage }) {
  return pending(file.latest_run) || runs.items.some(pending);
}

function LinkedRun({
  sha,
  id,
  csrf,
  activationId,
}: {
  sha: string;
  id: string;
  csrf?: string;
  activationId?: string;
}) {
  const load = useCallback(
    (signal: AbortSignal) => request<Run>("/runs/" + id, { signal }),
    [id],
  );
  const { data, loading, error, refresh } = useData(load, pending);
  if (error)
    return (
      <li>
        <Notice retry={refresh}>{error}</Notice>
      </li>
    );
  if (loading || !data)
    return (
      <li>
        <Loading />
      </li>
    );
  if (data.sha256 !== sha)
    return (
      <li>
        <Notice>Указанный запуск относится к другому файлу.</Notice>
      </li>
    );
  return (
    <Analysis run={data} csrf={csrf} initialOpen activationId={activationId} />
  );
}

const channels: Record<UploadItem["channel"], string> = {
  web: "Браузер",
  rest: "REST API",
  watcher: "Папка",
};

function Uploads({ sha }: { sha: string }) {
  const nav = useCursor();
  const load = useCallback(
    (signal: AbortSignal) => api.uploads(sha, nav.cursor, signal),
    [sha, nav.cursor],
  );
  const { data, loading, error, refresh } = useData(load);
  return (
    <section className="panel history" aria-label="История поступлений">
      <div className="row">
        <h2>История поступлений</h2>
        <Refresh onClick={refresh} busy={loading} />
      </div>
      {error && <Notice retry={refresh}>{error}</Notice>}
      {loading && !data && <Loading />}
      {data && (
        <>
          {!data.items.length && (
            <p className="subtle">Нет записей о поступлении файла.</p>
          )}
          <ul>
            {data.items.map((row) => (
              <li className="run" key={row.batch_id + ":" + row.position}>
                <div className="row">
                  <strong>
                    <bdi>{row.name}</bdi>
                  </strong>
                  {row.status === "new" ? (
                    <span className="badge succeeded">Новый</span>
                  ) : (
                    <span className="badge running">Дубликат</span>
                  )}
                </div>
                <time dateTime={row.created_at} title={row.created_at}>
                  {when(row.created_at)}
                </time>
                <div className="attribution">
                  <bdi title={row.actor_id}>{actorName(row.actor_login)}</bdi> ·{" "}
                  {channels[row.channel] ?? row.channel}
                </div>
              </li>
            ))}
          </ul>
          <Pagination nav={nav} next={data.next_cursor} />
        </>
      )}
    </section>
  );
}

function LinkedUpload({
  id,
  position,
  sha,
}: {
  id: string;
  position: string;
  sha: string;
}) {
  const load = useCallback(
    (signal: AbortSignal) =>
      request<Batch>("/batches/" + encodeURIComponent(id), { signal }),
    [id],
  );
  const { data, error, refresh } = useData(load);
  if (error) return <Notice retry={refresh}>{error}</Notice>;
  if (!data) return <Loading />;
  const item = data.items[Number(position)];
  if (item?.sha256 !== sha)
    return <Notice>Файл не найден на этой позиции в партии.</Notice>;
  return (
    <section className="panel history" aria-label="Выбранное поступление">
      <h2>Выбранное поступление</h2>
      <p>
        <bdi>{item.name}</bdi> · {item.status === "new" ? "Новый" : "Дубликат"}
      </p>
      <p>
        Партия <code>{data.batch_id}</code> · позиция {position}
      </p>
    </section>
  );
}

export function Card({
  sha,
  csrf,
  canAnalyze = Boolean(csrf),
  backTo,
  batchId,
  position,
  runId,
  activationId,
}: {
  sha: string;
  csrf?: string;
  canAnalyze?: boolean;
  backTo?: string;
  batchId?: string;
  position?: string;
  runId?: string;
  activationId?: string;
}) {
  const nav = useCursor();
  const load = useCallback(
    async (signal: AbortSignal) => {
      const [file, runs] = await Promise.all([
        api.file(sha, signal),
        api.runs(sha, nav.cursor, signal),
      ]);
      return { file, runs };
    },
    [sha, nav.cursor],
  );
  const { data, previous, loading, paused, error, refresh } = useData(
    load,
    shouldPoll,
  );
  // Paging the run history must not reset the independent upload history.
  const file =
    data?.file ?? (previous?.file.sha256 === sha ? previous.file : undefined);
  const key = useRef<string | null>(null);
  const [dialog, setDialog] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [issue, setIssue] = useState("");

  async function submit() {
    if (submitting || !csrf || !canAnalyze) return;
    setSubmitting(true);
    setIssue("");
    key.current ??= requestKey();
    try {
      await api.reanalyze(sha, csrf, key.current);
      key.current = null;
      setDialog(false);
      nav.reset();
      refresh();
    } catch (cause) {
      setIssue(messageOf(cause));
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <main className="wrap">
      <a className="back" href={backTo || "#/archive"}>
        <ArrowLeft />
        {backTo ? "К поиску" : "К архиву"}
      </a>
      {error && <Notice retry={refresh}>{error}</Notice>}
      {error && !file && <Pagination nav={nav} />}
      {loading && !file && <Loading />}
      {file && (
        <>
          <div className="row card-head">
            <div className="identity">
              <FileGlyph format={file.format} />
              <h1>
                <bdi>{file.name}</bdi>
              </h1>
            </div>
            {csrf && canAnalyze && (
              <button
                className="primary"
                disabled={submitting || loading || pending(file.latest_run)}
                onClick={() => setDialog(true)}
              >
                <RotateCw />
                Повторить анализ
              </button>
            )}
          </div>
          <div className="card-grid">
            <div className="file-panels">
              {batchId &&
                /^[a-f0-9-]{36}$/.test(batchId) &&
                position &&
                /^\d+$/.test(position) && (
                  <LinkedUpload id={batchId} position={position} sha={sha} />
                )}
              <Metadata file={file} />
              <Uploads sha={sha} />
            </div>
            <section className="panel history">
              <div className="row">
                <h2>История запусков</h2>
                <Refresh busy={loading} onClick={refresh} />
              </div>
              {paused && (
                <p className="subtle">
                  Автообновление остановлено. Обновите историю вручную.
                </p>
              )}
              {loading && !data && <Loading />}
              {data?.runs.items.length === 0 && <p>Запуски ещё не созданы.</p>}
              <ul>
                {data &&
                  runId &&
                  !data.runs.items.some((run) => run.run_id === runId) && (
                    <LinkedRun
                      key={runId}
                      sha={sha}
                      id={runId}
                      csrf={csrf}
                      activationId={activationId}
                    />
                  )}
                {data?.runs.items.map((run) => (
                  <Analysis
                    key={run.run_id}
                    run={run}
                    csrf={csrf}
                    initialOpen={run.run_id === runId}
                    activationId={
                      run.run_id === runId ? activationId : undefined
                    }
                  />
                ))}
              </ul>
              <Pagination nav={nav} next={data?.runs.next_cursor} />
            </section>
          </div>
          {dialog && csrf && canAnalyze && (
            <Modal
              title="Повторить анализ?"
              onClose={() => setDialog(false)}
              busy={submitting}
            >
              <p>
                Файл «<bdi>{file.name}</bdi>» снова попадёт в очередь. Ранее
                полученные результаты сохранятся.
              </p>
              {issue && <Notice>{issue}</Notice>}
              <div className="actions">
                <button
                  className="outline"
                  onClick={() => setDialog(false)}
                  disabled={submitting}
                >
                  Отмена
                </button>
                <button
                  className="primary"
                  onClick={submit}
                  disabled={submitting}
                >
                  {submitting
                    ? "Отправляем…"
                    : issue
                      ? "Повторить запрос"
                      : "Запустить анализ"}
                </button>
              </div>
            </Modal>
          )}
        </>
      )}
    </main>
  );
}
