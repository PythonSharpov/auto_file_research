import { useCallback, useMemo, useRef, useState } from "react";
import { ArrowDownToLine, Copy } from "lucide-react";
import { request } from "./api";
import { Loading, Modal, Notice } from "./common";
import { explain } from "./format";
import type { components, operations } from "./schema";
import { useData } from "./useData";
import { chooseYaraEdge, yaraSourceFile } from "./yaraPathModel";
import "./yaraPath.css";

type Schema = components["schemas"];
type PathEdge = Schema["PathEdge"];
type PathChoice = Schema["PathChoice"];
type Snapshot = Pick<Schema["GraphSnapshot"], "root" | "groups">;
type PathResponse =
  operations["post_yara_paths"]["responses"][200]["content"]["application/json"];
type Assembly =
  operations["post_yara_assemble"]["responses"][200]["content"]["application/json"];
export type YaraSelection = Omit<
  Schema["YaraSelection"],
  "path" | "cursor" | "limit" | "validate"
>;

type DialogProps = {
  csrf: string;
  selection: YaraSelection;
  snapshot?: Snapshot;
  startId?: string;
  onClose: () => void;
};

function post<T>(
  method: "paths" | "assemble",
  csrf: string,
  body: Schema["YaraSelection"],
  signal: AbortSignal,
) {
  return request<T>("/yara/" + method, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
    body: JSON.stringify(body),
    signal,
  });
}

function indexSnapshot(snapshot?: Snapshot) {
  const indexes = new Map(
    [snapshot?.root, ...Object.values(snapshot?.groups ?? {})]
      .filter((document) => document !== undefined)
      .map((document) => [
        document,
        {
          nodes: new Map((document.nodes ?? []).map((item) => [item.id, item])),
          edges: new Map((document.edges ?? []).map((item) => [item.id, item])),
          areas: new Map(
            (document.areas ?? []).map((item) => [item.id, item.name]),
          ),
        },
      ]),
  );
  const root = snapshot && indexes.get(snapshot.root);
  function local(path: string[]) {
    let index = root;
    for (const id of path ?? []) {
      const version = index?.nodes.get(id)?.group_id;
      const group = version && snapshot?.groups[version];
      index = group ? indexes.get(group) : undefined;
    }
    return index;
  }
  function edgeLabel(hop: PathEdge, choice?: PathChoice) {
    const index = local(hop.instance_path);
    const edge = index?.edges.get(hop.edge_id);
    const nodeId = choice?.from_id ?? edge?.from_id;
    const node = nodeId && index?.nodes.get(nodeId);
    const area = choice?.area_id ?? (node ? node.area_id : "");
    const port = choice?.port ?? edge?.port;
    return {
      node: (node && node.name) || nodeId || hop.edge_id,
      port,
      area: (area && index?.areas.get(area)) || area,
      instance: (hop.instance_path ?? []).join(" / "),
      isStart: Boolean(node && node.kind === "Start"),
    };
  }
  return {
    edgeLabel,
    startLabel: (id: string) => root?.nodes.get(id)?.name || id,
  };
}

type EdgeLabel = ReturnType<typeof indexSnapshot>["edgeLabel"];

function Route({
  path,
  edgeLabel,
  start,
}: {
  path: PathEdge[];
  edgeLabel: EdgeLabel;
  start: string;
}) {
  const [visible, setVisible] = useState(25);
  if (!path.length) return null;
  return (
    <details className="yara-route">
      <summary>
        Путь от листа · {path.length} переходов
        {start && " · старт «" + start + "»"}
      </summary>
      <ol>
        {path.slice(0, visible).map((hop) => {
          const label = edgeLabel(hop);
          return (
            <li key={JSON.stringify([hop.instance_path, hop.edge_id])}>
              <bdi>{label.node}</bdi>
              {label.port && (
                <>
                  {" "}
                  · <code>{label.port}</code>
                </>
              )}
              {label.area && (
                <>
                  {" "}
                  · область <bdi>{label.area}</bdi>
                </>
              )}
              {label.instance && (
                <>
                  {" "}
                  · вхождение <bdi>{label.instance}</bdi>
                </>
              )}
              {label.node !== hop.edge_id && (
                <>
                  {" "}
                  · <code>{hop.edge_id}</code>
                </>
              )}
            </li>
          );
        })}
      </ol>
      {visible < path.length && (
        <button className="plain" onClick={() => setVisible(visible + 25)}>
          Показать следующие переходы
        </button>
      )}
    </details>
  );
}

function Validation({ id }: { id: string }) {
  const load = useCallback(
    (signal: AbortSignal) =>
      request<Schema["Operation"]>("/yara/checks/" + id, { signal }),
    [id],
  );
  const { data, error, paused, refresh } = useData(
    load,
    useCallback(
      (op: Schema["Operation"]) =>
        op.status === "queued" || op.status === "running",
      [],
    ),
  );
  if (error) return <Notice retry={refresh}>{error}</Notice>;
  if (!data || data.status === "queued" || data.status === "running")
    return (
      <div className="row" role="status">
        Ожидается результат проверки YARA.
        {paused && (
          <button className="plain" onClick={refresh}>
            Обновить
          </button>
        )}
      </div>
    );
  return data.status === "succeeded" ? (
    <p role="status">Объединённый текст компилируется.</p>
  ) : (
    <Notice warning>
      Проверка YARA ·{" "}
      {explain(data.result?.error_code || data.error_code || data.status)}
      {data.result?.line && <> · строка {data.result.line}</>}
    </Notice>
  );
}

function Export({
  result,
  edgeLabel,
  start,
}: {
  result: Assembly;
  edgeLabel: EdgeLabel;
  start: string;
}) {
  const preview = useRef<HTMLPreElement>(null);
  const [copyStatus, setCopyStatus] = useState("");

  async function copy() {
    try {
      await navigator.clipboard.writeText(result.text);
      setCopyStatus("Исходник скопирован");
    } catch {
      if (preview.current) {
        preview.current.focus();
        const range = document.createRange();
        range.selectNodeContents(preview.current);
        const selection = window.getSelection();
        selection?.removeAllRanges();
        selection?.addRange(range);
      }
      setCopyStatus("Скопируйте выделенный исходник вручную");
    }
  }

  function download() {
    const url = URL.createObjectURL(yaraSourceFile(result.text));
    const link = document.createElement("a");
    link.href = url;
    link.download = "afr-правила.yar";
    document.body.append(link);
    link.click();
    link.remove();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  return (
    <>
      <Route path={result.path} start={start} edgeLabel={edgeLabel} />
      {result.code === "no_rules" ? (
        <p role="status">На выбранном пути нет условий YARA.</p>
      ) : (
        <>
          <details>
            <summary>Версии правил · {result.versions.length}</summary>
            <ol>
              {result.versions.map((rule, index) => (
                <li key={index}>
                  <bdi>{String(rule.name ?? rule.id ?? "")}</bdi> · версия{" "}
                  {String(rule.version ?? "")} ·{" "}
                  <code>{String(rule.id ?? "")}</code>
                </li>
              ))}
            </ol>
          </details>
          {result.warnings
            .filter((warning) => warning !== "no_rules")
            .map((warning) => (
              <Notice key={warning} warning>
                {warning.startsWith("duplicate_name:")
                  ? "Повторяется имя правила «" +
                    warning.slice("duplicate_name:".length) +
                    "»."
                  : explain(warning)}
              </Notice>
            ))}
          {result.operation_id && <Validation id={result.operation_id} />}
          {result.validation === "unavailable" && (
            <Notice warning>
              Размер исходника превышает предел проверки YARA.
            </Notice>
          )}
          <pre ref={preview} tabIndex={0} aria-label="Исходный текст YARA">
            {result.text}
          </pre>
          <div className="actions">
            <button
              type="button"
              className="outline"
              onClick={() => void copy()}
            >
              <Copy /> Копировать
            </button>
            <button type="button" className="primary" onClick={download}>
              <ArrowDownToLine /> Скачать .yar
            </button>
          </div>
          {copyStatus && <p role="status">{copyStatus}</p>}
        </>
      )}
    </>
  );
}

function ConfirmedPath({
  csrf,
  selection,
  path,
  edgeLabel,
  start,
}: {
  csrf: string;
  selection: YaraSelection;
  path: PathEdge[];
  edgeLabel: EdgeLabel;
  start: string;
}) {
  const [validate, setValidate] = useState(false);
  const [requested, setRequested] = useState<{ validate: boolean }>();
  const load = useCallback(
    (signal: AbortSignal) =>
      post<Assembly>(
        "assemble",
        csrf,
        {
          ...selection,
          ...(selection.run_id ? {} : { path }),
          validate: requested?.validate,
        },
        signal,
      ),
    [csrf, selection, path, requested],
  );
  return requested ? (
    <AssembledYara load={load} edgeLabel={edgeLabel} start={start} />
  ) : (
    <>
      <Route path={path} edgeLabel={edgeLabel} start={start} />
      <div className="actions yara-confirm">
        <label>
          <input
            type="checkbox"
            checked={validate}
            onChange={(event) => setValidate(event.target.checked)}
          />
          Проверить компиляцию
        </label>
        <button
          className="primary"
          type="button"
          onClick={() => setRequested({ validate })}
        >
          Собрать исходники
        </button>
      </div>
    </>
  );
}

function AssembledYara({
  load,
  edgeLabel,
  start,
}: {
  load: (signal: AbortSignal) => Promise<Assembly>;
  edgeLabel: EdgeLabel;
  start: string;
}) {
  const { data, loading, error, refresh } = useData(load);
  if (error) return <Notice retry={refresh}>{error}</Notice>;
  if (loading || !data) return <Loading />;
  return <Export result={data} edgeLabel={edgeLabel} start={start} />;
}

function PathPicker({
  csrf,
  selection,
  snapshot,
  startId,
}: Omit<DialogProps, "onClose">) {
  const [choices, setChoices] = useState<PathEdge[][]>([]);
  const [pages, setPages] = useState([0]);
  const cursor = pages.at(-1) ?? 0;
  const choice = choices.at(-1);
  const { edgeLabel, startLabel } = useMemo(
    () => indexSnapshot(snapshot),
    [snapshot],
  );
  const load = useCallback(
    async (signal: AbortSignal) => ({
      choice,
      cursor,
      response: await post<PathResponse>(
        "paths",
        csrf,
        {
          ...selection,
          ...(!selection.run_id && {
            path: choice,
            cursor,
            limit: 12,
          }),
        },
        signal,
      ),
    }),
    [choice, csrf, cursor, selection],
  );
  const { data, error, loading, refresh } = useData(load);
  const current =
    data && data.choice === choice && data.cursor === cursor
      ? data.response
      : undefined;
  const last = current?.complete && current.path.at(-1);
  const startEdge = last && edgeLabel(last);
  const start = startId
    ? startLabel(startId)
    : startEdge && startEdge.isStart
      ? startEdge.node
      : "";

  return (
    <>
      <p>
        Исходники соединяются от листа к старту. Логика условий графа в выгрузку
        не переносится.
      </p>
      {choices.length > 0 && (
        <button
          type="button"
          className="plain"
          onClick={() => {
            setChoices(choices.slice(0, -1));
            setPages([0]);
          }}
        >
          Вернуться к предыдущему выбору
        </button>
      )}
      {error && <Notice retry={refresh}>{error}</Notice>}
      {!error && (loading || !current) && <Loading />}
      {!error &&
        current &&
        !loading &&
        (current.complete ? (
          <ConfirmedPath
            csrf={csrf}
            selection={selection}
            path={current.path}
            edgeLabel={edgeLabel}
            start={start}
          />
        ) : (
          <>
            <Route path={current.path} edgeLabel={edgeLabel} start={start} />
            <h3>Выберите предыдущее ребро</h3>
            <ul className="yara-choices">
              {current.options.map((option) => {
                const label = edgeLabel(option, option);
                return (
                  <li
                    key={JSON.stringify([option.instance_path, option.edge_id])}
                  >
                    <button
                      className="outline"
                      type="button"
                      onClick={() => {
                        setChoices([
                          ...choices,
                          chooseYaraEdge(current.path, option),
                        ]);
                        setPages([0]);
                      }}
                    >
                      <strong>
                        <bdi>{label.node}</bdi> · {label.port}
                      </strong>
                      <small>
                        {label.area && (
                          <>
                            Область <bdi>{label.area}</bdi> ·{" "}
                          </>
                        )}
                        {label.instance && (
                          <>
                            Вхождение <bdi>{label.instance}</bdi> ·{" "}
                          </>
                        )}
                        Ребро <code>{option.edge_id}</code>
                      </small>
                    </button>
                  </li>
                );
              })}
            </ul>
            {(cursor > 0 || current.next_cursor != null) && (
              <nav className="actions" aria-label="Страницы рёбер">
                <button
                  className="outline"
                  disabled={cursor === 0}
                  onClick={() => setPages(pages.slice(0, -1))}
                >
                  Предыдущие рёбра
                </button>
                <button
                  className="outline"
                  disabled={current.next_cursor == null}
                  onClick={() => {
                    if (current.next_cursor != null)
                      setPages([...pages, current.next_cursor]);
                  }}
                >
                  Следующие рёбра
                </button>
              </nav>
            )}
          </>
        ))}
    </>
  );
}

export function YaraPathDialog({ onClose, ...props }: DialogProps) {
  return (
    <Modal title="Собрать YARA до корня" onClose={onClose}>
      <div className="yara-path">
        <PathPicker key={JSON.stringify(props.selection)} {...props} />
      </div>
    </Modal>
  );
}
