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
import { YaraPathDialog } from "./YaraPathDialog";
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

function stepLabel(
  snapshot: Schema["GraphSnapshot"],
  step: Schema["GraphStep"],
) {
  let doc = snapshot.root;
  for (const occurrence of step.instance_path) {
    const version = doc.nodes.find((node) => node.id === occurrence)?.group_id;
    const group = version && snapshot.groups[version];
    if (!group) return step.node_id;
    doc = group;
  }
  return (
    doc.nodes.find((node) => node.id === step.node_id)?.name || step.node_id
  );
}

function parentLabel(
  parent: string,
  page: Schema["StepPage"] | Schema["ResultPage"],
) {
  const row = page.items.find((item) => item.activation_id === parent);
  return row ? "из шага " + row.seq : "от " + id(parent);
}

function Value({ value }: { value: unknown }) {
  const [characters, setCharacters] = useState(8192);
  const text =
    typeof value === "string" ? value : JSON.stringify(value, null, 2);
  return (
    <>
      <pre>{text?.slice(0, characters)}</pre>
      {text && text.length > characters && (
        <button
          className="plain"
          onClick={() => setCharacters(characters + 8192)}
        >
          Показать ещё · {characters.toLocaleString("ru-RU")} из{" "}
          {text.length.toLocaleString("ru-RU")} символов
        </button>
      )}
    </>
  );
}

function graphLink(run: Run, graphId: string, activation?: string) {
  const query = new URLSearchParams({ run: run.run_id });
  if (activation) query.set("step", activation);
  return `#/graphs/${graphId}/versions/${run.version}?${query}`;
}

function stepDuration(step: Schema["GraphStep"]) {
  if (!step.started_at || !step.finished_at) return "—";
  const ms = Date.parse(step.finished_at) - Date.parse(step.started_at);
  return Number.isFinite(ms) && ms >= 0
    ? ms.toLocaleString("ru-RU") + " мс"
    : "—";
}

function Details({
  run,
  activation,
  csrf,
  onFilter,
}: {
  run: Run;
  activation: string;
  csrf?: string;
  onFilter: Filter;
}) {
  const [ancestors, setAncestors] = useState<string[]>([]);
  const current = ancestors.at(-1) ?? activation;
  return (
    <div className="step-detail">
      {ancestors.length > 0 && (
        <button
          className="plain"
          onClick={() => setAncestors(ancestors.slice(0, -1))}
        >
          Вернуться к дочернему шагу
        </button>
      )}
      <StepBody
        key={current}
        run={run}
        activation={current}
        csrf={csrf}
        onFilter={onFilter}
        onParent={(parent) => setAncestors([...ancestors, parent])}
      />
    </div>
  );
}

function StepBody({
  run,
  activation,
  csrf,
  onFilter,
  onParent,
}: {
  run: Run;
  activation: string;
  csrf?: string;
  onFilter: Filter;
  onParent: (activation: string) => void;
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
  const label = data && step ? stepLabel(data.snapshot, step) : undefined;
  const [yara, setYara] = useState(false);
  const terminal =
    step?.finished_at &&
    (step.status === "succeeded" || step.status === "failed") &&
    (step.kind === "End" ||
      (step.kind === "Action" && step.reason === "empty_output"));
  const actionMode =
    step?.kind === "Action" &&
    step.output &&
    typeof step.output === "object" &&
    "mode" in step.output
      ? step.output.mode
      : undefined;
  return (
    <>
      {error && <Notice retry={refresh}>{error}</Notice>}
      {loading && !data && <Loading />}
      {data && step && (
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
            <dt>Узел</dt>
            <dd>
              <bdi>{label}</bdi> · {kinds[step.kind] ?? step.kind}
            </dd>
            {label !== step.node_id && (
              <>
                <dt>ID узла</dt>
                <dd>
                  <code>{step.node_id}</code>
                </dd>
              </>
            )}
            <dt>Старт</dt>
            <dd>
              <bdi>{step.start_id}</bdi>
            </dd>
            <dt>Активация</dt>
            <dd>
              <code>{step.activation_id}</code>
            </dd>
            {step.parent_activation_id && (
              <>
                <dt>Родитель</dt>
                <dd>
                  <button
                    className="plain"
                    onClick={() =>
                      step.parent_activation_id &&
                      onParent(step.parent_activation_id)
                    }
                  >
                    Открыть шаг <code>{id(step.parent_activation_id)}</code>
                  </button>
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
            {step.port && (
              <>
                <dt>Выход</dt>
                <dd>
                  <code>{step.port}</code>
                </dd>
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
            <dt>Длительность</dt>
            <dd>{stepDuration(step)}</dd>
          </dl>
          {actionMode === "keep" && (
            <p>Действие передало тот же входной файл.</p>
          )}
          {actionMode === "replace" && (
            <p>
              Действие заменило вход. Выданных файлов ·{" "}
              {
                data.artifacts.filter(
                  (artifact) =>
                    artifact.producer_activation_id === activation &&
                    artifact.emit,
                ).length
              }
            </p>
          )}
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
                <div className="subtle">
                  Родитель · {file.parent_artifact_id}
                  <br />
                  Глубина распаковки · {file.depth} · номер вложения{" "}
                  {file.ordinal + 1}
                </div>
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
          <div className="step-links">
            {data.snapshot.root.graph_id && (
              <a
                className="version"
                href={graphLink(run, data.snapshot.root.graph_id, activation)}
              >
                Открыть шаг на схеме <ExternalLink />
              </a>
            )}
            {csrf && terminal && (
              <button
                className="outline"
                type="button"
                onClick={() => setYara(true)}
              >
                Собрать YARA до корня
              </button>
            )}
          </div>
          {csrf && yara && (
            <YaraPathDialog
              csrf={csrf}
              selection={{ run_id: run.run_id, activation_id: activation }}
              snapshot={data.snapshot}
              startId={step.start_id}
              onClose={() => setYara(false)}
            />
          )}
        </>
      )}
    </>
  );
}

function Timeline({
  run,
  results,
  scope,
  csrf,
  activationId,
  onFilter,
}: {
  run: Run;
  results: boolean;
  scope: Scope;
  csrf?: string;
  activationId?: string;
  onFilter: Filter;
}) {
  const nav = useCursor();
  const [selected, select] = useState(activationId ?? "");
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
          <div className="step-links">
            <a
              className="version"
              href={`/api/v1/graphs/${data.graph_id}/versions/${run.version}`}
              target="_blank"
              rel="noreferrer"
            >
              Версия графа <code>{id(run.version)}</code> <ExternalLink />
            </a>
            <a
              className="version"
              href={graphLink(run, data.graph_id, selected)}
            >
              Открыть схему <ExternalLink />
            </a>
          </div>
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
                          <bdi className="step-identifier" title={row.node_id}>
                            {row.node_id}
                          </bdi>
                        </strong>
                        <span>
                          {kinds[row.kind] ?? row.kind} ·{" "}
                          <span title={row.start_id}>{id(row.start_id)}</span>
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
                        <bdi className="step-identifier" title={row.node_id}>
                          {row.node_id}
                        </bdi>{" "}
                        · {row.module_name || row.module_id}{" "}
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
                      key={selected}
                      run={run}
                      activation={selected}
                      csrf={csrf}
                      onFilter={onFilter}
                    />
                  )}
                </li>
              );
            })}
          </ol>
          {selected &&
            !data.items.some((item) => item.activation_id === selected) && (
              <Details
                key={selected}
                run={run}
                activation={selected}
                csrf={csrf}
                onFilter={onFilter}
              />
            )}
          <Pagination
            nav={nav}
            next={data.next_cursor}
            onNavigate={() => select("")}
          />
        </>
      )}
    </>
  );
}

export function GraphHistory({
  run,
  csrf,
  initialOpen = false,
  activationId,
}: {
  run: Run;
  csrf?: string;
  initialOpen?: boolean;
  activationId?: string;
}) {
  const [open, setOpen] = useState(initialOpen);
  const [results, setResults] = useState(false);
  const [scope, setScope] = useState<Scope>({});
  const initialActivation =
    !scope.start_id && !scope.artifact_id && !results
      ? activationId
      : undefined;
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
            key={JSON.stringify([scope, results, initialActivation])}
            run={run}
            results={results}
            scope={scope}
            csrf={csrf}
            activationId={initialActivation}
            onFilter={setScope}
          />
        </>
      )}
    </div>
  );
}
