import { useCallback, useEffect, useState } from "react";
import type { components } from "./api/schema.ts";

type Schemas = components["schemas"];
export type Finding = Schemas["Finding"];
export type FindingDetail = Schemas["FindingDetail"];
export type FindingList = Schemas["FindingList"];
export type FindingStatus = Schemas["FindingStatus"];
export type Resource = Schemas["Resource"];
export type ResourceKind = Schemas["ResourceKind"];
export type ResourceList = Schemas["ResourceList"];
export type Rule = Schemas["Rule"];
export type RuleList = Schemas["RuleList"];
export type Session = Schemas["Session"];
export type Severity = Schemas["Severity"];
export type Source = Schemas["Source"];
export type SourceList = Schemas["SourceList"];
export type TokenCreated = Schemas["TokenCreated"];
export type TokenList = Schemas["TokenList"];
export type Version = Schemas["Version"];

export class ApiError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

/** Sent to the window after something on the server changed. */
export const changedEvent = "torqbit:changed";

let csrf = "";
let signedOut = () => {};

/** Remembers the session for later requests. */
export function setSession(token: string, onSignedOut: () => void) {
  csrf = token;
  signedOut = onSignedOut;
}

export async function request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (method !== "GET") headers["X-CSRF-Token"] = csrf;
  let res: Response;
  try {
    res = await fetch("/api/v1" + path, { method, headers, signal, body: body === undefined ? undefined : JSON.stringify(body) });
  } catch (e) {
    if (signal?.aborted) throw e;
    throw new ApiError(0, "The Torqbit server cannot be reached. Check that it is running.");
  }
  if (res.ok) {
    if (method !== "GET") window.dispatchEvent(new Event(changedEvent));
    return (res.status === 204 ? undefined : await res.json()) as T;
  }
  let message = `The server answered with status ${res.status}.`;
  try {
    message = sentence(((await res.json()) as Schemas["Error"]).error);
  } catch {
    // not JSON, for example from a proxy
  }
  if (res.status === 401 && path !== "/session") signedOut();
  throw new ApiError(res.status, message);
}

function sentence(s: string): string {
  return s.charAt(0).toUpperCase() + s.slice(1) + (/[.!?]$/.test(s) ? "" : ".");
}

/** Loads a path, again when it changes and when the window gets focus. */
export function useApi<T>(path: string) {
  const [state, setState] = useState<{ path: string; data?: T; error?: string }>({ path });
  const [turn, setTurn] = useState(0);
  const reload = useCallback(() => setTurn((n) => n + 1), []);

  useEffect(() => {
    const stop = new AbortController();
    request<T>("GET", path, undefined, stop.signal).then(
      (data) => setState({ path, data }),
      (e: Error) => {
        // Keep showing what we have if only a refresh failed.
        if (!stop.signal.aborted) setState((s) => ({ path, data: s.path === path ? s.data : undefined, error: e.message }));
      },
    );
    return () => stop.abort();
  }, [path, turn]);

  useEffect(() => {
    window.addEventListener("focus", reload);
    return () => window.removeEventListener("focus", reload);
  }, [reload]);

  const fresh = state.path === path;
  return { data: fresh ? state.data : undefined, error: fresh ? state.error : undefined, reload };
}

/** Like useApi, and loads again when findings change anywhere in the app. */
export function useLiveApi<T>(path: string) {
  const api = useApi<T>(path);
  const { reload } = api;
  useEffect(() => {
    window.addEventListener(changedEvent, reload);
    return () => window.removeEventListener(changedEvent, reload);
  }, [reload]);
  return api;
}
