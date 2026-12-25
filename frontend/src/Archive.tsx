import { useCallback } from "react";
import {
  Archive as ArchiveIcon,
  ChevronRight,
  TriangleAlert,
} from "lucide-react";
import { api, type FilePage } from "./api";
import {
  FileGlyph,
  Loading,
  Notice,
  Pagination,
  Refresh,
  RunStatus,
} from "./common";
import { explain, formatName, pending, sizeOf, when } from "./format";
import { Upload } from "./Upload";
import { useCursor, useData } from "./useData";

function hasPending(page: FilePage) {
  return page.items.some((file) => pending(file.latest_run));
}

export function Archive({ csrf }: { csrf?: string }) {
  const nav = useCursor();
  const load = useCallback(
    (signal: AbortSignal) => api.files(nav.cursor, signal),
    [nav.cursor],
  );
  const { data, loading, paused, error, refresh } = useData(load, hasPending);
  return (
    <main className="wrap">
      <h1>Архив файлов</h1>
      {csrf ? (
        <Upload
          csrf={csrf}
          onSuccess={() => {
            nav.reset();
            refresh();
          }}
        />
      ) : (
        <p className="subtle">
          У вас доступ только для чтения. Загрузка файлов и повторный анализ
          доступны аналитикам.
        </p>
      )}
      <section aria-label="Сохранённые файлы" className="panel archive">
        <div className="row">
          <h2>Сохранённые файлы</h2>
          <Refresh busy={loading} onClick={refresh} />
        </div>
        {error && <Notice retry={refresh}>{error}</Notice>}
        {paused && (
          <p className="subtle">
            Автообновление приостановлено. Нажмите «Обновить», чтобы проверить
            анализ.
          </p>
        )}
        {loading && !data && <Loading />}
        {data && data.items.length === 0 && (
          <div className="empty">
            <ArchiveIcon />
            <strong>В архиве пока пусто</strong>
            {csrf && (
              <p>
                Загрузите первый файл или добавьте его в отслеживаемую папку.
              </p>
            )}
          </div>
        )}
        {data && data.items.length > 0 && (
          <>
            <div className="list-head" aria-hidden>
              <span>Имя и SHA-256</span>
              <span>Формат</span>
              <span>Размер</span>
              <span>Добавлен</span>
              <span>Анализ</span>
            </div>
            <ul className="file-list">
              {data.items.map((file) => (
                <li key={file.sha256}>
                  <a className="file-row" href={"#/files/" + file.sha256}>
                    <span className="identity">
                      <FileGlyph format={file.format} />
                      <span>
                        <bdi title={file.name}>{file.name}</bdi>
                        <code title={file.sha256}>
                          {file.sha256.slice(0, 12)}…{file.sha256.slice(-6)}
                        </code>
                      </span>
                    </span>
                    <span className="format">
                      {formatName(file.format)}
                      {file.warning && (
                        <span
                          className="warn-icon"
                          title={explain(file.warning)}
                        >
                          <TriangleAlert aria-label="Предупреждение" />
                        </span>
                      )}
                    </span>
                    <span className="size">{sizeOf(file.size)}</span>
                    <time dateTime={file.created_at}>
                      {when(file.created_at)}
                    </time>
                    <RunStatus run={file.latest_run ?? null} />
                    <ChevronRight className="chevron" />
                  </a>
                </li>
              ))}
            </ul>
            <Pagination nav={nav} next={data.next_cursor} />
          </>
        )}
      </section>
    </main>
  );
}
