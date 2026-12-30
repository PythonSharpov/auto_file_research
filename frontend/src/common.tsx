import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  Check,
  ChevronLeft,
  ChevronRight,
  CircleAlert,
  Copy,
  File,
  FileArchive,
  FileImage,
  FileText,
  LoaderCircle,
  RefreshCw,
  X,
} from "lucide-react";
import type { Run } from "./api";
import { statusLabel } from "./format";
import type { useCursor } from "./useData";

export function Brand() {
  return (
    <a className="brand" href="#/" aria-label="AFR — конвейер">
      <img src="/mark.svg" alt="" width={38} height={38} />
      AFR
    </a>
  );
}

export function Loading() {
  return (
    <p className="loading" role="status">
      <LoaderCircle className="spin" />
      Загрузка…
    </p>
  );
}

export function Notice({
  children,
  retry,
  warning = false,
}: {
  children: ReactNode;
  retry?: () => void;
  warning?: boolean;
}) {
  return (
    <div className={"notice" + (warning ? " warning" : "")} role="alert">
      <CircleAlert />
      <span>{children}</span>
      {retry && (
        <button className="plain" onClick={retry}>
          Повторить
        </button>
      )}
    </div>
  );
}
export function Refresh({
  onClick,
  busy = false,
}: {
  onClick: () => void;
  busy?: boolean;
}) {
  return (
    <button className="plain refresh" onClick={onClick} disabled={busy}>
      <RefreshCw className={busy ? "spin" : ""} />
      Обновить
    </button>
  );
}
export function Modal({
  title,
  children,
  onClose,
  busy = false,
}: {
  title: string;
  children: ReactNode;
  onClose: () => void;
  busy?: boolean;
}) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dialog = ref.current!;
    dialog.showModal();
    return () => dialog.close();
  }, []);
  return (
    <dialog
      aria-label={title}
      ref={ref}
      onCancel={(event) => {
        event.preventDefault();
        if (!busy) onClose();
      }}
    >
      <div className="row">
        <h2>{title}</h2>
        <button
          className="icon"
          aria-label="Закрыть"
          onClick={onClose}
          disabled={busy}
        >
          <X />
        </button>
      </div>
      {children}
    </dialog>
  );
}

export function Pagination({
  nav,
  next,
  onNavigate,
}: {
  nav: ReturnType<typeof useCursor>;
  next?: string | null;
  onNavigate?: () => void;
}) {
  if (nav.page === 1 && !next) return null;
  return (
    <div className="pagination">
      <button
        className="icon"
        disabled={nav.page === 1}
        onClick={() => {
          onNavigate?.();
          nav.back();
        }}
        aria-label="Предыдущая страница"
      >
        <ChevronLeft />
      </button>
      Страница {nav.page}
      <button
        className="icon"
        disabled={!next}
        onClick={() => {
          if (!next) return;
          onNavigate?.();
          nav.next(next);
        }}
        aria-label="Следующая страница"
      >
        <ChevronRight />
      </button>
    </div>
  );
}

export function FileGlyph({ format }: { format: string }) {
  const Icon =
    format === "PNG"
      ? FileImage
      : format === "ZIP"
        ? FileArchive
        : ["UTF-8", "PDF"].includes(format)
          ? FileText
          : File;
  return (
    <span aria-hidden className="file-icon" data-format={format}>
      <Icon />
    </span>
  );
}

export function RunStatus({ run }: { run: Run | null }) {
  return run ? (
    <span className={"badge " + run.status}>{statusLabel[run.status]}</span>
  ) : (
    <span>—</span>
  );
}

export function CopyHash({ name, value }: { name: string; value: string }) {
  const [result, setResult] = useState("");
  useEffect(() => {
    if (!result) return;
    const id = window.setTimeout(() => setResult(""), 2400);
    return () => window.clearTimeout(id);
  }, [result]);
  async function copy() {
    try {
      await navigator.clipboard.writeText(value);
      setResult("Скопировано");
    } catch {
      setResult("Выделите хеш и скопируйте вручную");
    }
  }
  return (
    <div className="hash">
      <dt>{name}</dt>
      <dd>
        <code>{value}</code>
        <button
          className="icon"
          title={"Копировать " + name}
          aria-label={"Копировать " + name}
          onClick={copy}
        >
          {result === "Скопировано" ? <Check /> : <Copy />}
        </button>
        {result && <small role="status">{result}</small>}
      </dd>
    </div>
  );
}
