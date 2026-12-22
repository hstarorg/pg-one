import { request } from "@/shared/api/client";

export interface QueryColumn {
  name: string;
  typeOid: number;
}

export interface QueryErrorDetail {
  code: string;
  message: string;
  detail?: string;
  hint?: string;
  position?: number;
}

export interface RunQueryResponse {
  queryId: string;
  status: "succeeded" | "rejected" | "failed" | "cancelled";
  columns?: QueryColumn[];
  rows?: unknown[][];
  durationMs: number;
  returnedRows: number;
  truncated: boolean;
  truncatedReason?: "row_limit" | "byte_limit";
  executedRole?: string;
  error?: QueryErrorDetail;
}

export interface QueryHistoryItem {
  id: string;
  databaseId: string;
  databaseName: string;
  kind: "sql" | "preview";
  explained?: boolean;
  sqlText: string;
  status: "succeeded" | "rejected" | "failed" | "cancelled";
  durationMs: number;
  returnedRows: number;
  truncated: boolean;
  errorCode?: string;
  errorMessage?: string;
  createdAt: string;
}

export type QuerySessionMode = "admin_ro" | "query_role";

export interface SavedQuery {
  id: string;
  databaseId: string;
  databaseName: string;
  name: string;
  sql: string;
}

export async function listSavedQueries(serverId: string, signal?: AbortSignal) {
  const result = await request<{ queries: SavedQuery[] }>(
    `/servers/${encodeURIComponent(serverId)}/saved-queries`, { signal },
  );
  return result.queries;
}

export function saveQuery(serverId: string, data: { databaseId: string; name: string; sql: string }) {
  return request<SavedQuery>(`/servers/${encodeURIComponent(serverId)}/saved-queries`, { method: "POST", data });
}

export function deleteSavedQuery(serverId: string, id: string) {
  return request<void>(
    `/servers/${encodeURIComponent(serverId)}/saved-queries/${encodeURIComponent(id)}`, { method: "DELETE" },
  );
}

export function runReadOnlyQuery(
  serverId: string,
  databaseId: string,
  input: { queryId: string; sql: string; mode?: QuerySessionMode; explain?: boolean },
  signal?: AbortSignal,
) {
  return request<RunQueryResponse>(
    `/servers/${encodeURIComponent(serverId)}/databases/${encodeURIComponent(databaseId)}/queries`,
    {
      method: "POST",
      data: input,
      signal,
    },
  );
}

export function cancelRunningQuery(serverId: string, databaseId: string, queryId: string) {
  return request<{ cancelled: boolean }>(
    `/servers/${encodeURIComponent(serverId)}/databases/${encodeURIComponent(databaseId)}/queries/${encodeURIComponent(queryId)}/cancel`,
    {
      method: "POST",
      data: {},
    },
  );
}

export interface QueryHistoryPage {
  items: QueryHistoryItem[];
  hasMore: boolean;
  nextCursor?: string;
}

export async function listServerQueryHistoryPage(
  serverId: string,
  options?: { databaseId?: string; cursor?: string; limit?: number },
  signal?: AbortSignal,
): Promise<QueryHistoryPage> {
  const params = new URLSearchParams();
  if (options?.databaseId) params.set("databaseId", options.databaseId);
  if (options?.cursor) params.set("cursor", options.cursor);
  if (options?.limit) params.set("limit", String(options.limit));
  const qs = params.toString();
  const path = `/servers/${encodeURIComponent(serverId)}/query-history${qs ? `?${qs}` : ""}`;
  const res = await request<{ items: QueryHistoryItem[]; hasMore?: boolean; nextCursor?: string }>(path, { signal });
  return {
    items: res.items ?? [],
    hasMore: Boolean(res.hasMore),
    nextCursor: res.nextCursor,
  };
}

export async function listServerQueryHistory(
  serverId: string,
  options?: { databaseId?: string; limit?: number },
  signal?: AbortSignal,
) {
  const page = await listServerQueryHistoryPage(serverId, options, signal);
  return page.items;
}
