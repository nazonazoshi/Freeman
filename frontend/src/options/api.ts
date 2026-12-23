/**
 * オプション画面共通の JSON API 呼び出しヘルパー。
 *
 * すべての POST は X-CSRF-Token と Accept: application/json を付与し、
 * サーバの { error, code } 応答を OptionsApiError へ正規化する。
 */

export class OptionsApiError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = "OptionsApiError";
    this.status = status;
    this.code = code;
  }
}

interface ErrorPayload {
  error?: unknown;
  code?: unknown;
}

import { t } from "../i18n";

async function parseJSON(response: Response): Promise<unknown | undefined> {
  try {
    return await response.json();
  } catch {
    return undefined;
  }
}

async function requestJSON<T>(url: string, init: RequestInit): Promise<T> {
  let response: Response;
  try {
    response = await fetch(url, init);
  } catch {
    throw new OptionsApiError(0, t("options.api.error.network"));
  }

  const payload = await parseJSON(response);
  if (!response.ok) {
    const errPayload = (payload && typeof payload === "object" ? payload : {}) as ErrorPayload;
    const message =
      typeof errPayload.error === "string" && errPayload.error.trim() !== ""
        ? errPayload.error
        : response.status === 403
          ? t("options.api.error.csrf")
          : t("options.api.error.request_failed", { status: response.status });
    const code = typeof errPayload.code === "string" ? errPayload.code : undefined;
    throw new OptionsApiError(response.status, message, code);
  }

  if (payload === undefined) {
    throw new OptionsApiError(response.status, t("options.api.error.invalid_response"));
  }
  return payload as T;
}

export function optionsGet<T>(url: string): Promise<T> {
  return requestJSON<T>(url, {
    method: "GET",
    cache: "no-store",
    headers: { Accept: "application/json" },
  });
}

export function optionsPost<T>(url: string, csrfToken: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = {
    Accept: "application/json",
    "X-CSRF-Token": csrfToken,
  };
  const init: RequestInit = { method: "POST", headers };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  return requestJSON<T>(url, init);
}

export function errorMessage(error: unknown): string {
  if (error instanceof OptionsApiError) return error.message;
  if (error instanceof Error && error.message.trim() !== "") return error.message;
  return t("options.api.error.request_failed_generic");
}
