import { request } from "@/shared/api/client";

export interface BackupAgentStatus {
  configured: boolean;
  online: boolean;
  tokenPrefix?: string;
  hostname?: string;
  pgbackrestVersion?: string;
  pgDataPath?: string;
  systemIdentifier?: string;
  identityMatch?: boolean;
  lastSeenAt?: string;
  rotatedAt?: string;
}

export interface IssueAgentTokenResponse {
  token: string;
  agent: BackupAgentStatus;
  startupCommand: string;
  archiveSnippet: string;
}

export interface RepositoryConfig {
  stanza: string;
  repoNumber: number;
  kind: "disk" | "s3";
  retentionFull: number;
  repoPath?: string;
  s3Bucket?: string;
  s3Region?: string;
  s3Endpoint?: string;
  s3PathPrefix?: string;
  s3UriStyle?: "host" | "path";
  s3VerifyTls?: boolean;
  s3AuthMode?: "env" | "role";
  s3KeyEnv?: string;
  s3SecretEnv?: string;
}

export interface BackupRepository {
  id: string;
  serverId: string;
  stanza: string;
  repoNumber: number;
  kind: "disk" | "s3";
  config: RepositoryConfig;
  credentialRef?: string;
  retentionFull: number;
  walArchiveOk: boolean;
  status: "unconfigured" | "verifying" | "active" | "check_failed";
  verifiedAt?: string;
  lastInfoAt?: string;
  lastError?: string;
  isCachedView: boolean;
  updatedAt: string;
  retiredAt?: string;
}

export interface SaveRepositoryInput {
  stanza: string;
  kind: "disk" | "s3";
  retentionFull: number;
  repoPath?: string;
  s3Bucket?: string;
  s3Region?: string;
  s3Endpoint?: string;
  s3PathPrefix?: string;
  s3UriStyle?: "host" | "path";
  s3VerifyTls?: boolean;
  s3AuthMode?: "env" | "role";
  s3KeyEnv?: string;
  s3SecretEnv?: string;
}

export interface BackupScheduleItem {
  id: string;
  backupType: "full" | "diff";
  weekDays: number[];
  localTime: string;
  timezone: string;
  enabled: boolean;
  nextRunAt?: string;
  lastTriggeredFor?: string;
  updatedAt: string;
}

export interface SaveSchedulesInput {
  timezone: string;
  schedules: Array<{
    backupType: "full" | "diff";
    weekDays: number[];
    localTime: string;
    enabled: boolean;
  }>;
}

export interface RestoreDrill {
  id: string;
  backupSetId: string;
  verifiedBy: string;
  verifiedAt: string;
  outcome: "succeeded" | "failed";
  notes: string;
}

export interface RestoreGuide {
  backupLabel: string;
  stanza: string;
  repositorySummary: string;
  pgCompatibility: string;
  steps: string[];
  commandSnippet: string;
}

export interface BackupSetItem {
  id: string;
  repositoryId: string;
  label: string;
  backupType: "full" | "diff" | "incr";
  parentLabel?: string;
  startedAt: string;
  stoppedAt?: string;
  sizeBytes: number;
  repoSizeBytes: number;
  archiveStart?: string;
  archiveStop?: string;
  availability: "available" | "expired" | "missing";
  observedAt: string;
  latestDrill?: RestoreDrill;
  restoreGuide: RestoreGuide;
}

export type BackupRunStatus =
  | "queued"
  | "running"
  | "succeeded"
  | "failed"
  | "cancelled"
  | "skipped"
  | "needs_reconciliation";

export interface BackupRunItem {
  id: string;
  jobId: string;
  serverId: string;
  repositoryId: string;
  source: "manual" | "schedule" | "system";
  action: "verify_and_init" | "backup" | "sync_info" | "restore_drill";
  requestedType?: string;
  actualType?: string;
  backupSetId?: string;
  backupSetLabel?: string;
  status: BackupRunStatus;
  logExcerpt?: string;
  skipReason?: string;
  errorCode?: string;
  errorMessage?: string;
  scheduledFor?: string;
  claimedAt?: string;
  finishedAt?: string;
  durationMs?: number;
  reconciledBy?: string;
  reconciledAt?: string;
  reconciliationNote?: string;
  createdAt: string;
}

export interface BackupOverview {
  serverId: string;
  serverName: string;
  systemIdentifier?: string;
  pgVersion?: string;
  agent: BackupAgentStatus;
  repository?: BackupRepository;
  retiredRepositories: BackupRepository[];
  schedules: BackupScheduleItem[];
  sets: BackupSetItem[];
  runs: BackupRunItem[];
  runsHasMore?: boolean;
  runsNextCursor?: string;
  hasFullBackup: boolean;
  awaitingReconcile: boolean;
  archiveConfigSnippet: string;
}

export interface BackupRunPage {
  runs: BackupRunItem[];
  hasMore: boolean;
  nextCursor?: string;
}

export async function listServerBackupRunsPage(
  serverId: string,
  options?: { cursor?: string; limit?: number },
  signal?: AbortSignal,
): Promise<BackupRunPage> {
  const params = new URLSearchParams();
  if (options?.cursor) params.set("cursor", options.cursor);
  params.set("limit", String(options?.limit ?? 30));
  const res = await request<{ runs: BackupRunItem[]; hasMore?: boolean; nextCursor?: string }>(
    `/servers/${encodeURIComponent(serverId)}/backup/runs?${params.toString()}`,
    { signal },
  );
  return {
    runs: res.runs ?? [],
    hasMore: Boolean(res.hasMore),
    nextCursor: res.nextCursor,
  };
}

export function getServerBackupOverview(serverId: string, signal?: AbortSignal) {
  return request<BackupOverview>(`/servers/${encodeURIComponent(serverId)}/backup/overview`, { signal });
}

export function issueBackupAgentToken(serverId: string) {
  return request<IssueAgentTokenResponse>(`/servers/${encodeURIComponent(serverId)}/backup/agent-token`, {
    method: "POST",
  });
}

export function saveBackupRepository(serverId: string, input: SaveRepositoryInput) {
  return request<BackupRepository>(`/servers/${encodeURIComponent(serverId)}/backup/repository`, {
    method: "PUT",
    data: input,
  });
}

export function verifyBackupRepository(serverId: string, idempotencyKey?: string) {
  return request<BackupRunItem>(`/servers/${encodeURIComponent(serverId)}/backup/repository/verify`, {
    method: "POST",
    headers: idempotencyKey ? { "Idempotency-Key": idempotencyKey } : undefined,
  });
}

export function saveBackupSchedules(serverId: string, input: SaveSchedulesInput) {
  return request<{ schedules: BackupScheduleItem[] }>(
    `/servers/${encodeURIComponent(serverId)}/backup/schedules`,
    {
      method: "PUT",
      data: input,
    },
  );
}

export function triggerManualBackupRun(
  serverId: string,
  input: { action: "backup" | "sync_info" | "restore_drill"; backupType?: "full" | "diff"; backupSetId?: string },
  idempotencyKey?: string,
) {
  return request<BackupRunItem>(`/servers/${encodeURIComponent(serverId)}/backup/runs`, {
    method: "POST",
    data: input,
    headers: idempotencyKey ? { "Idempotency-Key": idempotencyKey } : undefined,
  });
}

export function recordBackupRestoreDrill(
  serverId: string,
  setId: string,
  input: { outcome: "succeeded" | "failed"; verifiedAt?: string; notes: string },
) {
  return request<RestoreDrill>(
    `/servers/${encodeURIComponent(serverId)}/backup/sets/${encodeURIComponent(setId)}/drills`,
    {
      method: "POST",
      data: input,
    },
  );
}

export function cancelBackupJob(serverId: string, jobId: string) {
  return request<{ id: string; status: string }>(
    `/servers/${encodeURIComponent(serverId)}/jobs/${encodeURIComponent(jobId)}/cancel`,
    { method: "POST" },
  );
}

export function reconcileBackupJob(
  serverId: string,
  jobId: string,
  input: { outcome: "succeeded" | "failed"; note: string },
) {
  return request<{ id: string; status: string }>(
    `/servers/${encodeURIComponent(serverId)}/jobs/${encodeURIComponent(jobId)}/reconcile`,
    { method: "POST", data: input },
  );
}

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let val = bytes;
  let idx = 0;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return `${val >= 10 || idx === 0 ? val.toFixed(1) : val.toFixed(2)} ${units[idx]}`;
}

export function formatRepositoryLocation(repo: BackupRepository): string {
  if (repo.kind === "s3") {
    return `s3://${repo.config.s3Bucket ?? ""}${repo.config.s3PathPrefix ?? ""}`;
  }
  return repo.config.repoPath ?? "—";
}
