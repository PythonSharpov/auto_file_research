import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import type { Viewport } from "@xyflow/react";
import { requestKey, ApiError, messageOf, type Session } from "./api";
import { Loading, Modal, Notice } from "./common";
import {
  GraphCanvas,
  kindLabels,
  type CanvasPosition,
  type CenterRequest,
} from "./GraphCanvas";
import { DraftConflict, PreviewDialog } from "./GraphEditorDialogs";
import { NodeInspector, type GroupOption } from "./NodeInspector";
import { OrderedConditions } from "./OrderedConditions";
import { YaraPathDialog, type YaraSelection } from "./YaraPathDialog";
import {
  areaBoundary,
  connectGraph,
  disconnectGraph,
  instanceKey,
  moveNodesToArea,
  nodePorts,
  planGroupExtraction,
  removeArea,
  removeNodes,
  replaceWithGroup,
  resolveInstance,
  type GraphNode,
} from "./editorGraphModel";
import {
  documentPath,
  graphReads,
  graphWrites,
  type GraphCard,
  type GraphCategory,
  type GraphDocument,
  type GraphDraft,
  type GraphHit,
  type GraphIssue,
  type GraphSelection,
  type GraphStep,
  type GraphVersion,
  type GraphVersionInfo,
} from "./graphEditorApi";
import { versions as libraryVersions, type Revision } from "./libraryModel";
import { arrangeGraph, nextStepPosition } from "./graphLayout";
import "./graphEditor.css";
import "./graph-polish.css";

const emptyPath: string[] = [];
const emptyDocuments: Record<string, GraphDocument> = {};

type Destination = {
  category: GraphCategory;
  id?: string;
  version?: string;
  run?: string;
  step?: string;
};

export function graphDestination(hash: string): Destination | undefined {
  const [route, query] = hash.split("?", 2);
  if (!route || route === "#/" || route === "#") return { category: "graphs" };
  const match =
    /^#\/(graphs|groups)(?:\/([a-f0-9-]{36})(?:\/versions\/([a-f0-9-]{36}))?)?$/.exec(
      route,
    );
  if (!match) return;
  const search = new URLSearchParams(query);
  return {
    category: match[1] as GraphCategory,
    id: match[2],
    version: match[3],
    run: search.get("run") ?? undefined,
    step: search.get("step") ?? undefined,
  };
}

const graphHash = (category: GraphCategory, id: string, version?: string) =>
  `#${documentPath(category, id)}${version ? `/versions/${version}` : ""}`;

type InitialDocument = {
  card: GraphCard;
  list: GraphVersionInfo[];
  document: GraphDocument;
  version?: GraphVersion;
};

async function loadDocument(
  category: GraphCategory,
  card: GraphCard,
  exactVersion: string | undefined,
  preferActive: boolean,
  canEdit: boolean,
  signal: AbortSignal,
): Promise<InitialDocument | undefined> {
  const path = documentPath(category, card.id);
  const chosen =
    exactVersion ??
    (preferActive ? card.latest_version_id : null) ??
    (!canEdit ? card.latest_version_id : null);
  if (!chosen && !canEdit) return;
  const [list, result] = await Promise.all([
    graphReads.versions(path, signal),
    chosen
      ? graphReads.version(path, chosen, signal)
      : graphReads.draft(path, signal),
  ]);
  return {
    card,
    list,
    document: result.document,
    version: chosen ? (result as GraphVersion) : undefined,
  };
}

function NameDialog({
  title,
  name = "",
  busy,
  onClose,
  onSubmit,
  children,
}: {
  title: string;
  name?: string;
  busy: boolean;
  onClose: () => void;
  onSubmit: (name: string) => void;
  children?: React.ReactNode;
}) {
  const [value, setValue] = useState(name);
  return (
    <Modal title={title} onClose={onClose} busy={busy}>
      <form
        className="graph-dialog"
        onSubmit={(event) => {
          event.preventDefault();
          if (value.trim()) onSubmit(value.trim());
        }}
      >
        <label>
          Название
          <input
            required
            maxLength={120}
            value={value}
            onChange={(event) => setValue(event.target.value)}
            autoFocus
          />
        </label>
        {children}
        <button
          type="submit"
          className="primary"
          disabled={busy || !value.trim()}
        >
          Создать
        </button>
      </form>
    </Modal>
  );
}

export default function GraphEditor({
  session,
  destination,
}: {
  session: Session;
  destination: Destination;
}) {
  const canEdit = ["editor", "admin"].includes(session.user.role);
  const [cards, setCards] = useState<GraphCard[]>();
  const [groupCards, setGroupCards] = useState<GraphCard[]>([]);
  const [initial, setInitial] = useState<InitialDocument>();
  const [ready, setReady] = useState(false);
  const [error, setError] = useState("");
  const [create, setCreate] = useState(false);
  const [busy, setBusy] = useState(false);
  const creating = useRef(false);
  const [retry, setRetry] = useState(0);
  const writes = useMemo(
    () => graphWrites(session.csrf_token),
    [session.csrf_token],
  );
  const { category, id, version } = destination;

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    async function read() {
      const categories = await Promise.all([
        graphReads.cards(category, signal),
        category === "groups"
          ? Promise.resolve(undefined)
          : graphReads.cards("groups", signal),
      ]);
      const items = categories[0];
      const activeId =
        !id && category === "graphs" ? items[0]?.active_version_id : null;
      let card = id
        ? (items.find((item) => item.id === id) ??
          (await graphReads.card(documentPath(category, id), signal)))
        : items[0];
      if (activeId) {
        const latest = items.find(
          (item) => item.latest_version_id === activeId,
        );
        if (latest) card = latest;
        else {
          // An older version can be restored while a newer publication exists.
          for (const candidate of items) {
            if (!candidate.latest_version_id) continue;
            const list = await graphReads.versions(
              documentPath(category, candidate.id),
              signal,
            );
            if (list.some((item) => item.version_id === activeId)) {
              card = candidate;
              break;
            }
          }
        }
      }
      const selected = card
        ? await loadDocument(
            category,
            card,
            version ?? activeId ?? undefined,
            !id && category === "graphs",
            canEdit,
            signal,
          )
        : undefined;
      if (signal.aborted) return;
      setCards(items);
      setGroupCards(categories[1] ?? items);
      setInitial(selected);
      setReady(true);
    }
    void read().catch((cause) => {
      if (!signal.aborted) {
        setError(messageOf(cause));
        setReady(true);
      }
    });
    return () => controller.abort();
  }, [category, id, version, canEdit, retry]);

  async function createDocument(name: string) {
    if (creating.current) return;
    creating.current = true;
    const origin = location.hash;
    setBusy(true);
    setError("");
    try {
      const start = newNode("Start");
      const created = await writes.create(
        category,
        name,
        category === "groups"
          ? undefined
          : {
              document: {
                graph_id: "",
                schema_version: "Graph/v1",
                revision: 0,
                starts: [{ id: start.id, active: true }],
                nodes: [start],
                edges: [],
                areas: [],
                ordered_sets: [],
              },
            },
      );
      if (location.hash === origin)
        location.hash = graphHash(category, created.id);
      setCreate(false);
    } catch (cause) {
      setError(messageOf(cause));
    } finally {
      creating.current = false;
      setBusy(false);
    }
  }

  if (!ready) return <Loading />;
  return (
    <main className="graph-editor">
      <div className="graph-screen-heading">
        <div>
          <h1>{category === "groups" ? "Группы" : "Конвейер"}</h1>
          {initial && <p>{initial.card.name}</p>}
        </div>
        <div className="graph-inline">
          <a href={category === "groups" ? "#/" : "#/groups"}>
            {category === "groups" ? "К конвейеру" : "Группы"}
          </a>
          {cards && cards.length > 0 && (
            <select
              aria-label={
                category === "groups" ? "Выбрать группу" : "Выбрать граф"
              }
              value={initial?.card.id ?? ""}
              onChange={(event) => {
                if (event.target.value)
                  location.hash = graphHash(category, event.target.value);
              }}
            >
              {!initial && <option value="">Выберите документ</option>}
              {cards.map((item) => (
                <option key={item.id} value={item.id}>
                  {item.name}
                </option>
              ))}
            </select>
          )}
          {canEdit && (
            <button className="primary" onClick={() => setCreate(true)}>
              {category === "groups" ? "Новая группа" : "Новый граф"}
            </button>
          )}
        </div>
      </div>
      {error && (
        <Notice
          retry={() => {
            setError("");
            setRetry((value) => value + 1);
          }}
        >
          {error}
        </Notice>
      )}
      {initial ? (
        <GraphWorkspace
          key={`${initial.card.id}/${initial.version?.version_id ?? "draft"}`}
          initial={initial}
          category={category}
          session={session}
          groupCards={groupCards}
          destination={destination}
        />
      ) : (
        !error && (
          <section className="graph-empty">
            <h2>
              {category === "groups"
                ? "Групп пока нет"
                : "Схема обработки пока не создана"}
            </h2>
            {category === "groups" ? (
              <p>
                Группа объединяет несколько узлов. После публикации её можно
                использовать в разных ветвях графа.
              </p>
            ) : (
              <p>
                Схема определяет, какие правила и действия выполняются при
                поступлении нового файла.
              </p>
            )}
            {canEdit ? (
              <ol>
                <li>
                  {category === "groups"
                    ? "Нажмите «Новая группа» и добавьте выходы."
                    : "Нажмите «Новый граф». Узел «Старт» появится автоматически."}
                </li>
                <li>
                  {category === "groups"
                    ? "Соедините первый узел с узлами возврата."
                    : "Добавьте условие или действие и укажите цель для каждого выхода."}
                </li>
                <li>
                  {category === "groups"
                    ? "Сохраните группу и проверьте её перед публикацией."
                    : "Проверьте черновик на образце. Новые файлы пойдут по схеме после активации администратором."}
                </li>
              </ol>
            ) : (
              <p>
                Редактор готовит черновик, а администратор публикует его для
                всей команды.
              </p>
            )}
          </section>
        )
      )}
      {create && (
        <NameDialog
          title={category === "groups" ? "Новая группа" : "Новый граф"}
          busy={busy}
          onClose={() => setCreate(false)}
          onSubmit={(name) => void createDocument(name)}
        >
          {error && <p role="alert">{error}</p>}
        </NameDialog>
      )}
    </main>
  );
}

type View = {
  path: string[];
  selected: string[];
  area: string;
  folded: string[];
  areas: string[];
  viewport?: Viewport;
};
const defaultView: View = {
  path: emptyPath,
  selected: [],
  area: "",
  folded: [],
  areas: [],
};

function readView(key: string): View {
  try {
    const saved: Partial<View> | null = JSON.parse(
      localStorage.getItem(key) ?? "null",
    );
    if (
      saved &&
      [saved.path, saved.selected, saved.folded, saved.areas].every(
        (items) =>
          Array.isArray(items) && items.every((id) => typeof id === "string"),
      ) &&
      typeof saved.area === "string"
    ) {
      const viewport = saved.viewport;
      if (
        !viewport ||
        ([viewport.x, viewport.y, viewport.zoom].every(Number.isFinite) &&
          viewport.zoom > 0)
      )
        return { ...defaultView, ...saved };
    }
  } catch {
    /* Private window or stale view data. */
  }
  return defaultView;
}

function toggle(values: string[], key: string) {
  return values.includes(key)
    ? values.filter((value) => value !== key)
    : [...values, key];
}

function newNode(kind: string, area?: string): GraphNode {
  return {
    id: requestKey(),
    kind,
    name: kindLabels[kind],
    x: 36,
    y: 70,
    area_id: area,
    ...(kind === "YaraCondition" ? { policy: "ANY", rule_ids: [] } : {}),
    ...(kind === "End" ? { outcome: "success" } : {}),
  };
}

function addNode(
  document: GraphDocument,
  node: GraphNode,
  group: boolean,
): GraphDocument {
  return {
    ...document,
    nodes: [...document.nodes, node],
    areas: node.area_id
      ? document.areas.map((area) =>
          area.id === node.area_id
            ? { ...area, height: Math.max(area.height, (node.y ?? 0) + 175) }
            : area,
        )
      : document.areas,
    starts:
      node.kind === "Start"
        ? [...document.starts, { id: node.id, active: true }]
        : document.starts,
    entry_id:
      group && !document.entry_id && node.kind !== "Return"
        ? node.id
        : document.entry_id,
  };
}

function GraphWorkspace({
  initial,
  category,
  session,
  groupCards,
  destination,
}: {
  initial: InitialDocument;
  category: GraphCategory;
  session: Session;
  groupCards: GraphCard[];
  destination: Destination;
}) {
  const version = initial.version;
  const id = initial.card.id;
  const path = documentPath(category, id);
  const admin = session.user.role === "admin";
  const editor = admin || session.user.role === "editor";
  const viewKey = `afr.graph-view/${session.user.id}/${id}/${version?.version_id ?? "draft"}`;
  const [view, setView] = useState(() => readView(viewKey));
  const [lastView, setLastView] = useState<View>();
  const [center, setCenter] = useState<CenterRequest>();
  const [mobile, setMobile] = useState("canvas");
  const [expanded, setExpanded] = useState(false);
  const [baseline, setBaseline] = useState(initial.document);
  const [draft, setDraft] = useState(initial.document);
  const current = useRef(draft);
  const [redo, setRedo] = useState<GraphDocument[]>([]);
  const [undo, setUndo] = useState<GraphDocument[]>([]);
  const [active, setActive] = useState(initial.card.active_version_id);
  const [versions, setVersions] = useState(initial.list);
  const [conflict, setConflict] = useState<GraphDraft>();
  const [message, setMessage] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const running = useRef(false);
  const open = useRef(true);
  const [issues, setIssues] = useState<GraphIssue[]>([]);
  const [port, setPort] = useState("");
  const [modal, setModal] = useState<
    "area" | "copy" | "preview" | "group" | "activate"
  >();
  const [yara, setYara] = useState<YaraSelection>();
  const [groups, setGroups] = useState(
    version?.snapshot.groups ?? emptyDocuments,
  );
  const [groupOptions, setGroupOptions] = useState<GroupOption[]>([]);
  const [rules, setRules] = useState<Revision[]>([]);
  const [modules, setModules] = useState<Revision[]>([]);
  const [query, setQuery] = useState("");
  const [matches, setMatches] = useState<{
    query: string;
    items: GraphHit[];
    next_cursor: string | null;
  }>();
  const [searchBusy, setSearchBusy] = useState(false);
  const searchRequest = useRef<AbortController | null>(null);
  const [trace, setTrace] = useState<GraphStep[]>([]);
  const writes = useMemo(
    () => graphWrites(session.csrf_token),
    [session.csrf_token],
  );
  const savedSelection: GraphSelection = version
    ? { version_id: version.version_id }
    : { revision: baseline.revision };
  const dirty = !version && draft !== baseline;
  const dirtyNow = useRef(dirty);
  const selectedIds = view.selected;
  const groupView = category === "groups" || view.path.length > 0;
  const editable = editor && !version && !view.path.length;
  const nested = resolveInstance(draft, groups, view.path);
  const document = nested.document;
  const node = document?.nodes.find((item) => item.id === selectedIds.at(-1));
  const area = document?.areas.find((item) => item.id === view.area);
  const folded = useMemo(() => new Set(view.folded), [view.folded]);
  const foldedAreas = useMemo(() => new Set(view.areas), [view.areas]);
  const library = useMemo(() => {
    const entries = { ...version?.snapshot.library };
    for (const item of [...rules, ...modules]) {
      entries[item.id] = item.environment
        ? { ...item, environment: item.environment }
        : {
            id: item.id,
            name: item.name,
            entry_id: item.entry_id,
            purpose: item.purpose,
            routes: item.routes,
            source: item.source,
            version: item.version,
          };
    }
    return entries;
  }, [version, rules, modules]);

  const activeVersion = versions.find((item) => item.version_id === active);
  const activeLabel = activeVersion
    ? `рев. ${activeVersion.revision}`
    : active
      ? active
      : "не включена";
  const visibleTrace = useMemo(
    () =>
      trace.filter(
        (step) =>
          instanceKey(step.instance_path, "") === instanceKey(view.path, ""),
      ),
    [trace, view.path],
  );
  const tracedNodes = useMemo(
    () => new Set(visibleTrace.map((step) => step.node_id)),
    [visibleTrace],
  );
  const traceEdges = useMemo(
    () => new Set(visibleTrace.map((step) => step.in_edge_id)),
    [visibleTrace],
  );

  useEffect(() => {
    open.current = true;
    return () => {
      open.current = false;
      searchRequest.current?.abort();
    };
  }, []);
  useEffect(() => {
    try {
      localStorage.setItem(viewKey, JSON.stringify(view));
    } catch {
      /* View still works without storage. */
    }
  }, [viewKey, view]);
  // Find is scoped to a saved revision. Its cursor and results must not leak
  // across a save or a reload from a conflicting newer draft.
  useEffect(() => {
    searchRequest.current?.abort();
    setSearchBusy(false);
    setMatches(undefined);
  }, [baseline]);
  useEffect(() => {
    dirtyNow.current = dirty;
    function protect(event: BeforeUnloadEvent) {
      if (dirtyNow.current) {
        event.preventDefault();
        event.returnValue = "";
      }
    }
    function leave(event: Event) {
      if (
        dirtyNow.current &&
        !window.confirm(
          "В черновике есть несохранённые правки. Покинуть редактор?",
        )
      )
        event.preventDefault();
    }
    window.addEventListener("beforeunload", protect);
    window.addEventListener("afr:leave", leave);
    return () => {
      window.removeEventListener("beforeunload", protect);
      window.removeEventListener("afr:leave", leave);
    };
  }, [dirty]);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    async function libraries() {
      const [availableRules, availableModules, availableGroups] =
        await Promise.all([
          libraryVersions("rules", signal),
          libraryVersions("modules", signal),
          Promise.all(
            groupCards.map(async (card) => ({
              card,
              versions: await graphReads.versions(
                documentPath("groups", card.id),
                signal,
              ),
            })),
          ),
        ]);
      if (signal.aborted) return;
      setRules(availableRules);
      setModules(availableModules);
      setGroupOptions(
        availableGroups.flatMap(({ card, versions }) =>
          versions.map((item) => ({
            id: card.id,
            label: card.name,
            version: item.version_id,
            revision: item.revision,
          })),
        ),
      );
    }
    void libraries().catch((cause) => {
      if (!signal.aborted) setError(messageOf(cause));
    });
    return () => controller.abort();
  }, [groupCards]);

  useEffect(() => {
    const referenced = new Set(
      draft.nodes.flatMap((item) => (item.group_id ? [item.group_id] : [])),
    );
    const missing = groupOptions.filter(
      (option) => referenced.has(option.version) && !groups[option.version],
    );
    if (!missing.length) return;
    const controller = new AbortController();
    const { signal } = controller;
    void Promise.all(
      missing.map((option) =>
        graphReads.version(
          documentPath("groups", option.id),
          option.version,
          signal,
        ),
      ),
    )
      .then((loaded) => {
        if (signal.aborted) return;
        setGroups((prior) => {
          const next = { ...prior };
          for (const group of loaded)
            Object.assign(next, group.snapshot.groups, {
              [group.version_id]: group.document,
            });
          return next;
        });
      })
      .catch((cause) => {
        if (!signal.aborted) setError(messageOf(cause));
      });
    return () => controller.abort();
  }, [draft.nodes, groupOptions, groups]);

  const run = destination.run;
  const activation = destination.step;
  useEffect(() => {
    if (!run || !activation || !version) return;
    const controller = new AbortController();
    const { signal } = controller;
    async function readTrace(runId: string, stepId: string) {
      const result: GraphStep[] = [];
      const visited = new Set<string>();
      let next: string | null = stepId;
      while (next && !visited.has(next) && !signal.aborted) {
        visited.add(next);
        const detail = await graphReads.step(runId, next, signal);
        if (
          detail.snapshot.root.graph_id !== id ||
          detail.snapshot.root.revision !== version?.revision
        )
          throw new Error("Запуск относится к другой версии графа.");
        result.push(detail.step);
        next = detail.step.parent_activation_id;
      }
      const leaf = result[0];
      if (!signal.aborted && leaf) {
        setTrace(result);
        setView((prior) => ({
          ...prior,
          path: leaf.instance_path,
          selected: [leaf.node_id],
          folded: [],
          areas: [],
        }));
        setCenter({ node: leaf.node_id });
      }
    }
    void readTrace(run, activation).catch((cause) => {
      if (!signal.aborted)
        setError(
          cause instanceof Error && !(cause instanceof ApiError)
            ? cause.message
            : messageOf(cause),
        );
    });
    return () => controller.abort();
  }, [run, activation, id, version]);

  function apply(next: GraphDocument) {
    if (!editable || next === current.current) return;
    const previous = current.current;
    setUndo((prior) => [...prior.slice(-39), previous]);
    setRedo([]);
    setIssues([]);
    current.current = next;
    dirtyNow.current = true;
    setDraft(next);
    setMessage("");
    setYara(undefined);
  }

  function undoEdit() {
    const previous = undo.at(-1);
    if (!previous) return;
    setRedo((prior) => [...prior, draft]);
    setIssues([]);
    current.current = previous;
    dirtyNow.current = previous !== baseline;
    setMessage("");
    setDraft(previous);
    setUndo((prior) => prior.slice(0, -1));
    setYara(undefined);
  }

  function redoEdit() {
    const next = redo.at(-1);
    if (!next) return;
    setUndo((prior) => [...prior, draft]);
    setRedo((prior) => prior.slice(0, -1));
    setIssues([]);
    current.current = next;
    dirtyNow.current = next !== baseline;
    setMessage("");
    setDraft(next);
    setYara(undefined);
  }

  async function act<T>(operation: () => Promise<T>) {
    if (running.current) return;
    running.current = true;
    setBusy(true);
    setError("");
    try {
      return await operation();
    } catch (cause) {
      if (open.current)
        setError(
          cause instanceof ApiError
            ? messageOf(cause)
            : cause instanceof Error
              ? cause.message
              : messageOf(cause),
        );
    } finally {
      running.current = false;
      if (open.current) setBusy(false);
    }
  }

  function replaceDraft(result: GraphDraft) {
    current.current = result.document;
    setDraft(result.document);
    setBaseline(result.document);
    setConflict(undefined);
    setIssues([]);
    setUndo([]);
    setRedo([]);
    setYara(undefined);
    dirtyNow.current = false;
  }

  async function saveDraft() {
    if (version || !editor) return;
    const submitted = current.current;
    if (submitted === baseline) return baseline.revision;
    try {
      const saved = await writes.save(path, baseline.revision, submitted);
      if (!open.current) return;
      setBaseline(saved.document);
      setIssues([]);
      setConflict(undefined);
      if (current.current !== submitted) {
        setMessage(
          `Сохранена ревизия ${saved.revision}. Более поздние правки ещё не сохранены.`,
        );
        return;
      }
      current.current = saved.document;
      setDraft(saved.document);
      dirtyNow.current = false;
      setMessage(`Сохранена ревизия ${saved.revision}.`);
      return saved.revision;
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 409) {
        const remote = await graphReads.draft(path);
        if (open.current) setConflict(remote);
        return;
      }
      throw cause;
    }
  }

  async function check() {
    const revision = await saveDraft();
    if (revision === undefined || !open.current) return;
    const checked = current.current;
    const result = await writes.validate(path, revision);
    if (!open.current) return;
    if (checked !== current.current) {
      setMessage(
        "Черновик изменился во время проверки. Проверьте последние правки ещё раз.",
      );
      return;
    }
    setIssues(result.issues);
    setMessage(
      result.valid
        ? `Ревизия ${revision} прошла проверку.`
        : "Исправьте замечания проверки.",
    );
    return result.valid ? revision : undefined;
  }

  function select(ids: string[]) {
    setView((prior) => ({ ...prior, selected: ids, area: "" }));
    setPort("");
  }

  function focusNode(
    idToFind: string,
    destinationPath = view.path,
    areaId = "",
    focusPort = "",
  ) {
    setLastView(view);
    const local = resolveInstance(
      current.current,
      groups,
      destinationPath,
    ).document;
    const reopen = new Set<string>();
    if (local && view.folded.length) {
      const byTarget = new Map<string, GraphDocument["edges"]>();
      for (const edge of local.edges) {
        const list = byTarget.get(edge.to_id) ?? [];
        list.push(edge);
        byTarget.set(edge.to_id, list);
      }
      const pending = [idToFind];
      const seen = new Set<string>();
      while (pending.length) {
        const child = pending.pop()!;
        if (seen.has(child)) continue;
        seen.add(child);
        for (const edge of byTarget.get(child) ?? []) {
          reopen.add(instanceKey(destinationPath, edge.id));
          pending.push(edge.from_id);
        }
      }
    }
    setView((prior) => ({
      ...prior,
      folded: prior.folded.filter((key) => !reopen.has(key)),
      path: destinationPath,
      selected: [idToFind],
      area: "",
      areas: prior.areas.filter(
        (key) => key !== instanceKey(destinationPath, areaId),
      ),
    }));
    setPort(focusPort);
    setCenter({ node: idToFind });
    setMobile("details");
  }

  function focusArea(idToFind: string) {
    setLastView(view);
    setView((prior) => ({ ...prior, area: idToFind, selected: [] }));
    setCenter({ area: idToFind });
    setMobile("details");
  }

  function returnView() {
    if (!lastView) return;
    setView(lastView);
    setCenter({ viewport: lastView.viewport });
    setLastView(undefined);
  }

  function availablePorts(item: GraphNode) {
    return nodePorts(
      item,
      library[item.module_id ?? ""]?.routes,
      groups[item.group_id ?? ""]?.outputs,
    );
  }

  function add(kind: string, from?: GraphNode, fromPort?: string) {
    if (!editable) return;
    try {
      const target = from?.area_id ?? area?.id;
      const result = {
        ...newNode(kind, target),
        ...nextStepPosition(current.current, target),
      };
      let next = addNode(current.current, result, groupView);
      if (from && fromPort)
        next = connectGraph(
          next,
          from.id,
          fromPort,
          result.id,
          availablePorts(from),
        );
      apply(next);
      focusNode(result.id, view.path, result.area_id);
    } catch (cause) {
      if (cause instanceof Error) setError(cause.message);
    }
  }

  function connect(from: string, routePort: string, to: string) {
    if (!editable) return;
    const source = current.current.nodes.find((item) => item.id === from);
    if (!source) return;
    try {
      const existing = current.current.edges.find(
        (edge) => edge.from_id === from && edge.port === routePort,
      );
      apply(
        to
          ? connectGraph(
              current.current,
              from,
              routePort,
              to,
              availablePorts(source),
            )
          : existing
            ? disconnectGraph(current.current, existing.id)
            : current.current,
      );
      setError("");
    } catch (cause) {
      if (cause instanceof Error) setError(cause.message);
    }
  }

  function position(changes: CanvasPosition[]) {
    const nodes = new Map(
      changes
        .filter((change) => !change.area)
        .map((change) => [change.id, change.position]),
    );
    const areas = new Map(
      changes
        .filter((change) => change.area)
        .map((change) => [change.id, change.position]),
    );
    if (!nodes.size && !areas.size) return;
    apply({
      ...current.current,
      nodes: current.current.nodes.map((item) =>
        nodes.has(item.id) ? { ...item, ...nodes.get(item.id)! } : item,
      ),
      areas: current.current.areas.map((item) =>
        areas.has(item.id) ? { ...item, ...areas.get(item.id)! } : item,
      ),
    });
  }

  function removeSelection() {
    const selected = new Set(selectedIds);
    const count = current.current.edges.filter(
      (edge) => selected.has(edge.from_id) || selected.has(edge.to_id),
    ).length;
    if (
      window.confirm(
        `Удалить выбранные узлы (${selected.size}) и связанные переходы (${count})?`,
      )
    ) {
      apply(removeNodes(current.current, selected));
      select([]);
    }
  }

  function changeNode(next: GraphNode) {
    apply({
      ...current.current,
      nodes: current.current.nodes.map((item) =>
        item.id === next.id ? next : item,
      ),
    });
  }

  async function getGroup(versionID: string) {
    if (groups[versionID]) return groups;
    const option = groupOptions.find((item) => item.version === versionID);
    if (!option) throw new Error("Выбранная версия группы недоступна.");
    const loaded = await graphReads.version(
      documentPath("groups", option.id),
      option.version,
    );
    const next = {
      ...groups,
      ...loaded.snapshot.groups,
      [loaded.version_id]: loaded.document,
    };
    if (open.current) setGroups((prior) => ({ ...prior, ...next }));
    return next;
  }

  async function replaceDependency(
    item: GraphNode,
    value: string,
    type: "group" | "module",
  ) {
    const docs = type === "group" && value ? await getGroup(value) : groups;
    if (!open.current) return;
    // Loading a version can overlap edits to this call. Change only its dependency.
    const latest = current.current.nodes.find((node) => node.id === item.id);
    if (!latest || latest.kind !== item.kind) return;
    const field = type === "group" ? "group_id" : "module_id";
    if (latest[field] !== item[field]) return;
    const next = { ...latest, [field]: value };
    const validPorts = nodePorts(
      next,
      library[next.module_id ?? ""]?.routes,
      docs[next.group_id ?? ""]?.outputs,
    );
    const lost = current.current.edges.filter(
      (edge) => edge.from_id === item.id && !validPorts.includes(edge.port),
    );
    if (
      lost.length &&
      !window.confirm(
        `Исчезнут выходы: ${lost.map((edge) => edge.port).join(", ")}. Сохранить привязки для ручного переназначения?`,
      )
    )
      return;
    changeNode(next);
  }

  async function enterGroup(item: GraphNode) {
    if (!item.group_id) return;
    const docs = await getGroup(item.group_id);
    const nextPath = [...view.path, item.id];
    const resolved = resolveInstance(current.current, docs, nextPath);
    if (!resolved.document) throw new Error(resolved.error);
    const entry = resolved.document.entry_id;
    if (entry)
      focusNode(
        entry,
        nextPath,
        resolved.document.nodes.find((candidate) => candidate.id === entry)
          ?.area_id,
      );
    else {
      setLastView(view);
      setView((prior) => ({
        ...prior,
        path: nextPath,
        selected: [],
        area: "",
        viewport: undefined,
      }));
      setCenter({});
    }
  }

  function addArea(name: string) {
    const areaId = requestKey();
    const index = current.current.areas.length;
    apply({
      ...current.current,
      areas: [
        ...current.current.areas,
        {
          id: areaId,
          name,
          x: (index % 3) * 470,
          y: Math.floor(index / 3) * 380,
          width: 440,
          height: 350,
        },
      ],
    });
    focusArea(areaId);
    setModal(undefined);
  }

  async function extract(name: string, publish: boolean) {
    const source = current.current;
    const plan = planGroupExtraction(source, selectedIds, name);
    const input =
      plan.incoming
        .map((edge) => `${edge.from_id}.${edge.port} → ${edge.to_id}`)
        .join("\n") || "Внешних входов нет";
    const output =
      plan.outgoing
        .map(({ edge, port: outputPort }) => `${outputPort} → ${edge.to_id}`)
        .join("\n") || "Внешних выходов нет";
    if (
      !window.confirm(
        `Входы группы\n${input}\n\nВыходы группы\n${output}\n\nСоздать группу?`,
      )
    )
      return;
    const created = await writes.create("groups", name, {
      document: plan.group,
    });
    if (!open.current) return;
    if (!publish) {
      setMessage(
        `Создан черновик группы «${name}». После публикации выберите его версию в узле группы.`,
      );
      setModal(undefined);
      return;
    }
    setMessage(`Черновик группы «${name}» создан.`);
    const groupPath = documentPath("groups", created.id);
    const validation = await writes.validate(groupPath, created.revision);
    if (!open.current) return;
    if (!validation.valid)
      throw new Error(
        validation.issues.map((issue) => issue.message).join(" "),
      );
    const published = await writes.publish(groupPath, created.revision);
    if (!open.current) return;
    setGroups((prior) => ({
      ...prior,
      [published.version_id]: created.document,
    }));
    setGroupOptions((prior) => [
      ...prior,
      {
        id: created.id,
        version: published.version_id,
        revision: published.revision,
        label: name,
      },
    ]);
    if (current.current !== source) {
      setMessage(
        `Группа «${name}» опубликована. Черновик изменился, добавьте группу вручную.`,
      );
      setModal(undefined);
      return;
    }
    apply(replaceWithGroup(current.current, plan, published.version_id));
    focusNode(plan.call.id, view.path, plan.call.area_id);
    setModal(undefined);
  }

  async function find(event?: FormEvent, more = false) {
    event?.preventDefault();
    const q = more ? matches?.query : query.trim();
    if (!q) {
      setMatches(undefined);
      return;
    }
    searchRequest.current?.abort();
    const controller = new AbortController();
    searchRequest.current = controller;
    setSearchBusy(true);
    try {
      const page = await graphReads.find(
        path,
        savedSelection,
        q,
        more ? (matches?.next_cursor ?? "") : "",
        controller.signal,
      );
      if (!controller.signal.aborted)
        setMatches({
          query: q,
          items: more ? [...(matches?.items ?? []), ...page.items] : page.items,
          next_cursor: page.next_cursor,
        });
    } catch (cause) {
      if (!controller.signal.aborted) setError(messageOf(cause));
    } finally {
      if (!controller.signal.aborted) setSearchBusy(false);
    }
  }

  async function openLocation(location: {
    instance_path: string[];
    node_id: string;
    area_id?: string;
    port?: string;
  }) {
    let activeDocument = current.current;
    let docs = groups;
    const opened = new Set<string>();
    for (const groupNode of location.instance_path) {
      const candidate = activeDocument.nodes.find(
        (item) => item.id === groupNode,
      );
      if (!candidate?.group_id || opened.has(candidate.group_id))
        throw new Error("Путь найденного вхождения изменился.");
      if (!docs[candidate.group_id])
        docs = { ...docs, ...(await getGroup(candidate.group_id)) };
      const group = docs[candidate.group_id];
      if (!group) throw new Error("Нельзя открыть вложенную версию группы.");
      opened.add(candidate.group_id);
      activeDocument = group;
    }
    const found = activeDocument.nodes.find(
      (item) => item.id === location.node_id,
    );
    if (!found) throw new Error("Узел отсутствует в текущем документе.");
    focusNode(
      found.id,
      location.instance_path,
      location.area_id ?? found.area_id,
      location.port,
    );
  }

  async function assemble(item: GraphNode) {
    const revision = version ? undefined : await saveDraft();
    if (!version && revision === undefined) return;
    const selection = version
      ? { version_id: version.version_id }
      : { revision };
    setYara({
      graph_id: id,
      ...selection,
      node_id: item.id,
      instance_path: view.path,
    });
  }

  const areaLinks =
    area && document ? areaBoundary(document, area.id) : undefined;
  const ports = node ? availablePorts(node) : [];
  const originSelected = selectedIds.length > 1;

  return (
    <>
      <div className="graph-toolbar">
        <div className="graph-inline graph-version-controls">
          <label>
            <span>Документ</span>
            <select
              aria-label="Ревизия графа"
              value={version?.version_id ?? "draft"}
              onChange={(event) => {
                location.hash = graphHash(
                  category,
                  id,
                  event.target.value === "draft"
                    ? undefined
                    : event.target.value,
                );
              }}
            >
              {editor && (
                <option value="draft">
                  Черновик · рев. {baseline.revision}
                </option>
              )}
              {versions.map((item) => (
                <option key={item.version_id} value={item.version_id}>
                  Опубликованная · рев. {item.revision}
                  {item.version_id === active ? " · активна" : ""}
                </option>
              ))}
            </select>
          </label>
          {category === "graphs" && (
            <span className="graph-active">
              Активная версия · {activeLabel}
            </span>
          )}
          {editor && !version && (
            <span className={dirty ? "graph-unsaved" : "subtle"}>
              {dirty ? "Есть несохранённые правки" : "Сохранено"}
            </span>
          )}
        </div>
        <div className="graph-inline graph-actions">
          {editor && version && (
            <button
              className="outline"
              disabled={busy}
              onClick={() => setModal("copy")}
            >
              Создать черновик из версии
            </button>
          )}
          {editor && !version && (
            <>
              <button
                className="primary"
                disabled={!dirty || busy}
                onClick={() => void act(saveDraft)}
              >
                Сохранить
              </button>
              <button
                className="outline"
                disabled={!undo.length || busy}
                onClick={undoEdit}
              >
                Отменить правку
              </button>
              <button
                className="outline"
                disabled={!redo.length || busy}
                onClick={redoEdit}
              >
                Повторить правку
              </button>
              <button
                className="outline"
                disabled={busy}
                onClick={() => void act(check)}
              >
                Проверить
              </button>
              {category === "graphs" && (
                <button
                  className="outline"
                  disabled={busy}
                  onClick={() => setModal("preview")}
                >
                  Пробный запуск
                </button>
              )}
              {admin && (
                <button
                  className="outline"
                  disabled={busy}
                  onClick={() =>
                    void act(async () => {
                      const revision = await check();
                      if (revision === undefined) return;
                      const submitted = current.current;
                      const published = await writes.publish(path, revision);
                      if (!open.current) return;
                      setVersions((prior) => [
                        published,
                        ...prior.filter(
                          (item) => item.version_id !== published.version_id,
                        ),
                      ]);
                      if (current.current !== submitted) {
                        setMessage(
                          `Опубликована ревизия ${revision}. Более поздние правки остались в черновике.`,
                        );
                        return;
                      }
                      location.hash = graphHash(
                        category,
                        id,
                        published.version_id,
                      );
                    })
                  }
                >
                  Опубликовать
                </button>
              )}
            </>
          )}
          {admin &&
            category === "graphs" &&
            version &&
            active !== version.version_id && (
              <button
                className="primary"
                disabled={busy}
                onClick={() => setModal("activate")}
              >
                Активировать
              </button>
            )}
        </div>
      </div>
      {error && <Notice>{error}</Notice>}
      {message && (
        <p className="graph-message" role="status">
          {message}
        </p>
      )}
      {issues.length > 0 && (
        <section className="graph-issues" aria-label="Замечания проверки">
          <h2>Проверка графа</h2>
          <ul>
            {issues.map((issue, index) => (
              <li key={`${issue.code}-${index}`}>
                <button
                  disabled={!issue.node_id}
                  onClick={() => void act(() => openLocation(issue))}
                >
                  {issue.message} {issue.port && <code>{issue.port}</code>}{" "}
                  {issue.row_id && <code>{issue.row_id}</code>}
                </button>
              </li>
            ))}
          </ul>
        </section>
      )}
      {trace.length > 0 && (
        <div className="graph-trace-banner">
          <strong>Пройденный путь</strong>
          <span>
            Старт <code>{trace[0]?.start_id}</code> · вхождение{" "}
            <code>{trace[0]?.artifact_id}</code>
          </span>
          <button onClick={() => setTrace([])}>Очистить подсветку</button>
        </div>
      )}
      {view.path.length > 0 && (
        <nav className="graph-instance" aria-label="Путь вхождения">
          <button
            onClick={() => {
              setView((prior) => ({
                ...prior,
                path: [],
                selected: [],
                area: "",
                viewport: undefined,
              }));
              setCenter({});
            }}
          >
            Корень
          </button>
          {view.path.map((part, index) => (
            <button
              key={instanceKey(view.path.slice(0, index), part)}
              onClick={() => {
                setView((prior) => ({
                  ...prior,
                  path: prior.path.slice(0, index + 1),
                  selected: [],
                  area: "",
                  viewport: undefined,
                }));
                setCenter({});
              }}
            >
              {part}
            </button>
          ))}
          <span>
            Лимит исполнения · {version?.snapshot.limits.group_depth ?? 64}
          </span>
        </nav>
      )}
      <div
        className="graph-mobile-tabs"
        role="group"
        aria-label="Панели редактора"
      >
        {[
          ["navigation", "Области"],
          ["canvas", "Схема"],
          ["details", "Параметры"],
        ].map(([value, name]) => (
          <button
            key={value}
            aria-pressed={mobile === value}
            onClick={() => setMobile(value!)}
          >
            {name}
          </button>
        ))}
      </div>
      <div
        className={`graph-workspace${expanded ? " graph-expanded" : ""}`}
        data-panel={mobile}
      >
        <aside
          className="graph-panel graph-navigation"
          aria-label="Области и узлы"
        >
          <form className="graph-search" onSubmit={(event) => void find(event)}>
            <label>
              Найти в схеме
              <input
                placeholder="Имя, ID или исходник"
                value={query}
                onChange={(event) => {
                  setQuery(event.target.value);
                  setMatches(undefined);
                  searchRequest.current?.abort();
                  setSearchBusy(false);
                }}
              />
            </label>
            <button
              type="submit"
              className="outline"
              disabled={searchBusy || !query.trim()}
            >
              Найти
            </button>
            {dirty && query.trim() && (
              <small>Поиск ведётся в сохранённой ревизии.</small>
            )}
          </form>
          {matches && (
            <div className="graph-search-results" aria-live="polite">
              {!matches.items.length && <p>Совпадений нет.</p>}
              {matches.items.map((hit) => (
                <button
                  key={instanceKey(hit.instance_path, hit.node_id)}
                  onClick={() => void act(() => openLocation(hit))}
                >
                  {hit.name || hit.node_id}
                  <small>
                    {[...hit.instance_path, hit.area_id]
                      .filter(Boolean)
                      .join(" / ") || "Корень"}{" "}
                    · стр. {hit.page}
                  </small>
                </button>
              ))}
              {matches.next_cursor && (
                <button
                  disabled={searchBusy}
                  onClick={() => void find(undefined, true)}
                >
                  Ещё
                </button>
              )}
            </div>
          )}
          <div className="graph-panel-section">
            <div className="graph-inline graph-panel-heading">
              <h2>Области</h2>
              {editable && (
                <button onClick={() => setModal("area")}>
                  Добавить область
                </button>
              )}
            </div>
            {document?.areas.map((item) => (
              <div key={item.id} className="graph-area-row">
                <button
                  aria-pressed={view.area === item.id}
                  onClick={() => focusArea(item.id)}
                >
                  {item.name}
                </button>
                <button
                  aria-label={`${foldedAreas.has(instanceKey(view.path, item.id)) ? "Раскрыть" : "Свернуть"} область ${item.name}`}
                  onClick={() =>
                    setView((prior) => ({
                      ...prior,
                      areas: toggle(
                        prior.areas,
                        instanceKey(view.path, item.id),
                      ),
                    }))
                  }
                >
                  {foldedAreas.has(instanceKey(view.path, item.id)) ? "+" : "−"}
                </button>
              </div>
            ))}
          </div>
          {!groupView && (
            <div className="graph-panel-section">
              <h2>Старты</h2>
              {document?.starts.map((start) => {
                const item = document.nodes.find(
                  (candidate) => candidate.id === start.id,
                );
                return (
                  <button
                    className="graph-list-item"
                    key={start.id}
                    aria-pressed={selectedIds.includes(start.id)}
                    onClick={() =>
                      focusNode(start.id, view.path, item?.area_id)
                    }
                  >
                    {item?.name ?? start.id}
                    <small>{start.active ? "Включён" : "Выключен"}</small>
                  </button>
                );
              })}
            </div>
          )}
          {editable && (
            <div className="graph-panel-section">
              <h2>Добавить узел</h2>
              <div className="graph-palette">
                {Object.entries(kindLabels)
                  .filter(([kind]) =>
                    groupView
                      ? !["Start", "End"].includes(kind)
                      : kind !== "Return",
                  )
                  .map(([kind, label]) => (
                    <button key={kind} onClick={() => add(kind)}>
                      {label}
                    </button>
                  ))}
              </div>
            </div>
          )}
          {groupView && document && (
            <details className="graph-panel-section">
              <summary>Выходы группы</summary>
              {(document.outputs ?? []).map((output) => (
                <div className="graph-area-row" key={output}>
                  <code>{output}</code>
                  {editable && (
                    <button
                      onClick={() =>
                        apply({
                          ...draft,
                          outputs: draft.outputs?.filter(
                            (item) => item !== output,
                          ),
                        })
                      }
                    >
                      Убрать
                    </button>
                  )}
                </div>
              ))}
              {editable && (
                <form
                  className="graph-inline"
                  onSubmit={(event) => {
                    event.preventDefault();
                    const name =
                      new FormData(event.currentTarget)
                        .get("output")
                        ?.toString()
                        .trim() ?? "";
                    if (name && !draft.outputs?.includes(name)) {
                      apply({
                        ...draft,
                        outputs: [...(draft.outputs ?? []), name],
                      });
                      event.currentTarget.reset();
                    }
                  }}
                >
                  <input
                    name="output"
                    aria-label="Имя выхода группы"
                    required
                  />
                  <button>Добавить</button>
                </form>
              )}
            </details>
          )}
          {document && (
            <details className="graph-panel-section">
              <summary>Узлы схемы</summary>
              {document.nodes.map((item) => (
                <button
                  className="graph-list-item"
                  key={item.id}
                  aria-pressed={selectedIds.includes(item.id)}
                  onClick={() => focusNode(item.id, view.path, item.area_id)}
                >
                  {item.name || kindLabels[item.kind]}
                  <small>{kindLabels[item.kind]}</small>
                </button>
              ))}
            </details>
          )}
        </aside>
        <section className="graph-stage" aria-label="Схема обработки">
          <div className="graph-stage-heading">
            <span>
              {document
                ? `${document.nodes.length} узл. · ${document.edges.length} св.`
                : "Схема"}
            </span>
            <div className="graph-inline">
              {editable && draft.nodes.length > 1 && (
                <button
                  type="button"
                  title="Разместить узлы по ходу обработки. Отменяется одной правкой"
                  disabled={busy}
                  onClick={() => {
                    apply(arrangeGraph(current.current, availablePorts));
                    setCenter({});
                  }}
                >
                  Упорядочить схему
                </button>
              )}
              <button onClick={() => setCenter({})}>Вписать схему</button>
              {node && (
                <button onClick={() => setCenter({ node: node.id })}>
                  Вписать выделение
                </button>
              )}
              {lastView && (
                <button onClick={returnView}>Вернуться к виду</button>
              )}
              <button
                className="graph-expand"
                aria-pressed={expanded}
                onClick={() => {
                  setExpanded((prior) => !prior);
                  setCenter({});
                }}
              >
                {expanded ? "Показать панели" : "Скрыть панели"}
              </button>
            </div>
          </div>
          {document ? (
            <GraphCanvas
              key={JSON.stringify(view.path)}
              document={document}
              instancePath={view.path}
              groups={groups}
              library={library}
              selected={selectedIds}
              selectedArea={view.area}
              folded={folded}
              foldedAreas={foldedAreas}
              traceEdges={traceEdges}
              tracedNodes={tracedNodes}
              editable={editable}
              viewport={view.viewport}
              center={center}
              onSelect={select}
              onSelectArea={(areaId) => {
                setView((prior) => ({ ...prior, area: areaId, selected: [] }));
              }}
              onConnect={connect}
              onPosition={position}
              onViewport={(viewport) =>
                setView((prior) => ({ ...prior, viewport }))
              }
              onEdge={(edgeId) => {
                const edge = document.edges.find((item) => item.id === edgeId);
                if (edge)
                  focusNode(
                    edge.from_id,
                    view.path,
                    document.nodes.find((item) => item.id === edge.from_id)
                      ?.area_id,
                    edge.port,
                  );
              }}
            />
          ) : (
            <Notice>{nested.error}</Notice>
          )}
        </section>
        <aside className="graph-panel graph-details" aria-label="Параметры">
          {originSelected && editable && (
            <div className="graph-panel-section graph-selection-actions">
              <h2>Выбрано узлов · {selectedIds.length}</h2>
              <label>
                Перенести в область
                <select
                  value=""
                  onChange={(event) =>
                    apply(
                      moveNodesToArea(
                        current.current,
                        selectedIds,
                        event.target.value === "none"
                          ? undefined
                          : event.target.value,
                      ),
                    )
                  }
                >
                  <option value="" disabled>
                    Выберите область
                  </option>
                  <option value="none">Без области</option>
                  {draft.areas.map((item) => (
                    <option key={item.id} value={item.id}>
                      {item.name}
                    </option>
                  ))}
                </select>
              </label>
              <button className="outline" onClick={() => setModal("group")}>
                Сгруппировать выделение
              </button>
              <button className="graph-remove" onClick={removeSelection}>
                Удалить выбранные узлы
              </button>
            </div>
          )}
          {node && document ? (
            <NodeInspector
              key={instanceKey(view.path, node.id)}
              document={document}
              node={node}
              ports={ports}
              rules={rules}
              modules={modules}
              groups={groupOptions}
              editable={editable}
              busy={busy}
              focusedPort={port}
              onChange={changeNode}
              onStart={(activeStart) =>
                apply({
                  ...draft,
                  starts: draft.starts.map((start) =>
                    start.id === node.id
                      ? { ...start, active: activeStart }
                      : start,
                  ),
                })
              }
              onEntry={() => apply({ ...draft, entry_id: node.id })}
              onArea={(areaId) =>
                apply(
                  moveNodesToArea(
                    current.current,
                    [node.id],
                    areaId || undefined,
                  ),
                )
              }
              onTarget={(routePort, to) => connect(node.id, routePort, to)}
              onCreateTarget={(routePort, kind) => add(kind, node, routePort)}
              onFocusNode={(target) =>
                focusNode(
                  target,
                  view.path,
                  document.nodes.find((item) => item.id === target)?.area_id,
                )
              }
              onFold={(edgeId) =>
                setView((prior) => ({
                  ...prior,
                  folded: toggle(prior.folded, instanceKey(view.path, edgeId)),
                }))
              }
              onOpenGroup={() => void act(() => enterGroup(node))}
              onRemove={removeSelection}
              onModuleVersion={(selectedVersion) =>
                void act(() =>
                  replaceDependency(node, selectedVersion, "module"),
                )
              }
              onGroupVersion={(selectedVersion) =>
                void act(() =>
                  replaceDependency(node, selectedVersion, "group"),
                )
              }
              folded={(edgeId) => folded.has(instanceKey(view.path, edgeId))}
            >
              <OrderedConditions
                document={document}
                nodeId={node.id}
                ports={ports}
                editable={editable}
                onChange={apply}
                onFocusNode={(target) =>
                  focusNode(
                    target,
                    view.path,
                    document.nodes.find((item) => item.id === target)?.area_id,
                  )
                }
                onFocusEdge={(edgeId) => {
                  const edge = document.edges.find(
                    (item) => item.id === edgeId,
                  );
                  if (edge)
                    focusNode(
                      edge.from_id,
                      view.path,
                      document.nodes.find((item) => item.id === edge.from_id)
                        ?.area_id,
                      edge.port,
                    );
                }}
                dependencies={library}
              />
              {category === "graphs" &&
                ["End", "Return"].includes(node.kind) && (
                  <button
                    className="outline"
                    disabled={busy}
                    onClick={() => {
                      if (
                        !dirty ||
                        window.confirm(
                          "Сохранить текущий черновик для сборки YARA?",
                        )
                      )
                        void act(() => assemble(node));
                    }}
                  >
                    Собрать YARA до корня
                  </button>
                )}
            </NodeInspector>
          ) : area && document ? (
            <div className="graph-inspector-content">
              <h2>Область</h2>
              <label>
                Название области
                <input
                  disabled={!editable}
                  value={area.name}
                  onChange={(event) =>
                    apply({
                      ...draft,
                      areas: draft.areas.map((item) =>
                        item.id === area.id
                          ? { ...item, name: event.target.value }
                          : item,
                      ),
                    })
                  }
                />
              </label>
              {editable && (
                <div className="graph-area-coordinates">
                  {(["x", "y", "width", "height"] as const).map((key) => (
                    <label key={key}>
                      {
                        { x: "X", y: "Y", width: "Ширина", height: "Высота" }[
                          key
                        ]
                      }
                      <input
                        type="number"
                        value={area[key]}
                        min={
                          key === "width" || key === "height" ? 60 : undefined
                        }
                        onChange={(event) => {
                          const value = event.target.valueAsNumber;
                          if (
                            Number.isFinite(value) &&
                            (!["width", "height"].includes(key) || value >= 60)
                          )
                            apply({
                              ...draft,
                              areas: draft.areas.map((item) =>
                                item.id === area.id
                                  ? { ...item, [key]: value }
                                  : item,
                              ),
                            });
                        }}
                      />
                    </label>
                  ))}
                </div>
              )}
              {areaLinks && (
                <div className="graph-links">
                  <h3>Связи с другими областями</h3>
                  {[
                    ...areaLinks.incoming.map((edge) => ({
                      edge,
                      target: edge.from_id,
                    })),
                    ...areaLinks.outgoing.map((edge) => ({
                      edge,
                      target: edge.to_id,
                    })),
                  ].map(({ edge, target }) => (
                    <button
                      key={edge.id}
                      onClick={() =>
                        focusNode(
                          target,
                          view.path,
                          document.nodes.find((item) => item.id === target)
                            ?.area_id,
                        )
                      }
                    >
                      {edge.port} ·{" "}
                      {document.nodes.find((item) => item.id === target)
                        ?.name || target}
                    </button>
                  ))}
                </div>
              )}
              {editable && (
                <button
                  className="graph-remove"
                  onClick={() => {
                    if (
                      window.confirm(
                        "Удалить область и сохранить её узлы и связи?",
                      )
                    ) {
                      apply(removeArea(current.current, area.id));
                      select([]);
                    }
                  }}
                >
                  Удалить область
                </button>
              )}
            </div>
          ) : (
            <div className="graph-panel-empty">
              <h2>Параметры</h2>
              <p>Выберите узел или область.</p>
              {editable && (
                <p>
                  Перетащите линию от выхода к следующему узлу или укажите цель
                  в параметрах.
                </p>
              )}
              <p>
                {editable
                  ? "Чтобы переместить схему, удерживайте пробел и тяните полотно."
                  : "Перетащите полотно, чтобы просмотреть ветви схемы."}
              </p>
            </div>
          )}
        </aside>
      </div>
      {conflict && (
        <DraftConflict
          local={draft}
          remote={conflict}
          copyName={`${initial.card.name} — копия`}
          busy={busy}
          onClose={() => setConflict(undefined)}
          onReload={() => replaceDraft(conflict)}
          onCopy={(name) =>
            void act(async () => {
              const copy = await writes.create(category, name, {
                document: current.current,
              });
              if (open.current) {
                dirtyNow.current = false;
                location.hash = graphHash(category, copy.id);
              }
            })
          }
        />
      )}
      {modal === "area" && (
        <NameDialog
          title="Новая область"
          busy={busy}
          onClose={() => setModal(undefined)}
          onSubmit={addArea}
        />
      )}
      {modal === "copy" && version && (
        <NameDialog
          name={`${initial.card.name} — копия`}
          title="Черновик из версии"
          busy={busy}
          onClose={() => setModal(undefined)}
          onSubmit={(name) =>
            void act(async () => {
              const copy = await writes.create(category, name, {
                from_version_id: version.version_id,
              });
              if (open.current) location.hash = graphHash(category, copy.id);
            })
          }
        >
          {error && <p role="alert">{error}</p>}
        </NameDialog>
      )}
      {modal === "group" && (
        <NameDialog
          title="Группа из выделения"
          busy={busy}
          onClose={() => setModal(undefined)}
          onSubmit={(name) => void act(() => extract(name, admin))}
        >
          <p>
            {admin
              ? "После проверки группа будет опубликована и заменит выделенные узлы одним вызовом."
              : "Сохранится черновик группы для последующей публикации."}
          </p>
          {error && <p role="alert">{error}</p>}
        </NameDialog>
      )}
      {modal === "preview" && (
        <PreviewDialog
          onClose={() => setModal(undefined)}
          onStart={(sha) =>
            act(async () => {
              const revision = await check();
              if (revision === undefined) {
                setModal(undefined);
                return;
              }
              return (await writes.preview(id, revision, sha)).id;
            })
          }
        />
      )}
      {modal === "activate" && version && (
        <Modal
          title="Активировать версию"
          busy={busy}
          onClose={() => setModal(undefined)}
        >
          <div className="graph-dialog">
            <p>
              Новые запуски будут использовать ревизию {version.revision}.
              Текущая версия · {activeLabel}.
            </p>
            {error && <p role="alert">{error}</p>}
            <button
              className="primary"
              disabled={busy}
              onClick={() =>
                void act(async () => {
                  try {
                    await writes.activate(path, version.version_id, active);
                  } catch (cause) {
                    if (cause instanceof ApiError && cause.status === 409)
                      setActive(
                        (await graphReads.card(path)).active_version_id,
                      );
                    throw cause;
                  }
                  if (open.current) {
                    setActive(version.version_id);
                    setModal(undefined);
                    setMessage(`Ревизия ${version.revision} активна.`);
                  }
                })
              }
            >
              Подтвердить активацию
            </button>
          </div>
        </Modal>
      )}
      {yara && (
        <YaraPathDialog
          csrf={session.csrf_token}
          selection={yara}
          snapshot={{ root: baseline, groups }}
          onClose={() => setYara(undefined)}
        />
      )}
    </>
  );
}
