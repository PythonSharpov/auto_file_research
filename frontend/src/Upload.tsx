import { useEffect, useRef, useState, type DragEvent } from "react";
import {
  ArrowUpRight,
  CircleCheck,
  CloudUpload,
  FileIcon,
  Files,
  RotateCw,
  X,
} from "lucide-react";
import { messageOf, requestKey, upload, type Batch } from "./api";
import { Notice } from "./common";
import { explain, sizeOf } from "./format";

interface Row {
  file: File;
  result?: Batch["items"][number];
}
interface Attempt {
  indices: number[];
  key: string;
}

export function Upload({
  csrf,
  onSuccess,
}: {
  csrf: string;
  onSuccess: () => void;
}) {
  const input = useRef<HTMLInputElement>(null);
  const controller = useRef<AbortController | null>(null);
  const [dragging, setDragging] = useState(false);
  const [rows, setRows] = useState<Row[]>([]);
  const [progress, setProgress] = useState<number | null>(null);
  const [error, setError] = useState("");
  const [retry, setRetry] = useState<Attempt>();
  const busy = progress !== null;

  useEffect(() => {
    return () => {
      controller.current?.abort();
    };
  }, []);

  async function send(source: Row[], attempt: Attempt) {
    if (controller.current) return;
    const { indices, key } = attempt;
    const job = new AbortController();
    controller.current = job;
    setProgress(0);
    setRows(source);
    setError("");
    setRetry(undefined);
    try {
      const response = await upload(
        indices.map((i) => source[i]!.file),
        csrf,
        key,
        setProgress,
        job.signal,
      );
      const next = [...source];
      indices.forEach((index, pos) => {
        next[index] = { ...source[index]!, result: response.items[pos] };
      });
      setRows(next);
      onSuccess();
    } catch (cause) {
      if (job.signal.aborted) return;
      setError(messageOf(cause));
      setRetry(attempt);
    } finally {
      if (!job.signal.aborted) setProgress(null);
      controller.current = null;
    }
  }

  function start(files: FileList | null) {
    if (!files?.length || busy) return;
    const source = Array.from(files, (file) => ({ file }));
    void send(source, { indices: source.map((_, i) => i), key: requestKey() });
  }
  function drop(event: DragEvent) {
    event.preventDefault();
    setDragging(false);
    start(event.dataTransfer.files);
  }

  return (
    <section aria-label="Загрузка файлов" className="upload">
      <div
        className={"drop" + (dragging ? " dragging" : "")}
        onDragOver={(e) => {
          e.preventDefault();
          if (!busy) setDragging(true);
        }}
        onDragLeave={(e) => {
          if (!e.currentTarget.contains(e.relatedTarget as Node | null))
            setDragging(false);
        }}
        onDrop={drop}
      >
        <span className="drop-icon" aria-hidden>
          <CloudUpload />
        </span>
        <div>
          <h2>
            {dragging ? "Отпустите для загрузки" : "Перетащите файлы сюда"}
          </h2>
          <p>
            Новые файлы попадут в очередь анализа. Дубликаты сохранят свою
            историю.
          </p>
        </div>
        <input
          type="file"
          multiple
          hidden
          ref={input}
          aria-label="Файлы для загрузки"
          onChange={(event) => {
            start(event.target.files);
            event.target.value = "";
          }}
        />
        <button
          className="primary"
          disabled={busy}
          onClick={() => input.current?.click()}
        >
          <Files />
          Выбрать файлы
        </button>
      </div>
      {rows.length > 0 && (
        <div className="panel results">
          <div className="row" role="status">
            <h2>
              {busy
                ? progress === 100
                  ? "Проверяем файлы…"
                  : "Загрузка " + progress + " %"
                : error
                  ? "Ошибка загрузки"
                  : "Результаты загрузки"}
            </h2>
            {!busy && (
              <button
                className="icon"
                aria-label="Скрыть результаты"
                onClick={() => setRows([])}
              >
                <X />
              </button>
            )}
          </div>
          {busy && (
            <progress
              value={progress}
              max="100"
              aria-label="Прогресс загрузки"
            />
          )}
          {retry && (
            <Notice retry={() => void send(rows, retry)}>{error}</Notice>
          )}
          <ul>
            {rows.map(({ file, result }, index) => (
              <li key={index}>
                <FileIcon />
                <span className="name">
                  <bdi>{file.name}</bdi>
                </span>
                <span className="subtle">{sizeOf(file.size)}</span>
                {result?.status === "rejected" ? (
                  <>
                    <span className="bad">{explain(result.error_code)}</span>
                    <button
                      className="plain"
                      disabled={busy}
                      onClick={() =>
                        void send(rows, { indices: [index], key: requestKey() })
                      }
                    >
                      <RotateCw />
                      Повторить отправку
                    </button>
                  </>
                ) : result ? (
                  <>
                    <span className={"result " + result.status}>
                      <CircleCheck />
                      {result.status === "new" ? "Новый" : "Дубликат"}
                    </span>
                    {result.sha256 && (
                      <a href={"#/files/" + result.sha256}>
                        Открыть
                        <ArrowUpRight />
                      </a>
                    )}
                  </>
                ) : (
                  <span>{error ? "Ошибка загрузки" : "Отправка…"}</span>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
    </section>
  );
}
