import { useCallback, useLayoutEffect, useRef, useState } from "react";
import { ChevronDown, Search as SearchIcon } from "lucide-react";
import type { Session } from "./api";
import { FileGlyph, Loading, Notice, Pagination } from "./common";
import { actorName, formatName, sizeOf, when } from "./format";
import {
  channels,
  fields,
  fieldLabels,
  filtersFor,
  hitLink,
  outcomes,
  searchInput,
  searchPost,
  searchRoute,
  statuses,
  tabs,
  tabUrl,
  type Hit,
  type HitPage,
  type Scope,
  type Tab,
} from "./searchModel";
import { useCursor, useData } from "./useData";
import { SearchYara } from "./SearchYara";
import "./search.css";

type Input = ReturnType<typeof searchInput>;
type Section = Exclude<Tab, "yara">;
type Route = NonNullable<ReturnType<typeof searchRoute>>;

function Filters({ scope }: { scope: Scope }) {
  return (
    <details>
      <summary>
        Фильтры <ChevronDown />
      </summary>
      <p>
        Все условия загрузки относятся к одному поступлению. Начало интервала
        включено, конец исключён.
      </p>
      <div className="lib-fields">
        {filtersFor(scope).map(({ name, label, type, options }) => (
          <label key={name}>
            {label}
            {options ? (
              <select name={name} aria-label={label}>
                <option value="">Все</option>
                {Object.entries(options).map(([v, text]) => (
                  <option key={v} value={v}>
                    {text}
                  </option>
                ))}
              </select>
            ) : (
              <input
                name={name}
                type={type ?? "text"}
                min={
                  type === "number"
                    ? name === "module_version"
                      ? 1
                      : 0
                    : undefined
                }
                step={type ? 1 : undefined}
              />
            )}
          </label>
        ))}
      </div>
    </details>
  );
}

const sourceLabels: Record<Scope, string> = {
  files: "Оригинал",
  uploads: "Поступление",
  nodes: "Шаг",
  actions: "Действие",
  scans: "Проверка YARA",
};

function Origin({ hit }: { hit: Hit }) {
  const values = {
    "ID источника": hit.source_id,
    "ID загрузившего": hit.actor_id,
    "ID партии": hit.batch_id,
    "ID инициатора": hit.requested_by,
    "ID входного файла": hit.artifact_id,
    "ID автора проверки": hit.author_id,
    "ID запуска": hit.run_id,
    "ID шага": hit.activation_id,
    "ID узла": hit.node_id,
    Группы: hit.instance_path?.join(" / "),
    "Версия графа": hit.version,
    Выход: hit.port,
    "ID модуля": hit.module_id,
    "ID проверки": hit.job_id,
    "SHA-1": hit.sha1,
    MD5: hit.md5,
  };
  return (
    <details>
      <summary>
        {sourceLabels[hit.scope]} · Источник и хеши <ChevronDown />
      </summary>
      <dl className="pairs">
        {Object.entries(values).map(
          ([label, value]) =>
            value && (
              <div key={label}>
                <dt>{label}</dt>
                <dd>
                  <code>{value}</code>
                </dd>
              </div>
            ),
        )}
      </dl>
    </details>
  );
}

function HitRow({ hit: h }: { hit: Hit }) {
  const title = h.batch_id
    ? "Открыть поступление"
    : h.job_id
      ? "Открыть проверку"
      : h.activation_id
        ? "Открыть шаг"
        : "Открыть файл";
  return (
    <li>
      <div className="row">
        <strong>
          <FileGlyph format={h.format} />
          <bdi>{h.name}</bdi>
        </strong>
        <time dateTime={h.time} title={h.time}>
          {when(h.time)}
        </time>
      </div>
      <p className="search-file">
        <span>
          {formatName(h.format)} · {sizeOf(h.size)}
        </span>
        <code title="SHA-256">{h.sha256}</code>
      </p>
      {h.batch_id && (
        <div>
          <bdi title={h.actor_id}>{actorName(h.actor_login ?? "")}</bdi>
          {" · "}
          {h.channel && channels[h.channel]}
          {" · "}
          {h.status && statuses[h.status]}
          {" · позиция в партии "}
          {h.position}
        </div>
      )}
      {h.activation_id && (
        <div>
          Узел <bdi>{h.node_name || h.node_id}</bdi>
          {h.module_name && (
            <>
              {" "}
              · модуль <bdi>{h.module_name}</bdi>
              {h.module_version && " v" + h.module_version}
            </>
          )}
          {h.artifact_id && (
            <>
              {" · вход "}
              <code title={h.artifact_id}>{h.artifact_id.slice(0, 8)}</code>
            </>
          )}
        </div>
      )}
      {h.scan_kind && (
        <div>
          {h.scan_kind === "archive"
            ? "YARA по байтам оригинала"
            : "YARA на входе узла"}
          {h.outcome && <> · {outcomes[h.outcome] ?? h.outcome}</>}
          {h.rules?.length ? " · " + h.rules.join(", ") : null}
          {h.error_code && (
            <>
              {" "}
              · <code>{h.error_code}</code>
            </>
          )}
        </div>
      )}
      {h.field && (
        <div className="search-match">
          {fieldLabels[h.field]}
          {h.path && (
            <>
              {" "}
              · <code>{h.path}</code>
            </>
          )}
          {h.score != null && (
            <>
              {" "}
              · сходство{" "}
              {h.score.toLocaleString("ru-RU", { maximumFractionDigits: 4 })}
            </>
          )}
          <code className="search-fragment">{h.snippet || "«»"}</code>
        </div>
      )}
      <Origin hit={h} />
      <div className="lib-actions">
        <a href={hitLink(h)}>{title}</a>
        {h.graph_id && h.version && h.run_id && h.activation_id && (
          <a
            href={`#/graphs/${h.graph_id}/versions/${h.version}?run=${h.run_id}&step=${h.activation_id}&from=search`}
          >
            Узел в исполненной версии
          </a>
        )}
      </div>
    </li>
  );
}

function Hits({ input, csrf }: { input: Input; csrf: string }) {
  const nav = useCursor();
  const load = useCallback(
    (signal: AbortSignal) =>
      searchPost<HitPage>(
        input.url,
        csrf,
        { ...input.body, cursor: nav.cursor || undefined },
        signal,
      ),
    [input, csrf, nav.cursor],
  );
  const { data, error, loading, refresh } = useData(load);
  if (loading) return <Loading />;
  if (error) return <Notice retry={refresh}>{error}</Notice>;
  if (!data) return null;
  return (
    <section className="panel">
      {data.building && (
        <Notice warning retry={refresh}>
          Индекс строится. Результаты пока неполные.
        </Notice>
      )}
      <p role="status" className="search-count">
        {data.items.length
          ? "Совпадений на странице · " + data.items.length
          : data.building
            ? "Совпадений пока нет."
            : "Ничего не найдено."}
        {data.items.length > 0 && (
          <span>
            Оригиналов · {new Set(data.items.map((item) => item.sha256)).size}
          </span>
        )}
      </p>
      <ul className="search-list" aria-label="Совпадения">
        {data.items.map((h) => (
          <HitRow key={h.source_id} hit={h} />
        ))}
      </ul>
      <Pagination nav={nav} next={data.next_cursor} />
    </section>
  );
}

function SearchForm({ tab, csrf }: { tab: Section; csrf: string }) {
  const initial =
    tab === "metadata" ? "files" : tab === "results" ? "actions" : undefined;
  const [scope, setScope] = useState<Scope | undefined>(initial);
  const [mode, setMode] = useState("literal");
  const [issue, setIssue] = useState("");
  const [submitted, setSubmitted] = useState<{ input: Input; id: number }>();
  const serial = useRef(0);

  function invalidate() {
    setIssue("");
    setSubmitted(undefined);
  }
  return (
    <>
      <form
        className="panel"
        autoComplete="off"
        onChange={invalidate}
        onReset={() => {
          invalidate();
          setScope(initial);
          setMode("literal");
        }}
        onSubmit={(e) => {
          e.preventDefault();
          try {
            const input = searchInput(new FormData(e.currentTarget), scope);
            setIssue("");
            setSubmitted({ input, id: ++serial.current });
          } catch (error) {
            setIssue(
              error instanceof Error
                ? error.message
                : "Проверьте параметры поиска.",
            );
          }
        }}
      >
        {scope ? (
          <>
            <div className="lib-fields">
              <label>
                Область
                <select
                  aria-label="Область"
                  value={scope}
                  onChange={(e) => setScope(e.target.value as Scope)}
                >
                  {tab === "metadata" ? (
                    <>
                      <option value="files">Оригиналы</option>
                      <option value="uploads">Поступления</option>
                    </>
                  ) : (
                    <>
                      <option value="actions">Действия</option>
                      <option value="nodes">Все узлы</option>
                      <option value="scans">Предыдущие проверки YARA</option>
                    </>
                  )}
                </select>
              </label>
              <label>
                Поле
                <select key={scope} aria-label="Поле" name="field">
                  <option value="">Все поля</option>
                  {fields[scope].map((f) => (
                    <option key={f} value={f}>
                      {fieldLabels[f]}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Режим
                <select
                  aria-label="Режим"
                  name="mode"
                  value={mode}
                  onChange={(e) => setMode(e.target.value)}
                >
                  <option value="literal">Подстрока</option>
                  <option value="exact">Точное значение</option>
                  <option value="fuzzy">Нечёткий</option>
                </select>
              </label>
              {mode === "fuzzy" && (
                <label>
                  Порог сходства
                  <input
                    name="threshold"
                    type="number"
                    min="0"
                    max="1"
                    defaultValue="0.45"
                    step="any"
                    required
                  />
                </label>
              )}
            </div>
            {scope === "actions" && (
              <p>
                Поиск по тексту и JSON действий. Чтобы проверить байты
                оригинала, откройте «Проверить YARA».
              </p>
            )}
            {scope === "scans" && (
              <p>
                Сохранённые проверки входов узлов и оригиналов. Новый анализ не
                запускается.
              </p>
            )}
            <label>
              Искать
              <input
                name="query"
                type="search"
                maxLength={512}
                placeholder="Введите текст или укажите фильтры"
                spellCheck={false}
              />
            </label>
            <Filters scope={scope} />
          </>
        ) : (
          <label>
            Хеш файла
            <input
              name="hash"
              aria-label="Хеш файла"
              type="text"
              placeholder="MD5, SHA-1 или SHA-256 целиком"
              spellCheck={false}
              required
            />
            <small>Вставьте полную контрольную сумму из карточки файла.</small>
          </label>
        )}
        <div className="lib-actions">
          <button type="submit" className="primary">
            <SearchIcon />
            Найти
          </button>
          <button type="reset" className="outline">
            Сбросить
          </button>
        </div>
        {issue && <Notice>{issue}</Notice>}
      </form>
      {submitted && (
        <Hits input={submitted.input} key={submitted.id} csrf={csrf} />
      )}
    </>
  );
}

export default function Search({
  session,
  route,
  hidden,
}: {
  session: Session;
  route: Route;
  hidden: boolean;
}) {
  const { tab, job, sha } = route;
  const back = useRef<{ link: HTMLAnchorElement; top: number } | undefined>(
    undefined,
  );
  useLayoutEffect(() => {
    const saved = back.current;
    if (
      !hidden &&
      saved?.link.isConnected &&
      saved.link.getClientRects().length
    ) {
      saved.link.focus({ preventScroll: true });
      window.scrollTo(0, saved.top);
      back.current = undefined;
    }
  }, [hidden, tab, job, sha]);
  // The result view and its cursor live only for this session. No query or
  // rule text goes into browser history, storage or an address.
  const section = tab === "yara" ? (sha ? "results" : undefined) : tab;
  return (
    <main
      className="wrap library archive-search"
      hidden={hidden}
      onClickCapture={(e) => {
        const link = (e.target as Element).closest("a");
        if (link instanceof HTMLAnchorElement && link.closest(".search-list"))
          back.current = { link, top: window.scrollY };
      }}
    >
      <h1>Поиск по архиву</h1>
      <nav className="search-tabs" aria-label="Режимы поиска">
        {(Object.keys(tabs) as Tab[]).map((t) => (
          <a
            key={t}
            href={tabUrl(t)}
            aria-current={tab === t ? "page" : undefined}
          >
            {tabs[t]}
          </a>
        ))}
      </nav>
      {section && (
        <div className="search-view" hidden={tab === "yara"}>
          <SearchForm key={section} tab={section} csrf={session.csrf_token} />
        </div>
      )}
      {tab === "yara" && <SearchYara session={session} id={job} sha={sha} />}
    </main>
  );
}
