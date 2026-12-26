import { useCallback, useState } from "react";
import {
  ArrowRight,
  ChevronDown,
  ExternalLink,
  GitFork,
  X,
} from "lucide-react";
import { request, type Run } from "./api";
import { Loading, Notice, Pagination, Refresh } from "./common";
import { explain, pending, sizeOf, statusLabel, when } from "./format";
import type { components } from "./schema";
import { useCursor, useData } from "./useData";
import "./graphHistory.css";

type Schema = components["schemas"];
type Scope = { start_id?: string; artifact_id?: string };
type Filter = (scope: Scope) => void;

const kinds: Record<string, string> = {
  Start: "Старт",
  End: "Завершение",
  Merge: "Объединение",
  Jump: "Переход",
  Group: "Группа",
  Return: "Возврат",
  PythonCondition: "Условие Python",
  YaraCondition: "Условие YARA",
  Action: "Действие",
};

const id = (value: string) => value.slice(0, 8);

function parentLabel(
  parent: string,
  page: Schema["StepPage"] | Schema["ResultPage"],
) {
  const row = page.items.find((item) => item.activation_id === parent);
  return row ? "из шага " + row.seq : "от " + id(parent);
}

function Value({ value }: { value: unknown }) {
  return (
    <pre>
      {typeof value === "string" ? value : JSON.stringify(value, null, 2)}
    </pre>
  );
}

function Details({
  run,
  activation,
  onFilter,
}: {
  run: Run;
  activation: string;
  onFilter: Filter;
}) {
  const load = useCallback(
    (signal: AbortSignal) =>
      request<Schema["StepDetail"]>(`/runs/${run.run_id}/steps/${activation}`, {
        signal,
      }),
    [activation, run.run_id],
  );
  const live = pending(run);
  const poll = useCallback(() => live, [live]);
  const { data, loading, error, refresh } = useData(load, poll);
  const step = data?.step;
  return (
    <div className="step-detail">
      {error && <Notice retry={refresh}>{error}</Notice>}
      {loading && !data && <Loading />}
      {step && (
        <>
          {step.error_code && (
            <Notice warning>{explain(step.error_code)}</Notice>
          )}
          {step.reason && (
            <p>
              {step.reason === "empty_output"
                ? "Действие завершило ветку без выдачи файлов."
                : step.reason}
            </p>
          )}
          <dl className="pairs">
            <dt>Активация</dt>
            <dd>
              <code>{step.activation_id}</code>
            </dd>
            {step.parent_activation_id && (
              <>
                <dt>Родитель</dt>
                <dd>
                  <code>{step.parent_activation_id}</code>
                </dd>
              </>
            )}
            {step.in_edge_id && (
              <>
                <dt>Вход</dt>
                <dd>
                  <code>{step.in_edge_id}</code>
                </dd>
              </>
            )}
            {step.instance_path.length > 0 && (
              <>
                <dt>Группы</dt>
                <dd>{step.instance_path.join(" / ")}</dd>
              </>
            )}
            {step.module_id && (
              <>
                <dt>Модуль</dt>
                <dd>
                  {step.module_name || step.module_id}
                  {step.module_version ? " · v" + step.module_version : ""}
                </dd>
              </>
            )}
            <dt>Начало</dt>
            <dd>{when(step.started_at)}</dd>
            <dt>Окончание</dt>
            <dd>{when(step.finished_at)}</dd>
          </dl>
          {step.output != null && (
            <>
              <strong>Ответ узла</strong>
              <Value value={step.output} />
            </>
          )}
          {data.artifacts.map((file) => (
            <div className="step-file" key={file.artifact_id}>
              <strong>
                {file.artifact_id === step.artifact_id
                  ? "Входной файл"
                  : file.emit
                    ? "Выданный файл"
                    : "Промежуточный файл"}
              </strong>
              <div>
                <bdi>{file.label}</bdi> · {sizeOf(file.size)} · {file.format}
              </div>
              <code>SHA-256 · {file.sha256}</code>
              <div className="subtle">ID {file.artifact_id}</div>
              {file.parent_artifact_id && (
                <div className="subtle">Из {file.parent_artifact_id}</div>
              )}
              <button
                className="plain"
                onClick={() => onFilter({ artifact_id: file.artifact_id })}
              >
                Шаги с этим файлом
              </button>
            </div>
          ))}
          <button
            className="plain"
            onClick={() => onFilter({ start_id: step.start_id })}
          >
            Только старт «{step.start_id}»
          </button>
        </>
      )}
    </div>
  );
}

function Timeline({
  run,
  results,
  scope,
  onFilter,
}: {
  run: Run;
  results: boolean;
  scope: Scope;
  onFilter: Filter;
}) {
  const nav = useCursor();
  const [selected, select] = useState("");
  const endpoint = results ? "results" : "steps";
  const query = new URLSearchParams({
    limit: "15",
    ...scope,
    ...(nav.cursor && { cursor: nav.cursor }),
  });
  const path = `/runs/${run.run_id}/${endpoint}?${query}`;
  const load = useCallback(
    (signal: AbortSignal) =>
      request<Schema["StepPage"] | Schema["ResultPage"]>(path, { signal }),
    [path],
  );
  const live = pending(run);
  const poll = useCallback(() => live, [live]);
  const { data, error, loading, refresh } = useData(load, poll);
  return (
    <>
      <div className="row">
        {data?.graph_id && (
          <a
            className="version"
            href={`/api/v1/graphs/${data.graph_id}/versions/${run.version}`}
            target="_blank"
            rel="noreferrer"
          >
            Версия графа <code>{id(run.version)}</code> <ExternalLink />
          </a>
        )}
        <Refresh onClick={refresh} busy={loading} />
      </div>
      {error && <Notice retry={refresh}>{error}</Notice>}
      {loading && <Loading />}
      {data && !loading && (
        <>
          {!data.items.length && (
            <p>
              {results ? "Нет результатов действий." : "Нет шагов для показа."}
            </p>
          )}
          <ol className="graph-timeline">
            {data.items.map((row) => {
              const expanded = selected === row.activation_id;
              return (
                <li key={row.activation_id}>
                  {"status" in row ? (
                    <button
                      className="step-head"
                      aria-expanded={expanded}
                      onClick={() => select(expanded ? "" : row.activation_id)}
                    >
                      <span className="step-index">{row.seq}</span>
                      <span className="step-name">
                        <strong>
                          <bdi>{row.node_id}</bdi>
                        </strong>
                        <span>
                          {kinds[row.kind] ?? row.kind} · {row.start_id}
                          {row.parent_activation_id &&
                            " · " + parentLabel(row.parent_activation_id, data)}
                        </span>
                        <span>
                          {row.module_name && row.module_name + " · "}вход{" "}
                          <code>{id(row.artifact_id)}</code>
                        </span>
                      </span>
                      <span className="step-route">
                        <span>
                          {row.port && (
                            <>
                              <ArrowRight />
                              {row.port}
                            </>
                          )}
                        </span>
                        <span className={"step-state " + row.status}>
                          {statusLabel[row.status as Run["status"]] ??
                            "Отменён"}
                        </span>
                      </span>
                      <ChevronDown />
                    </button>
                  ) : (
                    <div className="action-value">
                      <strong>
                        {row.node_id} · {row.module_name || row.module_id}{" "}
                        {row.module_version && "v" + row.module_version}
                      </strong>
                      <div className="subtle">
                        {row.kind === "text" ? "Текст" : "JSON"} · вход{" "}
                        <code>{id(row.artifact_id)}</code>
                      </div>
                      <Value value={row.value} />
                      <button
                        className="plain"
                        aria-expanded={expanded}
                        onClick={() =>
                          select(expanded ? "" : row.activation_id)
                        }
                      >
                        Происхождение <ChevronDown />
                      </button>
                    </div>
                  )}
                  {expanded && (
                    <Details
                      run={run}
                      activation={selected}
                      onFilter={onFilter}
                    />
                  )}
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

export function GraphHistory({ run }: { run: Run }) {
  const [open, setOpen] = useState(false);
  const [results, setResults] = useState(false);
  const [scope, setScope] = useState<Scope>({});
  return (
    <div className="graph-history">
      <button
        className="plain"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
      >
        <GitFork />
        Трасса и результаты
        <ChevronDown />
      </button>
      {!open && (
        <span className="version" title={run.version}>
          {" "}
          · {id(run.version)}
        </span>
      )}
      {open && (
        <>
          <div className="trace-switch">
            <button aria-pressed={!results} onClick={() => setResults(false)}>
              Шаги
            </button>
            <button aria-pressed={results} onClick={() => setResults(true)}>
              Результаты действий
            </button>
          </div>
          {(scope.start_id || scope.artifact_id) && (
            <button
              className="plain"
              aria-label="Сбросить фильтр"
              onClick={() => setScope({})}
            >
              {scope.start_id
                ? "Старт · " + scope.start_id
                : "Вход · " + id(scope.artifact_id!)}
              <X />
            </button>
          )}
          <Timeline
            key={JSON.stringify([scope, results])}
            run={run}
            results={results}
            scope={scope}
            onFilter={setScope}
          />
        </>
      )}
    </div>
  );
}
