import { useState, useEffect } from "react";
import { messageOf } from "./api";

export const POLL_LIMIT = 40;
const noPolling = () => false;
type Loader<T> = (signal: AbortSignal) => Promise<T>;

interface Page<T> {
  load: Loader<T>;
  revision: number;
  data?: T;
  error?: string;
  paused?: boolean;
}

export function useData<T>(
  load: Loader<T>,
  polling: (data: T) => boolean = noPolling,
  interval = 2500,
) {
  const [page, setPage] = useState<Page<T>>();
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    let timer: number | undefined;
    let tries = 0;
    async function read() {
      try {
        const result = await load(signal);
        if (signal.aborted) return;
        const again = polling(result);
        const paused = again && ++tries >= POLL_LIMIT;
        setPage({ load, revision, data: result, paused });
        if (again && !paused) timer = window.setTimeout(read, interval);
      } catch (cause) {
        if (!signal.aborted)
          setPage((old) => ({
            load,
            revision,
            error: messageOf(cause),
            data: old?.load === load ? old.data : undefined,
          }));
      }
    }
    void read();
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [load, polling, revision, interval]);
  // Keep the content during a refresh, never a cursor or error from another page.
  const same = page?.load === load;
  const loading = !same || page?.revision !== revision;
  return {
    data: same ? page?.data : undefined,
    previous: page?.data,
    loading,
    paused: !loading && !!page?.paused,
    error: loading ? "" : (page?.error ?? ""),
    refresh: () => setRevision((n) => n + 1),
  };
}

export function useCursor() {
  const [stack, setStack] = useState<string[]>([""]);
  return {
    page: stack.length,
    cursor: stack.at(-1) ?? "",
    back: () =>
      setStack((s) => (s === stack && s.length > 1 ? s.slice(0, -1) : s)),
    next: (cursor: string) =>
      setStack((s) =>
        s === stack && s.at(-1) !== cursor ? [...s, cursor] : s,
      ),
    reset: () => setStack([""]),
  };
}
