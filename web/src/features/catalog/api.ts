import { request } from "@/shared/api/client";

export interface CatalogDatabase {
  id: string;
  oid: number;
  name: string;
  owner: string;
  encoding: string;
  sizeLabel: string;
  isTemplate?: boolean;
  connectable: boolean;
  restrictedReason?: string;
}

export interface DatabaseListResponse {
  databases: CatalogDatabase[];
  roleNames: string[];
}

export interface CatalogSchema {
  oid: number;
  name: string;
  owner: string;
  isSystem?: boolean;
}

export interface CatalogRelationSummary {
  databaseId: string;
  oid: number;
  schema: string;
  name: string;
  kind: "table" | "view";
  owner: string;
  estimatedRows: number;
  sizeLabel: string;
  columnCount: number;
  columnNames?: string[];
}

export interface CatalogColumn {
  ordinal: number;
  name: string;
  type: string;
  nullable: boolean;
  defaultValue?: string;
  comment?: string;
  isPrimaryKey?: boolean;
}

export interface CatalogConstraint {
  name: string;
  kind: "PRIMARY KEY" | "UNIQUE" | "FOREIGN KEY" | "CHECK";
  definition: string;
  referencedRelationOid?: number;
  referencedLabel?: string;
}

export interface CatalogIndex {
  name: string;
  unique: boolean;
  method: string;
  definition: string;
}

export interface CatalogRelationDetail {
  databaseId: string;
  oid: number;
  schema: string;
  name: string;
  kind: "table" | "view";
  owner: string;
  estimatedRows: number;
  sizeLabel: string;
  viewDefinition?: string;
  columns: CatalogColumn[];
  constraints: CatalogConstraint[];
  indexes: CatalogIndex[];
}

export type PreviewFilterOperator =
  | "contains"
  | "eq"
  | "neq"
  | "gt"
  | "gte"
  | "lt"
  | "lte"
  | "is_null"
  | "not_null";

export interface PreviewFilterInput {
  filterColumn?: string;
  filterOperator?: PreviewFilterOperator;
  filterValue?: string;
  sortColumn?: string;
  sortDirection?: "ASC" | "DESC";
  limit?: number;
  offset?: number;
}

export interface RelationPreviewResponse {
  columns: CatalogColumn[];
  rows: Record<string, unknown>[];
  hasMore: boolean;
  hasStableKey: boolean;
  generatedSql: string;
  executedRole: string;
  durationMs: number;
}

export function listServerDatabases(serverId: string, signal?: AbortSignal) {
  return request<DatabaseListResponse>(`/servers/${encodeURIComponent(serverId)}/databases`, { signal });
}

export function createServerDatabase(serverId: string, input: { name: string; owner?: string }) {
  return request<CatalogDatabase>(`/servers/${encodeURIComponent(serverId)}/databases`, {
    method: "POST",
    data: input,
  });
}

export async function listDatabaseSchemas(serverId: string, databaseId: string, signal?: AbortSignal) {
  const res = await request<{ schemas: CatalogSchema[] }>(
    `/servers/${encodeURIComponent(serverId)}/databases/${encodeURIComponent(databaseId)}/schemas`,
    { signal },
  );
  return res.schemas ?? [];
}

export function createDatabaseSchema(
  serverId: string,
  databaseId: string,
  input: { name: string; owner?: string },
) {
  return request<CatalogSchema>(
    `/servers/${encodeURIComponent(serverId)}/databases/${encodeURIComponent(databaseId)}/schemas`,
    {
      method: "POST",
      data: input,
    },
  );
}

export async function listDatabaseRelations(
  serverId: string, databaseId: string, signal?: AbortSignal, includeColumns = false,
) {
  const res = await request<{ relations: CatalogRelationSummary[] }>(
    `/servers/${encodeURIComponent(serverId)}/databases/${encodeURIComponent(databaseId)}/relations${includeColumns ? "?columns=true" : ""}`,
    { signal },
  );
  return res.relations ?? [];
}

export function getRelationDetail(
  serverId: string,
  databaseId: string,
  relationOid: string | number,
  signal?: AbortSignal,
) {
  return request<CatalogRelationDetail>(
    `/servers/${encodeURIComponent(serverId)}/databases/${encodeURIComponent(databaseId)}/relations/${encodeURIComponent(String(relationOid))}`,
    { signal },
  );
}

export function previewRelationRows(
  serverId: string,
  databaseId: string,
  relationOid: string | number,
  input: PreviewFilterInput,
  signal?: AbortSignal,
) {
  return request<RelationPreviewResponse>(
    `/servers/${encodeURIComponent(serverId)}/databases/${encodeURIComponent(databaseId)}/relations/${encodeURIComponent(String(relationOid))}/preview`,
    {
      method: "POST",
      data: input,
      signal,
    },
  );
}

export function quoteIdent(ident: string) {
  return /^[a-z_][a-z0-9_]*$/.test(ident) ? ident : `"${ident.replace(/"/g, '""')}"`;
}
