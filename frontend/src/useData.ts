import { useState, useEffect } from "react";
import { messageOf } from "./api";

export const POLL_LIMIT = 40;
const noPolling = () => false;

export function useData<T>(
  load: (signal: AbortSignal) => Promise<T>,
  polling: (data: T) => boolean = noPolling,
  interval = 2500,
) {
  const [data, setData] = useState<T>();
  const [error, setError] = useState("");
  const [revision, setRevision] = useState(0);
  const [paused, setPaused] = useState(false);
  const [loading, setLoading] = useState(true);
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    let timer: number | undefined;
    let tries = 0;
    async function read() {
      try {
        const result = await load(signal);
        if (signal.aborted) return;
        setData(result);
        setError("");
        if (polling(result)) {
          if (++tries < POLL_LIMIT) timer = window.setTimeout(read, interval);
          else setPaused(true);
        }
      } catch (cause) {
        if (!signal.aborted) setError(messageOf(cause));
      } finally {
        if (!signal.aborted) setLoading(false);
      }
    }
    setLoading(true);
    setPaused(false);
    void read();
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [load, polling, revision, interval]);
  return {
    data,
    loading,
    paused,
    error,
    refresh: () => setRevision((n) => n + 1),
  };
}

export function useCursor() {
  const [stack, setStack] = useState<string[]>([""]);
  return {
    page: stack.length,
    cursor: stack.at(-1) ?? "",
    back: () => setStack((s) => (s.length > 1 ? s.slice(0, -1) : s)),
    next: (cursor: string) => setStack((s) => [...s, cursor]),
    reset: () => setStack([""]),
  };
}
