import { useEffect, useMemo, useRef, useState } from "react";
import {
  appendCondition,
  conditionFallback,
  OrderedConditionsError,
  reorderCondition,
  rewireConditions,
  type ConditionKind,
} from "./orderedConditionsModel";
import type { components } from "./schema";
import "./orderedConditions.css";

type Document = components["schemas"]["GraphDocument"];
type Node = components["schemas"]["GraphNode"];
type OrderedSet = components["schemas"]["OrderedSet"];
type Dependency = components["schemas"]["GraphDependency"];

interface Props {
  document: Document;
  nodeId: string;
  ports: readonly string[];
  editable: boolean;
  onChange: (document: Document) => void;
  onFocusNode: (id: string) => void;
  onFocusEdge?: (id: string) => void;
  dependencies?: Record<string, Dependency>;
}

const rowHeight = 64;
const viewportHeight = 352;
const overscan = 4;
const fixedPorts = ["Match", "Error"];

function nodeLabel(node?: Node) {
  return node?.name || node?.id || "Без цели";
}

function dependencyLabel(dependencies: Props["dependencies"], id: string) {
  const entry = dependencies?.[id];
  return entry ? `${entry.name} · v${entry.version}` : id;
}

function Targets({ nodes }: { nodes: Node[] }) {
  return nodes.map((node) => (
    <option value={node.id} key={node.id}>
      {nodeLabel(node)} — {node.id}
    </option>
  ));
}

export function OrderedConditions(props: Props) {
  return (
    <ConditionsForNode
      key={JSON.stringify([props.document.graph_id, props.nodeId])}
      {...props}
    />
  );
}

function ConditionsForNode(props: Props) {
  const { document, nodeId, ports, editable, onFocusNode, onFocusEdge } = props;
  const [open, setOpen] = useState(false);
  const inherited = document.ordered_sets.find((set) =>
    set.conditions.includes(nodeId),
  );
  const allowed = ports.filter((port) => !(inherited && port === "Default"));
  const ownsSet = document.ordered_sets.some((set) => set.from_id === nodeId);
  if (!inherited && !ownsSet && (!editable || !allowed.length)) return null;

  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        {inherited || ownsSet ? "Таблица условий" : "Добавить условие"}
      </button>
      {open && (
        <ConditionsDialog
          {...props}
          ports={allowed}
          inherited={inherited}
          onClose={() => setOpen(false)}
          onFocusNode={(id) => {
            setOpen(false);
            onFocusNode(id);
          }}
          onFocusEdge={
            onFocusEdge &&
            ((id) => {
              setOpen(false);
              onFocusEdge(id);
            })
          }
        />
      )}
    </>
  );
}

function ConditionsDialog({
  document,
  nodeId,
  ports,
  inherited,
  editable,
  dependencies,
  onChange,
  onFocusNode,
  onFocusEdge,
  onClose,
}: Props & { inherited?: OrderedSet; onClose: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [selection, setSelection] = useState(
    inherited ? "row" : `port:${ports[0] ?? ""}`,
  );
  const visiblePorts = ports.filter(
    (name) =>
      editable ||
      document.ordered_sets.some(
        (set) => set.from_id === nodeId && set.port === name,
      ),
  );
  const actualSelection =
    selection === "row" ||
    visiblePorts.includes(selection.slice("port:".length))
      ? selection
      : `port:${visiblePorts[0] ?? ""}`;
  const port = actualSelection.slice("port:".length);
  const set =
    actualSelection === "row"
      ? inherited
      : document.ordered_sets.find(
          (item) => item.from_id === nodeId && item.port === port,
        );
  const parent = set?.from_id ?? nodeId;
  const parentNode = document.nodes.find((node) => node.id === parent);

  useEffect(() => {
    if (!dialog.current?.open) dialog.current?.showModal();
  }, []);

  return (
    <dialog
      ref={dialog}
      className="conditions-dialog"
      aria-label="Упорядоченные условия"
      onClose={onClose}
    >
      <header className="conditions-toolbar">
        <div>
          <h2>Упорядоченные условия</h2>
          <p>
            Проверки идут по приоритету. Default ведёт к следующей строке,
            первое совпадение завершает выбор.
          </p>
        </div>
        <button type="button" onClick={() => dialog.current?.close()}>
          Закрыть
        </button>
      </header>
      <div className="conditions-toolbar">
        <label>
          Выход
          <select
            value={actualSelection}
            onChange={(event) => setSelection(event.target.value)}
          >
            {inherited && (
              <option value="row">Родитель таблицы · {inherited.port}</option>
            )}
            {visiblePorts.map((name) => (
              <option value={`port:${name}`} key={name}>
                {name}
              </option>
            ))}
          </select>
        </label>
        <button type="button" onClick={() => onFocusNode(parent)}>
          {nodeLabel(parentNode)}
        </button>
      </div>
      <ConditionTable
        key={actualSelection}
        document={document}
        nodeId={nodeId}
        parent={parent}
        port={set?.port ?? port}
        set={set}
        editable={editable}
        dependencies={dependencies}
        onChange={onChange}
        onFocusNode={onFocusNode}
        onFocusEdge={onFocusEdge}
      />
    </dialog>
  );
}

function ConditionTable({
  document,
  nodeId,
  parent,
  port,
  set,
  editable,
  dependencies,
  onChange,
  onFocusNode,
  onFocusEdge,
}: Omit<Props, "ports"> & { parent: string; port: string; set?: OrderedSet }) {
  const [kind, setKind] = useState<ConditionKind>("YaraCondition");
  const [fallbackId, setFallbackId] = useState("");
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [bulkPort, setBulkPort] = useState("Match");
  const [bulkTarget, setBulkTarget] = useState("");
  const [preview, setPreview] = useState<
    ReturnType<typeof rewireConditions> & { base: Document }
  >();
  const [error, setError] = useState<OrderedConditionsError>();
  const [jumpPosition, setJumpPosition] = useState("");
  const selectedPosition = Math.max(0, set?.conditions.indexOf(nodeId) ?? 0);
  const [scrollTop, setScrollTop] = useState(selectedPosition * rowHeight);
  const viewport = useRef<HTMLDivElement>(null);

  const nodes = useMemo(
    () => new Map(document.nodes.map((node) => [node.id, node])),
    [document.nodes],
  );
  const outgoing = useMemo(() => {
    const map = new Map<string, Map<string, string>>();
    for (const edge of document.edges) {
      const routes = map.get(edge.from_id) ?? new Map<string, string>();
      routes.set(edge.port, edge.to_id);
      map.set(edge.from_id, routes);
    }
    return map;
  }, [document.edges]);
  const rows = useMemo(
    () =>
      (set?.conditions ?? []).map((id, index) => {
        const node = nodes.get(id);
        const type =
          node?.kind === "YaraCondition"
            ? "YARA"
            : node?.kind === "PythonCondition"
              ? "Python"
              : "Неизвестный тип";
        const refs = node?.module_id
          ? [node.module_id]
          : (node?.rule_ids ?? []);
        const names = refs
          .map((id) => dependencyLabel(dependencies, id))
          .join(", ");
        const routes = node?.module_id
          ? (dependencies?.[node.module_id]?.routes ?? [])
          : [];
        return {
          id,
          index,
          node,
          type,
          names,
          routes: [...new Set([...fixedPorts, ...routes])],
        };
      }),
    [dependencies, nodes, set?.conditions],
  );
  const needle = filter.trim().toLocaleLowerCase();
  const shown = rows.filter(({ id, type, names, node }) =>
    `${id} ${nodeLabel(node)} ${type} ${names} ${node?.policy ?? ""}`
      .toLocaleLowerCase()
      .includes(needle),
  );
  const inSet = new Set(set?.conditions);
  const middleRows = new Set(
    document.ordered_sets.flatMap((item) => item.conditions.slice(1)),
  );
  const targets = document.nodes.filter(
    (node) =>
      node.kind !== "Start" &&
      node.id !== document.entry_id &&
      !inSet.has(node.id) &&
      !middleRows.has(node.id),
  );
  const knownFallback = set?.fallback_id ?? outgoing.get(parent)?.get(port);
  const checked = rows.filter((row) => selected.has(row.id));
  const commonPorts =
    checked[0]?.routes.filter((route) =>
      checked.every((row) => row.routes.includes(route)),
    ) ?? fixedPorts;
  const effectivePort = commonPorts.includes(bulkPort)
    ? bulkPort
    : (commonPorts[0] ?? "");
  const count = Math.ceil(viewportHeight / rowHeight) + 2 * overscan;
  const start = Math.min(
    Math.max(0, shown.length - count),
    Math.max(0, Math.floor(scrollTop / rowHeight) - overscan),
  );
  const end = Math.min(shown.length, start + count);

  useEffect(() => {
    viewport.current?.scrollTo({ top: selectedPosition * rowHeight });
  }, [selectedPosition]);

  function attempt(work: () => void) {
    setError(undefined);
    try {
      work();
    } catch (error) {
      if (!(error instanceof OrderedConditionsError)) throw error;
      setError(error);
    }
  }

  function move(rowId: string, position: number) {
    if (set && !needle && editable)
      attempt(() =>
        onChange(reorderCondition(document, set.id, rowId, position)),
      );
  }

  function changeSelection(ids: Set<string>) {
    setSelected(ids);
    setPreview(undefined);
  }

  function goToPosition() {
    const index = shown.findIndex(
      (row) => row.index + 1 === Number(jumpPosition),
    );
    if (index >= 0) viewport.current?.scrollTo({ top: index * rowHeight });
  }

  return (
    <div className="conditions-content">
      {editable && (
        <div className="conditions-toolbar">
          <label>
            Новая строка
            <select
              value={kind}
              onChange={(event) => setKind(event.target.value as ConditionKind)}
            >
              <option value="YaraCondition">Условие YARA</option>
              <option value="PythonCondition">Условие Python</option>
            </select>
          </label>
          {!knownFallback && (
            <label>
              Конечный Default
              <select
                value={fallbackId}
                onChange={(event) => setFallbackId(event.target.value)}
              >
                <option value="">Выберите цель</option>
                <Targets nodes={targets} />
              </select>
            </label>
          )}
          <button
            type="button"
            disabled={!port || (!knownFallback && !fallbackId)}
            onClick={() =>
              attempt(() =>
                onChange(
                  appendCondition(document, parent, port, kind, fallbackId),
                ),
              )
            }
          >
            Добавить строку
          </button>
        </div>
      )}
      {error && (
        <div className="conditions-toolbar conditions-error" role="alert">
          {error.message}
          {error.edgeId && onFocusEdge ? (
            <button type="button" onClick={() => onFocusEdge(error.edgeId!)}>
              Открыть переход
            </button>
          ) : (
            error.nodeId &&
            nodes.has(error.nodeId) && (
              <button type="button" onClick={() => onFocusNode(error.nodeId!)}>
                Открыть узел
              </button>
            )
          )}
        </div>
      )}
      {!set && <p>Для этого выхода таблица ещё не создана.</p>}
      {set && (
        <>
          <div className="conditions-toolbar">
            <label>
              Конечный Default
              {editable ? (
                <select
                  value={set.fallback_id}
                  onChange={(event) =>
                    attempt(() =>
                      onChange(
                        conditionFallback(document, set.id, event.target.value),
                      ),
                    )
                  }
                >
                  {!targets.some((node) => node.id === set.fallback_id) && (
                    <option value={set.fallback_id}>{set.fallback_id}</option>
                  )}
                  <Targets nodes={targets} />
                </select>
              ) : (
                <span>{nodeLabel(nodes.get(set.fallback_id))}</span>
              )}
            </label>
            <label>
              Фильтр строк
              <input
                value={filter}
                onChange={(event) => {
                  setFilter(event.target.value);
                  setScrollTop(0);
                  viewport.current?.scrollTo({ top: 0 });
                }}
              />
            </label>
            <label>
              К приоритету
              <input
                type="number"
                min={1}
                max={rows.length}
                value={jumpPosition}
                onChange={(event) => setJumpPosition(event.target.value)}
                onKeyDown={(event) => {
                  if (event.key === "Enter") goToPosition();
                }}
              />
            </label>
            <button
              type="button"
              disabled={
                !shown.some((row) => row.index + 1 === Number(jumpPosition))
              }
              onClick={goToPosition}
            >
              Перейти
            </button>
            <span>
              {shown.length} из {rows.length}
            </span>
          </div>
          {needle && <p>Перестановка доступна после очистки фильтра.</p>}
          <p>
            ANY и ALL относятся к правилам внутри одного условия. Приоритеты
            задают порядок разных условий.
          </p>
          <div
            className="conditions-viewport"
            style={{ height: viewportHeight }}
            ref={viewport}
            tabIndex={0}
            aria-label="Прокрутка таблицы условий"
            onScroll={(event) => setScrollTop(event.currentTarget.scrollTop)}
          >
            <div
              role="table"
              aria-label="Таблица условий"
              aria-rowcount={shown.length + 1}
            >
              <div className="condition-row condition-header" role="row">
                <span role="columnheader">Приоритет</span>
                <span role="columnheader">Условие</span>
                <span role="columnheader">Версии и режим</span>
                <span role="columnheader">Выходы</span>
                <span role="columnheader">Порядок</span>
              </div>
              <div aria-hidden="true" style={{ height: start * rowHeight }} />
              {shown.slice(start, end).map((row, index) => {
                const routeTargets = row.routes
                  .map(
                    (route) =>
                      `${route} → ${nodeLabel(nodes.get(outgoing.get(row.id)?.get(route) ?? ""))}`,
                  )
                  .join(", ");
                return (
                  <div
                    className={
                      row.id === nodeId
                        ? "condition-row condition-picked"
                        : "condition-row"
                    }
                    key={row.id}
                    role="row"
                    aria-rowindex={start + index + 2}
                    style={{ height: rowHeight }}
                  >
                    <span role="cell">
                      {editable && (
                        <input
                          type="checkbox"
                          checked={selected.has(row.id)}
                          aria-label={`Выбрать строку ${row.index + 1}`}
                          onChange={(event) => {
                            const next = new Set(selected);
                            if (event.target.checked) next.add(row.id);
                            else next.delete(row.id);
                            changeSelection(next);
                          }}
                        />
                      )}
                      {row.index + 1}
                    </span>
                    <span role="cell">
                      <button
                        type="button"
                        title={row.id}
                        onClick={() => onFocusNode(row.id)}
                      >
                        {nodeLabel(row.node)}
                      </button>
                      <small>{row.type}</small>
                    </span>
                    <span
                      className="condition-ellipsis"
                      title={row.names}
                      role="cell"
                    >
                      {row.names || "Версия не выбрана"}
                      {row.node?.policy && <small>{row.node.policy}</small>}
                    </span>
                    <span
                      className="condition-ellipsis"
                      title={routeTargets}
                      role="cell"
                    >
                      {routeTargets}
                    </span>
                    <span role="cell" className="condition-arrows">
                      {editable && (
                        <>
                          <button
                            type="button"
                            disabled={!!needle || row.index === 0}
                            onClick={() => move(row.id, row.index - 1)}
                            aria-label={`Поднять строку ${row.index + 1}`}
                          >
                            ↑
                          </button>
                          <button
                            type="button"
                            disabled={!!needle || row.index === rows.length - 1}
                            onClick={() => move(row.id, row.index + 1)}
                            aria-label={`Опустить строку ${row.index + 1}`}
                          >
                            ↓
                          </button>
                        </>
                      )}
                    </span>
                  </div>
                );
              })}
              <div
                aria-hidden="true"
                style={{ height: (shown.length - end) * rowHeight }}
              />
            </div>
          </div>
          {editable && (
            <>
              <div className="conditions-toolbar">
                <button
                  type="button"
                  disabled={!shown.length}
                  onClick={() =>
                    changeSelection(new Set(shown.map((row) => row.id)))
                  }
                >
                  Выбрать показанные
                </button>
                <button
                  type="button"
                  disabled={!checked.length}
                  onClick={() => changeSelection(new Set())}
                >
                  Снять выбор
                </button>
                <span>Выбрано {checked.length}</span>
                <label>
                  Порт строк
                  <select
                    value={effectivePort}
                    onChange={(event) => {
                      setBulkPort(event.target.value);
                      setPreview(undefined);
                    }}
                  >
                    {commonPorts.map((port) => (
                      <option key={port}>{port}</option>
                    ))}
                  </select>
                </label>
                <label>
                  Общая цель
                  <select
                    value={bulkTarget}
                    onChange={(event) => {
                      setBulkTarget(event.target.value);
                      setPreview(undefined);
                    }}
                  >
                    <option value="">Выберите цель</option>
                    <Targets nodes={targets} />
                  </select>
                </label>
                <button
                  type="button"
                  disabled={!checked.length || !bulkTarget || !effectivePort}
                  onClick={() =>
                    attempt(() => {
                      setPreview({
                        ...rewireConditions(
                          document,
                          set.id,
                          new Set(checked.map((row) => row.id)),
                          effectivePort,
                          bulkTarget,
                        ),
                        base: document,
                      });
                    })
                  }
                >
                  Посмотреть изменения
                </button>
              </div>
              {preview?.base === document && (
                <section
                  className="conditions-preview"
                  aria-label="Предпросмотр переходов"
                >
                  <h3>Изменения переходов</h3>
                  {preview.changes.length ? (
                    <>
                      <p>
                        Строк с новой целью: {preview.changes.length}. Порт{" "}
                        {effectivePort} → {nodeLabel(nodes.get(bulkTarget))}.
                      </p>
                      <ul>
                        {preview.changes.map((change) => (
                          <li key={change.rowId}>
                            {change.priority}.{" "}
                            {nodeLabel(nodes.get(change.rowId))} ·{" "}
                            {nodeLabel(nodes.get(change.previousId ?? ""))} →{" "}
                            {nodeLabel(nodes.get(change.targetId))}
                          </li>
                        ))}
                      </ul>
                      <button
                        type="button"
                        onClick={() => {
                          onChange(preview.document);
                          setPreview(undefined);
                        }}
                      >
                        Применить одним изменением
                      </button>
                    </>
                  ) : (
                    <p>Выбранные переходы уже ведут к этой цели.</p>
                  )}
                </section>
              )}
            </>
          )}
        </>
      )}
    </div>
  );
}
