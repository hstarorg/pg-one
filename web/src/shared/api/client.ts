import i18n from "@/i18n";

interface RequestOptions {
  method?: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
  data?: unknown;
  headers?: Record<string, string>;
  signal?: AbortSignal;
}

export class APIError extends Error {
  readonly code?: string;
  readonly fieldErrors?: Record<string, string>;
  readonly details?: unknown;

  constructor(
    message: string,
    readonly status: number,
    options?: { code?: string; fieldErrors?: Record<string, string>; details?: unknown },
  ) {
    super(message);
    this.code = options?.code;
    this.fieldErrors = options?.fieldErrors;
    this.details = options?.details;
  }
}

export async function request<T>(
  path: string,
  { method = "GET", data, headers: extraHeaders, signal }: RequestOptions = {},
): Promise<T> {
  const headers = new Headers({ Accept: "application/json" });
  if (data !== undefined) headers.set("Content-Type", "application/json");
  if (extraHeaders) {
    for (const [k, v] of Object.entries(extraHeaders)) {
      if (v) headers.set(k, v);
    }
  }

  const response = await fetch(`/api/v1${path}`, {
    method,
    headers,
    credentials: "same-origin",
    body: data === undefined ? undefined : JSON.stringify(data),
    signal,
  });

  if (!response.ok) {
    const error: unknown = await response.json().catch(() => null);
    const obj = error && typeof error === "object" ? (error as Record<string, unknown>) : null;
    const message = typeof obj?.message === "string" ? obj.message : i18n.t("common.errors.requestFailed");
    const code = typeof obj?.code === "string" ? obj.code : undefined;
    const fieldErrors =
      obj?.fieldErrors && typeof obj.fieldErrors === "object"
        ? (obj.fieldErrors as Record<string, string>)
        : undefined;
    throw new APIError(message, response.status, { code, fieldErrors, details: obj });
  }

  if (response.status === 204) return undefined as T;
  return response.json() as Promise<T>;
}

export function errorMessage(error: unknown) {
  return error instanceof APIError ? error.message : i18n.t("common.errors.unreachable");
}
