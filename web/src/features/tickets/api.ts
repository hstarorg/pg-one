import { request } from "@/shared/api/client";
import type { ServerAuditEvent } from "../servers/api";

export type TicketStatus =
  | "draft"
  | "queued"
  | "running"
  | "succeeded"
  | "failed"
  | "cancelled"
  | "needs_reconciliation";

export type TicketExecutionTiming = "immediate" | "scheduled" | "manual";
export type TicketTransactionMode = "single_tx" | "autocommit";

export interface TicketConfig {
  defaultSchema?: string;
  timing: TicketExecutionTiming;
  scheduledAt?: string;
  transactionMode: TicketTransactionMode;
  statementTimeoutSec: number;
  lockTimeoutSec: number;
  skipSqlReviewWarnings?: boolean;
}

export interface SqlReviewFinding {
  ruleId: string;
  level: "error" | "warning" | "info";
  title: string;
  detail: string;
  statementIndex?: number;
}

export interface TicketBatchAnalysis {
  statements: string[];
  findings: SqlReviewFinding[];
  hasErrors: boolean;
  hasWarnings: boolean;
  requiresConfirm: boolean;
}

export interface TicketStatementResult {
  index: number;
  tag: string;
  affectedRows?: number;
  uncommitted?: boolean;
  errorCode?: string;
  errorMessage?: string;
}

export interface TicketTargetSnapshot {
  serverId: string;
  serverName: string;
  targetRevision: number;
  systemIdentifier?: string;
  databaseId: string;
  databaseOid: number;
  databaseName: string;
  defaultSchema?: string;
  adminRole?: string;
  executionRole: string;
}

export type TicketSource = "manual" | "ui_catalog" | "ui_role";

export interface TicketItem {
  id: string;
  number: number;
  serverId: string;
  databaseId: string;
  databaseName: string;
  kind: "DDL" | "DML";
  source: TicketSource;
  actionTag?: string;
  status: TicketStatus;
  title: string;
  reason: string;
  sqlText: string;
  rollbackSql?: string;
  parentTicketNumber?: number;
  config: TicketConfig;
  reviewFindings: SqlReviewFinding[];
  revision: number;
  submittedAt?: string;
  jobId?: string;
  targetSnapshot?: TicketTargetSnapshot;
  executionRole: string;
  createdBy: string;
  createdAt: string;
  updatedAt: string;
  durationMs?: number;
  errorCode?: string;
  errorMessage?: string;
  failedStage?: string;
  statements?: TicketStatementResult[];
  reconciledBy?: string;
  reconciledAt?: string;
  reconciliationNote?: string;
  timeline?: ServerAuditEvent[];
}

export interface JobItem {
  id: string;
  serverId: string;
  databaseId?: string;
  kind: string;
  status: TicketStatus;
  availableAt: string;
  claimedAt?: string;
  cancelRequestedAt?: string;
  finishedAt?: string;
  durationMs?: number;
  errorCode?: string;
  errorMessage?: string;
  failedStage?: string;
  confirmedRollback?: boolean;
  statements?: TicketStatementResult[];
  reconciledBy?: string;
  reconciledAt?: string;
  reconciliationNote?: string;
  createdAt: string;
}

export interface CreateTicketPayload {
  databaseId: string;
  executionRole?: string;
  kind: "DDL" | "DML";
  title: string;
  reason: string;
  sqlText: string;
  rollbackSql?: string;
  parentTicketNumber?: number;
  config: TicketConfig;
  asDraft?: boolean;
  confirmWarnings?: boolean;
}

export interface UpdateDraftTicketPayload {
  databaseId: string;
  executionRole?: string;
  kind: "DDL" | "DML";
  title: string;
  reason: string;
  sqlText: string;
  rollbackSql?: string;
  config: TicketConfig;
  revision: number;
}

export interface TicketPageResponse {
  tickets: TicketItem[];
  totalCount: number;
  hasMore: boolean;
  nextCursor?: string;
}

export async function listServerTicketsPage(
  serverId: string,
  params?: {
    databaseId?: string;
    kind?: string;
    source?: string;
    status?: string;
    q?: string;
    cursor?: string;
    limit?: number;
  },
  signal?: AbortSignal,
): Promise<TicketPageResponse> {
  const qs = new URLSearchParams();
  if (params?.databaseId && params.databaseId !== "all") qs.set("databaseId", params.databaseId);
  if (params?.kind && params.kind !== "all") qs.set("kind", params.kind);
  if (params?.source && params.source !== "all") qs.set("source", params.source);
  if (params?.status && params.status !== "all") qs.set("status", params.status);
  if (params?.q?.trim()) qs.set("q", params.q.trim());
  if (params?.cursor) qs.set("cursor", params.cursor);
  if (params?.limit) qs.set("limit", String(params.limit));
  const suffix = qs.toString() ? `?${qs.toString()}` : "";

  return request<TicketPageResponse>(
    `/servers/${encodeURIComponent(serverId)}/tickets${suffix}`,
    { signal },
  );
}

export async function listServerTickets(
  serverId: string,
  params?: { databaseId?: string; kind?: string; status?: string; q?: string; limit?: number },
  signal?: AbortSignal,
) {
  const res = await listServerTicketsPage(serverId, params, signal);
  return res.tickets;
}

export async function getServerTicket(serverId: string, ticketId: string, signal?: AbortSignal) {
  return request<TicketItem>(
    `/servers/${encodeURIComponent(serverId)}/tickets/${encodeURIComponent(ticketId)}`,
    { signal },
  );
}

export async function reviewTicketSql(
  serverId: string,
  payload: { databaseId?: string; kind: "DDL" | "DML"; transactionMode: TicketTransactionMode; sqlText: string },
  signal?: AbortSignal,
) {
  return request<TicketBatchAnalysis>(
    `/servers/${encodeURIComponent(serverId)}/ticket-reviews`,
    { method: "POST", data: payload, signal },
  );
}

export async function createServerTicket(
  serverId: string,
  payload: CreateTicketPayload,
  idempotencyKey?: string,
) {
  return request<TicketItem>(
    `/servers/${encodeURIComponent(serverId)}/tickets`,
    {
      method: "POST",
      data: payload,
      headers: idempotencyKey ? { "Idempotency-Key": idempotencyKey } : undefined,
    },
  );
}

export async function updateServerTicketDraft(
  serverId: string,
  ticketId: string,
  payload: UpdateDraftTicketPayload,
) {
  return request<TicketItem>(
    `/servers/${encodeURIComponent(serverId)}/tickets/${encodeURIComponent(ticketId)}`,
    { method: "PATCH", data: payload },
  );
}

export async function executeServerTicket(
  serverId: string,
  ticketId: string,
  payload?: { revision?: number; confirmWarnings?: boolean; config?: TicketConfig },
  idempotencyKey?: string,
) {
  return request<TicketItem>(
    `/servers/${encodeURIComponent(serverId)}/tickets/${encodeURIComponent(ticketId)}/execute`,
    {
      method: "POST",
      data: payload ?? {},
      headers: idempotencyKey ? { "Idempotency-Key": idempotencyKey } : undefined,
    },
  );
}

export async function cancelServerJob(serverId: string, jobId: string) {
  return request<JobItem>(
    `/servers/${encodeURIComponent(serverId)}/jobs/${encodeURIComponent(jobId)}/cancel`,
    { method: "POST", data: {} },
  );
}

export async function reconcileServerJob(
  serverId: string,
  jobId: string,
  payload: { outcome: "succeeded" | "failed"; note: string },
) {
  return request<JobItem>(
    `/servers/${encodeURIComponent(serverId)}/jobs/${encodeURIComponent(jobId)}/reconcile`,
    { method: "POST", data: payload },
  );
}
