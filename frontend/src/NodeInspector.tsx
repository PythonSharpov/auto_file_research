import { useState } from "react";
import { kindLabels, portClass } from "./GraphCanvas";
import type { GraphDocument } from "./graphEditorApi";
import type { GraphNode } from "./editorGraphModel";
import type { Revision } from "./libraryModel";
import type { ReactNode } from "react";

export type GroupOption = {
  id: string;
  version: string;
  label: string;
  revision: number;
};

export type InspectorProps = {
  document: GraphDocument;
  node: GraphNode;
  ports: string[];
  rules: Revision[];
  modules: Revision[];
  groups: GroupOption[];
  editable: boolean;
  busy: boolean;
  focusedPort: string;
  onChange: (node: GraphNode) => void;
  onStart: (active: boolean) => void;
  onEntry: () => void;
  onArea: (id: string) => void;
  onTarget: (port: string, id: string) => void;
  onCreateTarget: (port: string, kind: string) => void;
  onFocusNode: (id: string) => void;
  onFold: (id: string) => void;
  onOpenGroup: () => void;
  onRemove: () => void;
  onGroupVersion: (version: string) => void;
  onModuleVersion: (version: string) => void;
  folded: (id: string) => boolean;
  children?: ReactNode;
};

const titleOf = (node: GraphNode) =>
  node.name || kindLabels[node.kind] || node.id;

export function NodeInspector({
  document,
  node,
  ports,
  rules,
  modules,
  groups,
  editable,
  busy,
  focusedPort,
  onChange,
  onStart,
  onEntry,
  onArea,
  onTarget,
  onCreateTarget,
  onFocusNode,
  onFold,
  onOpenGroup,
  onRemove,
  onGroupVersion,
  onModuleVersion,
  folded,
  children,
}: InspectorProps) {
  const [query, setQuery] = useState("");
  const [rule, setRule] = useState("");
  const [createPort, setCreatePort] = useState("");
  const [newKind, setNewKind] = useState(document.entry_id ? "Return" : "End");
  const [params, setParams] = useState<string>();
  const [paramError, setParamError] = useState("");
  const incoming = document.edges.filter((edge) => edge.to_id === node.id);
  const outgoing = document.edges.filter((edge) => edge.from_id === node.id);
  const isCondition = node.kind === "PythonCondition";
  const choices = modules.filter(
    (item) => item.purpose === (isCondition ? "condition" : "action"),
  );
  const module = choices.find((item) => item.id === node.module_id);
  const grouped =
    document.starts.length === 0 && document.entry_id !== undefined;
  const byId = new Map(document.nodes.map((item) => [item.id, item]));
  const areas = new Map(document.areas.map((item) => [item.id, item]));
  const targetName = (id: string) => {
    const target = byId.get(id);
    const area = areas.get(target?.area_id ?? "");
    return target ? `${titleOf(target)} · ${area?.name ?? "без области"}` : id;
  };
  const targets = document.nodes.filter((item) => {
    if (
      item.id === node.id ||
      item.kind === "Start" ||
      item.id === document.entry_id
    )
      return false;
    const name = `${targetName(item.id)} ${item.id}`.toLocaleLowerCase();
    return (
      name.includes(query.trim().toLocaleLowerCase()) ||
      outgoing.some((edge) => edge.to_id === item.id)
    );
  });
  const set = (values: Partial<GraphNode>) => onChange({ ...node, ...values });

  function reorderRule(index: number, direction: number) {
    const ids = [...(node.rule_ids ?? [])];
    const id = ids[index];
    if (!id || index + direction < 0 || index + direction >= ids.length) return;
    ids.splice(index, 1);
    ids.splice(index + direction, 0, id);
    set({ rule_ids: ids });
  }

  return (
    <div className="graph-inspector-content">
      <div className="graph-inspector-title">
        <h2>{kindLabels[node.kind] || node.kind}</h2>
        <code>{node.id}</code>
      </div>
      <label>
        Имя узла
        <input
          disabled={!editable}
          value={node.name ?? ""}
          onChange={(e) => set({ name: e.target.value })}
        />
      </label>
      <label>
        Область узла
        <select
          disabled={!editable}
          value={node.area_id ?? ""}
          onChange={(e) => onArea(e.target.value)}
        >
          <option value="">Без области</option>
          {document.areas.map((area) => (
            <option key={area.id} value={area.id}>
              {area.name}
            </option>
          ))}
        </select>
      </label>
      {grouped && node.kind !== "Return" && (
        <button
          type="button"
          className="outline"
          disabled={
            !editable || node.id === document.entry_id || incoming.length > 0
          }
          onClick={onEntry}
        >
          {node.id === document.entry_id
            ? "Вход группы"
            : "Сделать входом группы"}
        </button>
      )}
      {node.kind === "Start" && (
        <>
          <label className="graph-checkbox">
            <input
              type="checkbox"
              disabled={!editable}
              checked={document.starts.some(
                (start) => start.id === node.id && start.active,
              )}
              onChange={(e) => onStart(e.target.checked)}
            />
            Активный старт
          </label>
          <p>Каждый активный старт получает один и тот же оригинал.</p>
        </>
      )}
      {node.kind === "YaraCondition" && (
        <>
          <label>
            Совпадение на текущем входе
            <select
              disabled={!editable}
              value={node.policy ?? "ANY"}
              onChange={(e) => set({ policy: e.target.value })}
            >
              <option value="ANY">ANY · хотя бы одно правило</option>
              <option value="ALL">ALL · все правила</option>
            </select>
          </label>
          <ol className="graph-rule-order">
            {(node.rule_ids ?? []).map((id, index, ids) => {
              const found = rules.find((item) => item.id === id);
              return (
                <li key={id}>
                  <span>
                    {found ? `${found.name} · v${found.version}` : id}
                  </span>
                  {editable && (
                    <div className="graph-inline">
                      <button
                        disabled={index === 0}
                        onClick={() => reorderRule(index, -1)}
                        aria-label="Правило выше"
                      >
                        ↑
                      </button>
                      <button
                        disabled={index + 1 === ids.length}
                        onClick={() => reorderRule(index, 1)}
                        aria-label="Правило ниже"
                      >
                        ↓
                      </button>
                      <button
                        onClick={() =>
                          set({ rule_ids: ids.filter((item) => item !== id) })
                        }
                      >
                        Убрать
                      </button>
                    </div>
                  )}
                </li>
              );
            })}
          </ol>
          {editable && (
            <div className="graph-inline">
              <select
                aria-label="Опубликованное правило"
                value={rule}
                onChange={(e) => setRule(e.target.value)}
              >
                <option value="">Правило из библиотеки</option>
                {rules
                  .filter(
                    (item) =>
                      item.published &&
                      !item.archived &&
                      !node.rule_ids?.includes(item.id),
                  )
                  .map((item) => (
                    <option key={item.id} value={item.id}>
                      {item.name} · v{item.version}
                    </option>
                  ))}
              </select>
              <button
                type="button"
                disabled={!rule}
                onClick={() => {
                  set({ rule_ids: [...(node.rule_ids ?? []), rule] });
                  setRule("");
                }}
              >
                Добавить
              </button>
            </div>
          )}
          <a href="#/rules">Открыть библиотеку правил</a>
        </>
      )}
      {(isCondition || node.kind === "Action") && (
        <>
          <label>
            Версия модуля
            <select
              value={node.module_id ?? ""}
              disabled={!editable || busy}
              onChange={(e) => onModuleVersion(e.target.value)}
            >
              <option value="">Выберите модуль</option>
              {!isCondition && (
                <>
                  <option value="zip">Распаковка ZIP</option>
                  <option value="zip_recursive">
                    Рекурсивная распаковка ZIP
                  </option>
                </>
              )}
              {node.module_id &&
                !["zip", "zip_recursive"].includes(node.module_id) &&
                !module && (
                  <option value={node.module_id}>{node.module_id}</option>
                )}
              {choices
                .filter(
                  (item) =>
                    (item.published && !item.archived) ||
                    item.id === node.module_id,
                )
                .map((item) => (
                  <option key={item.id} value={item.id}>
                    {item.name} · v{item.version}
                  </option>
                ))}
            </select>
          </label>
          {module?.environment && (
            <p>
              Окружение <code>{module.environment}</code>
            </p>
          )}
          {node.kind === "Action" && (
            <>
              <p>
                Next передаёт текущий объект или дочерние вхождения из
                результата действия.
              </p>
              <details>
                <summary>Параметры действия</summary>
                <label>
                  Объект параметров
                  <textarea
                    rows={3}
                    disabled={!editable}
                    value={params ?? JSON.stringify(node.params ?? {}, null, 2)}
                    onChange={(event) => setParams(event.target.value)}
                  />
                </label>
                {editable && (
                  <button
                    type="button"
                    disabled={params === undefined}
                    onClick={() => {
                      try {
                        const value: unknown = JSON.parse(params ?? "{}");
                        if (
                          typeof value !== "object" ||
                          !value ||
                          Array.isArray(value)
                        )
                          throw new Error();
                        set({ params: value as Record<string, unknown> });
                        setParams(undefined);
                        setParamError("");
                      } catch {
                        setParamError("Параметры должны быть объектом JSON.");
                      }
                    }}
                  >
                    Применить параметры
                  </button>
                )}
                {paramError && <p role="alert">{paramError}</p>}
              </details>
            </>
          )}
          <a href="#/modules">Открыть библиотеку модулей</a>
        </>
      )}
      {node.kind === "Group" && (
        <>
          <label>
            Версия группы
            <select
              disabled={!editable || busy}
              value={node.group_id ?? ""}
              onChange={(event) => onGroupVersion(event.target.value)}
            >
              <option value="">Выберите опубликованную группу</option>
              {node.group_id &&
                !groups.some((item) => item.version === node.group_id) && (
                  <option value={node.group_id}>{node.group_id}</option>
                )}
              {groups.map((item) => (
                <option key={item.version} value={item.version}>
                  {item.label} · рев. {item.revision}
                </option>
              ))}
            </select>
          </label>
          <button
            type="button"
            className="outline"
            disabled={!node.group_id}
            onClick={onOpenGroup}
          >
            Открыть вхождение группы
          </button>
        </>
      )}
      {node.kind === "End" && (
        <>
          <label>
            Исход
            <select
              value={node.outcome ?? "success"}
              disabled={!editable}
              onChange={(e) => set({ outcome: e.target.value })}
            >
              <option value="success">success · успех</option>
              <option value="failure">failure · ошибка</option>
            </select>
          </label>
          <label>
            Причина
            <input
              disabled={!editable}
              value={node.reason ?? ""}
              onChange={(e) => set({ reason: e.target.value })}
            />
          </label>
        </>
      )}
      {node.kind === "Return" && (
        <label>
          Выход группы
          <select
            value={node.port ?? ""}
            disabled={!editable}
            onChange={(e) => set({ port: e.target.value })}
          >
            <option value="">Выберите выход</option>
            {(document.outputs ?? []).map((item) => (
              <option value={item} key={item}>
                {item}
              </option>
            ))}
          </select>
        </label>
      )}
      {node.kind === "Merge" && (
        <p>Каждый пришедший объект сразу продолжает свой путь в Next.</p>
      )}
      {incoming.length > 0 && (
        <div className="graph-links">
          <h3>Входящие связи</h3>
          {incoming.map((edge) => (
            <button key={edge.id} onClick={() => onFocusNode(edge.from_id)}>
              {targetName(edge.from_id)} · {edge.port}
            </button>
          ))}
        </div>
      )}
      {ports.length > 0 && (
        <div className="graph-links">
          <h3>Выходы</h3>
          {node.kind === "Jump" && (
            <label>
              Поиск цели
              <input
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="Имя, ID или область"
              />
            </label>
          )}
          {ports.map((port) => {
            const edge = outgoing.find((item) => item.port === port);
            return (
              <div
                key={port}
                className={`graph-output ${focusedPort === port ? "focused" : ""}`}
              >
                <label>
                  <span className={`graph-port ${portClass(port)}`}>
                    {port}
                  </span>
                  {editable ? (
                    <select
                      aria-label={`Цель ${port}`}
                      value={edge?.to_id ?? ""}
                      onChange={(e) => onTarget(port, e.target.value)}
                    >
                      <option value="">Без связи</option>
                      {targets.map((item) => (
                        <option value={item.id} key={item.id}>
                          {targetName(item.id)}
                        </option>
                      ))}
                    </select>
                  ) : (
                    <span>{edge ? targetName(edge.to_id) : "Без связи"}</span>
                  )}
                </label>
                <div className="graph-inline">
                  {edge && (
                    <>
                      <button onClick={() => onFocusNode(edge.to_id)}>
                        К цели
                      </button>
                      <button onClick={() => onFold(edge.id)}>
                        {folded(edge.id) ? "Раскрыть ветвь" : "Свернуть ветвь"}
                      </button>
                    </>
                  )}
                  {editable && !edge && (
                    <button
                      onClick={() =>
                        setCreatePort(createPort === port ? "" : port)
                      }
                    >
                      Создать узел
                    </button>
                  )}
                </div>
                {editable && createPort === port && (
                  <div className="graph-inline">
                    <select
                      aria-label={`Тип нового узла для ${port}`}
                      value={newKind}
                      onChange={(event) => setNewKind(event.target.value)}
                    >
                      {Object.entries(kindLabels)
                        .filter(
                          ([kind]) =>
                            kind !== "Start" &&
                            (grouped ? kind !== "End" : kind !== "Return"),
                        )
                        .map(([kind, label]) => (
                          <option key={kind} value={kind}>
                            {label}
                          </option>
                        ))}
                    </select>
                    <button
                      onClick={() => {
                        onCreateTarget(port, newKind);
                        setCreatePort("");
                      }}
                    >
                      Создать и связать
                    </button>
                  </div>
                )}
              </div>
            );
          })}
          {outgoing
            .filter((edge) => !ports.includes(edge.port))
            .map((edge) => (
              <p role="alert" key={edge.id}>
                Выход {edge.port} отсутствует.{" "}
                {editable && (
                  <button onClick={() => onTarget(edge.port, "")}>
                    Удалить связь
                  </button>
                )}
              </p>
            ))}
        </div>
      )}
      {children}
      {editable && (
        <button type="button" className="graph-remove" onClick={onRemove}>
          Удалить узел
        </button>
      )}
    </div>
  );
}
