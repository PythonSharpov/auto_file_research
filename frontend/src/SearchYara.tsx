import { useCallback, useEffect, useRef, useState } from "react";
import { ArrowLeft, Play } from "lucide-react";
import { messageOf, request, requestKey, type Session } from "./api";
import { Loading, Notice, Pagination, Refresh } from "./common";
import { explain, when } from "./format";
import { SourceEditor } from "./SourceEditor";
import {
  outcomes,
  searchPost,
  tabUrl,
  type Job,
  type JobPage,
  type ScanPage,
} from "./searchModel";
import { useCursor, useData } from "./useData";

const base = "/search/yara";
const jobUrl = (id: string) => tabUrl("yara") + "/" + id;
const jobStatus: Record<string, string> = {
  running: "В работе",
  completed: "Завершена",
  cancelled: "Отменена",
};

function NewScan({ csrf }: { csrf: string }) {
  const [source, setSource] = useState("");
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);
  const last = useRef<{ key: string; source: string } | null>(null);
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);
  const change = useCallback((text: string) => {
    setSource(text);
    setError("");
  }, []);
  const bytes = new TextEncoder().encode(source).length;
  async function submit() {
    if (pending) return;
    if (source !== last.current?.source)
      last.current = { source, key: requestKey() };
    const controller = new AbortController();
    active.current = controller;
    setError("");
    setPending(true);
    try {
      const job = await searchPost<{ job_id: string }>(
        base,
        csrf,
        { source },
        controller.signal,
        last.current.key,
      );
      if (!controller.signal.aborted) location.hash = jobUrl(job.job_id);
    } catch (cause) {
      if (!controller.signal.aborted) setError(messageOf(cause));
    } finally {
      if (!controller.signal.aborted) setPending(false);
    }
  }
  return (
    <section className="panel">
      <h2>Проверить оригиналы</h2>
      <p>
        Вставьте правило или текст, собранный в редакторе дерева. В проверку
        попадёт по одной копии каждого оригинала на момент запуска. Вложения и
        вывод действий исключены.
      </p>
      <div inert={pending}>
        <SourceEditor text={source} set={change} py={false} readOnly={false} />
      </div>
      {bytes > 262144 && <Notice>Исходный текст больше 256 КиБ.</Notice>}
      {error && <Notice>{error}</Notice>}
      <div className="lib-actions">
        <button
          className="primary"
          disabled={pending || !source.trim() || bytes > 262144}
          onClick={submit}
        >
          <Play />
          Запустить проверку
        </button>
        {pending && (
          <p role="status">Проверяем синтаксис в изолированном исполнителе…</p>
        )}
      </div>
    </section>
  );
}

function History() {
  const nav = useCursor();
  const load = useCallback(
    (signal: AbortSignal) =>
      request<JobPage>(
        base + (nav.cursor ? "?cursor=" + encodeURIComponent(nav.cursor) : ""),
        { signal },
      ),
    [nav.cursor],
  );
  const { data, loading, error, refresh } = useData(load);
  return (
    <section className="panel">
      <div className="row">
        <h2>История проверок</h2>
        <Refresh onClick={refresh} busy={loading} />
      </div>
      {loading ? (
        <Loading />
      ) : error ? (
        <Notice retry={refresh}>{error}</Notice>
      ) : (
        data && (
          <>
            {!data.items.length && <p>Проверок пока нет.</p>}
            <ul className="search-list">
              {data.items.map((j) => (
                <li key={j.job_id}>
                  <div className="row">
                    <a href={jobUrl(j.job_id)}>
                      <code>{j.job_id}</code>
                    </a>
                    <time dateTime={j.created_at}>{when(j.created_at)}</time>
                  </div>
                  <p>
                    {jobStatus[j.status]} · Всего {j.total} · Совпало{" "}
                    {j.matched} · Ошибок {j.errors} · Осталось {j.remaining}
                  </p>
                </li>
              ))}
            </ul>
            <Pagination nav={nav} next={data.next_cursor} />
          </>
        )
      )}
    </section>
  );
}

function shouldPoll({ job }: { job: Job }) {
  return job.remaining > 0;
}

function Scan({
  session,
  id,
  sha,
}: {
  session: Session;
  id: string;
  sha?: string;
}) {
  const nav = useCursor();
  const [outcome, setOutcome] = useState("");
  const path = base + "/" + id;
  const params = new URLSearchParams();
  if (outcome) params.set("outcome", outcome);
  if (sha) params.set("sha256", sha);
  if (nav.cursor) params.set("cursor", nav.cursor);
  const resultsPath = path + "/results" + (params.size ? "?" + params : "");
  const load = useCallback(
    async (signal: AbortSignal) => {
      // Read the progress first. The last poll then includes all committed results.
      const job = await request<Job>(path, { signal });
      const page = await request<ScanPage>(resultsPath, { signal });
      return { job, page, resultsPath };
    },
    [path, resultsPath],
  );
  const { data, loading, error, refresh, paused } = useData(load, shouldPoll);
  const [cancelling, setCancelling] = useState(false);
  const [issue, setIssue] = useState("");
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);
  async function cancel() {
    const controller = new AbortController();
    active.current = controller;
    setCancelling(true);
    setIssue("");
    try {
      await searchPost<Job>(
        path + "/cancel",
        session.csrf_token,
        {},
        controller.signal,
      );
      if (!controller.signal.aborted) refresh();
    } catch (cause) {
      if (!controller.signal.aborted) setIssue(messageOf(cause));
    } finally {
      if (!controller.signal.aborted) setCancelling(false);
    }
  }

  if (error) return <Notice retry={refresh}>{error}</Notice>;
  if (!data) return <Loading />;
  const { job, page } = data;
  const canCancel =
    session.user.role === "admin" ||
    (session.user.role !== "viewer" && session.user.id === job.author_id);
  return (
    <>
      <section className="panel">
        <div className="row">
          <h2>Проверка YARA · {jobStatus[job.status]}</h2>
          <Refresh onClick={refresh} busy={loading} />
        </div>
        <code>{job.job_id}</code>
        <p>
          {when(job.created_at)} · {job.engine} · Автор{" "}
          <code>{job.author_id}</code>
        </p>
        <progress
          aria-label="Обработано оригиналов"
          value={job.total ? job.total - job.remaining : 1}
          max={job.total || 1}
        />
        <div role="status">
          Всего {job.total} · Совпало {job.matched} · Без совпадений{" "}
          {job.unmatched} · Ошибок {job.errors} · Отменено {job.cancelled} ·
          Осталось {job.remaining}
        </div>
        {job.remaining > 0 && (
          <p>
            Показаны частичные результаты.{" "}
            {paused && "Автообновление приостановлено. Нажмите «Обновить»."}
          </p>
        )}
        {canCancel && job.remaining > 0 && (
          <button
            className="outline"
            disabled={cancelling || loading}
            onClick={cancel}
          >
            Отменить проверку
          </button>
        )}
        {issue && <Notice>{issue}</Notice>}
      </section>
      <section className="panel">
        <div className="row">
          <h2>Результаты по оригиналам</h2>
          {sha ? (
            <a href={jobUrl(id)}>Все результаты проверки</a>
          ) : (
            <label>
              Исход
              <select
                aria-label="Исход"
                value={outcome}
                onChange={(e) => {
                  setOutcome(e.target.value);
                  nav.reset();
                }}
              >
                <option value="">Все</option>
                {Object.entries(outcomes).map(([v, label]) => (
                  <option key={v} value={v}>
                    {label}
                  </option>
                ))}
              </select>
            </label>
          )}
        </div>
        {loading || resultsPath !== data.resultsPath ? (
          <Loading />
        ) : (
          <>
            {!page.items.length && (
              <p>
                {job.remaining ? "Пока нет результатов." : "Нет результатов."}
              </p>
            )}
            <ul className="search-list">
              {page.items.map((r) => (
                <li key={r.sha256}>
                  <div className="row">
                    <strong>{outcomes[r.outcome] ?? r.outcome}</strong>
                    <time dateTime={r.checked_at}>{when(r.checked_at)}</time>
                  </div>
                  <a href={"#/files/" + r.sha256 + "?from=search"}>
                    <code>{r.sha256}</code>
                  </a>
                  {r.rules?.length > 0 && <p>{r.rules.join(", ")}</p>}
                  {r.error_code && <p>{explain(r.error_code)}</p>}
                </li>
              ))}
            </ul>
            <Pagination nav={nav} next={page.next_cursor} />
          </>
        )}
      </section>
    </>
  );
}

export function SearchYara({
  session,
  id,
  sha,
}: {
  session: Session;
  id?: string;
  sha?: string;
}) {
  if (id)
    return (
      <div className="search-view">
        <div className="lib-actions">
          {sha && (
            <a className="back" href={tabUrl("results")}>
              <ArrowLeft />К результатам поиска
            </a>
          )}
          <a className="back" href={tabUrl("yara")}>
            К истории проверок
          </a>
        </div>
        <Scan key={id + (sha ?? "")} session={session} id={id} sha={sha} />
      </div>
    );
  return (
    <div className="search-view">
      {session.user.role === "viewer" ? (
        <p>Запуск проверки доступен с роли аналитика.</p>
      ) : (
        <NewScan csrf={session.csrf_token} />
      )}
      <History />
    </div>
  );
}
