import { useState } from "react";
import { Activity } from "lucide-react";
import { api } from "./api";
import { Loading, Modal, Notice, Refresh } from "./common";
import { explain, when } from "./format";
import { useData } from "./useData";

interface Scan {
  mode?: string;
  scanned?: number;
  accepted?: number;
  duplicates?: number;
  pending?: number;
  failed?: number;
  errors?: { name: string; code: string }[];
}
const watch = () => true;

export function Health() {
  const [show, setShow] = useState(false);
  const { data, loading, error, refresh, paused } = useData(
    api.status,
    watch,
    15000,
  );
  const scan: Scan = data?.watcher.detail ?? {};
  const ok =
    !error &&
    data?.watcher.alive &&
    data.worker.alive &&
    data.queue.expired === 0 &&
    !scan.failed &&
    !paused;
  const text = error
    ? "Нет связи"
    : !data
      ? "Проверка…"
      : paused
        ? "Проверить сервисы"
        : ok
          ? "Очередь и папка работают"
          : "Проверьте сервисы";
  return (
    <>
      <button
        className={"health " + (ok ? "up" : "")}
        onClick={() => {
          setShow(true);
          refresh();
        }}
        aria-label="Статус сервисов"
      >
        <Activity />
        <span>{text}</span>
      </button>
      {show && (
        <Modal title="Статус сервисов" onClose={() => setShow(false)}>
          {loading && !data && <Loading />}
          {error && <Notice retry={refresh}>{error}</Notice>}
          {data && (
            <>
              <h3>Очередь обработки</h3>
              <p>
                {data.worker.alive ? "Работает" : "Нет связи"} ·{" "}
                {when(data.worker.last_seen)}
              </p>
              <dl className="pairs">
                <dt>Обработчики</dt>
                <dd>{data.queue.workers}</dd>
                <dt>Ожидают</dt>
                <dd>{data.queue.queued}</dd>
                <dt>В работе</dt>
                <dd>{data.queue.running}</dd>
                <dt>Возраст старейшей задачи</dt>
                <dd>{Math.ceil(data.queue.oldest_seconds)} с</dd>
                <dt>Просрочено</dt>
                <dd>{data.queue.expired}</dd>
              </dl>
              <h3>Отслеживаемая папка</h3>
              <p>
                {data.watcher.alive ? "Работает" : "Нет связи"} ·{" "}
                {when(data.watcher.last_seen)}
              </p>
              <dl className="pairs">
                <dt>Режим</dt>
                <dd>
                  {scan.mode === "ready"
                    ? "Маркер .ready"
                    : scan.mode === "stable"
                      ? "Ожидание стабильного размера"
                      : "—"}
                </dd>
                <dt>Проверено</dt>
                <dd>{scan.scanned ?? "—"}</dd>
                <dt>Принято</dt>
                <dd>{scan.accepted ?? "—"}</dd>
                <dt>Из них дубликатов</dt>
                <dd>{scan.duplicates ?? "—"}</dd>
                <dt>Ожидают приёма</dt>
                <dd>{scan.pending ?? "—"}</dd>
                <dt>Ошибок</dt>
                <dd>{scan.failed ?? "—"}</dd>
              </dl>
              <p>
                Здесь показаны очередь и наблюдатель папки. Команда{" "}
                <code>./afr start</code> также запускает исполнитель Python и
                YARA. При ручном запуске через <code>./afr up</code> выполните{" "}
                <code>./afr runner</code> во втором терминале.
              </p>
              {scan.errors?.map(({ name, code }, i) => (
                <Notice key={i}>
                  {name && (
                    <>
                      <bdi>{name}</bdi> —{" "}
                    </>
                  )}{" "}
                  {explain(code)}
                </Notice>
              ))}
              <Refresh busy={loading} onClick={refresh} />
            </>
          )}
        </Modal>
      )}
    </>
  );
}
