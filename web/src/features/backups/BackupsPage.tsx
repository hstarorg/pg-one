import { useEffect, useMemo, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { Textarea } from "@/shared/ui/textarea";
import type { ManagedServer } from "../servers/api";
import {
  cancelBackupJob,
  formatBytes,
  formatRepositoryLocation,
  getServerBackupOverview,
  issueBackupAgentToken,
  listServerBackupRunsPage,
  reconcileBackupJob,
  recordBackupRestoreDrill,
  saveBackupRepository,
  saveBackupSchedules,
  triggerManualBackupRun,
  verifyBackupRepository,
  type BackupRunItem,
  type BackupRunStatus,
  type BackupSetItem,
  type IssueAgentTokenResponse,
} from "./api";

const WEEK_DAY_LABELS = [
  { day: 0, short: "Sun" },
  { day: 1, short: "Mon" },
  { day: 2, short: "Tue" },
  { day: 3, short: "Wed" },
  { day: 4, short: "Thu" },
  { day: 5, short: "Fri" },
  { day: 6, short: "Sat" },
];

export function BackupsPage({ server }: { server: ManagedServer }) {
  const queryClient = useQueryClient();
  const queryKey = useMemo(() => ["backups", server.id, "overview"] as const, [server.id]);

  const overviewQuery = useQuery({
    queryKey,
    queryFn: ({ signal }) => getServerBackupOverview(server.id, signal),
    refetchInterval: (q) => {
      const data = q.state.data;
      if (!data) return false;
      const hasActiveRun = data.runs.some((r) => r.status === "queued" || r.status === "running");
      return hasActiveRun ? 1500 : 10_000;
    },
  });

  const overview = overviewQuery.data;
  const repo = overview?.repository;
  const agent = overview?.agent;
  const schedules = overview?.schedules ?? [];
  const sets = overview?.sets ?? [];
  const baseRuns = overview?.runs ?? [];

  const [olderRuns, setOlderRuns] = useState<{
    serverId: string;
    baseTopId: string;
    runs: BackupRunItem[];
    hasMore: boolean;
    nextCursor?: string;
  } | null>(null);
  const [loadingOlderRuns, setLoadingOlderRuns] = useState(false);

  const baseTopRunId = baseRuns[0]?.id ?? "";
  const validOlderRuns =
    olderRuns && olderRuns.serverId === server.id && olderRuns.baseTopId === baseTopRunId ? olderRuns : null;

  const runs = useMemo(() => {
    if (!validOlderRuns || validOlderRuns.runs.length === 0) return baseRuns;
    const seen = new Set(baseRuns.map((r) => r.id));
    return [...baseRuns, ...validOlderRuns.runs.filter((r) => !seen.has(r.id))];
  }, [baseRuns, validOlderRuns]);

  const runsHasMore = validOlderRuns ? validOlderRuns.hasMore : Boolean(overview?.runsHasMore);
  const runsNextCursor = validOlderRuns ? validOlderRuns.nextCursor : overview?.runsNextCursor;

  async function handleLoadOlderRuns() {
    if (!runsNextCursor || loadingOlderRuns) return;
    setLoadingOlderRuns(true);
    try {
      const nextPage = await listServerBackupRunsPage(server.id, {
        cursor: runsNextCursor,
        limit: 30,
      });
      setOlderRuns((prev) => {
        const existing =
          prev && prev.serverId === server.id && prev.baseTopId === baseTopRunId ? prev.runs : [];
        return {
          serverId: server.id,
          baseTopId: baseTopRunId,
          runs: [...existing, ...nextPage.runs],
          hasMore: nextPage.hasMore,
          nextCursor: nextPage.nextCursor,
        };
      });
    } finally {
      setLoadingOlderRuns(false);
    }
  }

  const [bannerError, setBannerError] = useState("");
  const [busyAction, setBusyAction] = useState<string>("");

  // Agent Onboarding & Token Dialog
  const [agentOpen, setAgentOpen] = useState(false);
  const [issuedToken, setIssuedToken] = useState<IssueAgentTokenResponse | null>(null);
  const [copiedKey, setCopiedKey] = useState("");

  // Repository Configuration Dialog
  const [repoOpen, setRepoOpen] = useState(false);
  const [stanza, setStanza] = useState("");
  const [repoKind, setRepoKind] = useState<"disk" | "s3">("disk");
  const [repoPath, setRepoPath] = useState("/var/lib/pgbackrest");
  const [s3Bucket, setS3Bucket] = useState("");
  const [s3Region, setS3Region] = useState("us-east-1");
  const [s3Endpoint, setS3Endpoint] = useState("");
  const [s3PathPrefix, setS3PathPrefix] = useState("/pgbackrest");
  const [s3AuthMode, setS3AuthMode] = useState<"env" | "role">("env");
  const [s3KeyEnv, setS3KeyEnv] = useState("AWS_ACCESS_KEY_ID");
  const [s3SecretEnv, setS3SecretEnv] = useState("AWS_SECRET_ACCESS_KEY");
  const [retentionFull, setRetentionFull] = useState("2");
  const [autoVerifyAfterSave, setAutoVerifyAfterSave] = useState(true);
  const [repoFormError, setRepoFormError] = useState("");

  // Schedule Dialog
  const [scheduleOpen, setScheduleOpen] = useState(false);
  const [timezone, setTimezone] = useState("UTC");
  const [fullEnabled, setFullEnabled] = useState(true);
  const [fullDays, setFullDays] = useState<number[]>([0]);
  const [fullTime, setFullTime] = useState("02:00");
  const [diffEnabled, setDiffEnabled] = useState(true);
  const [diffDays, setDiffDays] = useState<number[]>([1, 2, 3, 4, 5, 6]);
  const [diffTime, setDiffTime] = useState("02:00");
  const [scheduleError, setScheduleError] = useState("");

  // Restore Guide & Drill Dialog
  const [guideSet, setGuideSet] = useState<BackupSetItem | null>(null);
  const [drillOutcome, setDrillOutcome] = useState<"succeeded" | "failed">("succeeded");
  const [drillNotes, setDrillNotes] = useState("");
  const [drillError, setDrillError] = useState("");

  // Reconcile Uncertain Run Dialog
  const [reconcileRun, setReconcileRun] = useState<BackupRunItem | null>(null);
  const [reconcileOutcome, setReconcileOutcome] = useState<"succeeded" | "failed">("failed");
  const [reconcileNote, setReconcileNote] = useState("");
  const [reconcileError, setReconcileError] = useState("");

  useEffect(() => {
    setIssuedToken(null);
    setBannerError("");
  }, [server.id]);

  function openRepoDialog() {
    const defaultStanza =
      repo?.stanza ||
      server.name
        .toLowerCase()
        .replace(/[^a-z0-9]+/g, "-")
        .replace(/^-|-$/g, "") ||
      "pg-main";
    setStanza(defaultStanza);
    setRepoKind(repo?.kind ?? "disk");
    setRepoPath(repo?.config.repoPath || "/var/lib/pgbackrest");
    setS3Bucket(repo?.config.s3Bucket || "");
    setS3Region(repo?.config.s3Region || "us-east-1");
    setS3Endpoint(repo?.config.s3Endpoint || "");
    setS3PathPrefix(repo?.config.s3PathPrefix || `/pgbackrest/${defaultStanza}`);
    setS3AuthMode(repo?.config.s3AuthMode || "env");
    setS3KeyEnv(repo?.config.s3KeyEnv || "AWS_ACCESS_KEY_ID");
    setS3SecretEnv(repo?.config.s3SecretEnv || "AWS_SECRET_ACCESS_KEY");
    setRetentionFull(String(repo?.retentionFull ?? 2));
    setAutoVerifyAfterSave(Boolean(agent?.online));
    setRepoFormError("");
    setRepoOpen(true);
  }

  function openScheduleDialog() {
    const fullSched = schedules.find((s) => s.backupType === "full");
    const diffSched = schedules.find((s) => s.backupType === "diff");
    const browserTz = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
    setTimezone(fullSched?.timezone || diffSched?.timezone || browserTz);
    setFullEnabled(fullSched ? fullSched.enabled : true);
    setFullDays(fullSched && fullSched.weekDays.length > 0 ? fullSched.weekDays : [0]);
    setFullTime(fullSched?.localTime || "02:00");
    setDiffEnabled(diffSched ? diffSched.enabled : true);
    setDiffDays(diffSched && diffSched.weekDays.length > 0 ? diffSched.weekDays : [1, 2, 3, 4, 5, 6]);
    setDiffTime(diffSched?.localTime || "02:00");
    setScheduleError("");
    setScheduleOpen(true);
  }

  async function refreshOverview() {
    await queryClient.invalidateQueries({ queryKey });
    await queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] });
  }

  async function copyText(key: string, text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      setTimeout(() => setCopiedKey((prev) => (prev === key ? "" : prev)), 1800);
    } catch {
      // Clipboard API unavailable in non-secure contexts
    }
  }

  async function handleIssueAgentToken() {
    setBusyAction("token");
    setBannerError("");
    try {
      const res = await issueBackupAgentToken(server.id);
      setIssuedToken(res);
      await refreshOverview();
    } catch (cause) {
      setBannerError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  async function handleSaveRepo(event: FormEvent) {
    event.preventDefault();
    setBusyAction("save-repo");
    setRepoFormError("");
    try {
      await saveBackupRepository(server.id, {
        stanza: stanza.trim(),
        kind: repoKind,
        retentionFull: Math.max(1, Number(retentionFull) || 2),
        repoPath: repoKind === "disk" ? repoPath.trim() : undefined,
        s3Bucket: repoKind === "s3" ? s3Bucket.trim() : undefined,
        s3Region: repoKind === "s3" ? s3Region.trim() : undefined,
        s3Endpoint: repoKind === "s3" && s3Endpoint.trim() ? s3Endpoint.trim() : undefined,
        s3PathPrefix: repoKind === "s3" ? s3PathPrefix.trim() : undefined,
        s3AuthMode: repoKind === "s3" ? s3AuthMode : undefined,
        s3KeyEnv: repoKind === "s3" && s3AuthMode === "env" ? s3KeyEnv.trim() : undefined,
        s3SecretEnv: repoKind === "s3" && s3AuthMode === "env" ? s3SecretEnv.trim() : undefined,
      });
      if (autoVerifyAfterSave) {
        await verifyBackupRepository(server.id);
      }
      setRepoOpen(false);
      await refreshOverview();
    } catch (cause) {
      setRepoFormError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  async function handleVerifyRepo() {
    setBusyAction("verify");
    setBannerError("");
    try {
      await verifyBackupRepository(server.id);
      await refreshOverview();
    } catch (cause) {
      setBannerError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  async function handleTriggerRun(action: "backup" | "sync_info", backupType?: "full" | "diff") {
    const key = action === "sync_info" ? "sync" : `run-${backupType}`;
    setBusyAction(key);
    setBannerError("");
    try {
      const idemp = `${server.id}-${action}-${backupType ?? "info"}-${Date.now()}`;
      await triggerManualBackupRun(server.id, { action, backupType }, idemp);
      await refreshOverview();
    } catch (cause) {
      setBannerError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  async function handleSaveSchedules(event: FormEvent) {
    event.preventDefault();
    setBusyAction("save-schedules");
    setScheduleError("");
    try {
      await saveBackupSchedules(server.id, {
        timezone: timezone.trim(),
        schedules: [
          {
            backupType: "full",
            weekDays: fullDays,
            localTime: fullTime.trim(),
            enabled: fullEnabled,
          },
          {
            backupType: "diff",
            weekDays: diffDays,
            localTime: diffTime.trim(),
            enabled: diffEnabled,
          },
        ],
      });
      setScheduleOpen(false);
      await refreshOverview();
    } catch (cause) {
      setScheduleError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  async function handleCancelRun(run: BackupRunItem) {
    setBusyAction(`cancel-${run.id}`);
    setBannerError("");
    try {
      await cancelBackupJob(server.id, run.jobId);
      await refreshOverview();
    } catch (cause) {
      setBannerError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  async function handleSaveDrill(event: FormEvent) {
    event.preventDefault();
    if (!guideSet || !drillNotes.trim()) return;
    setBusyAction("save-drill");
    setDrillError("");
    try {
      await recordBackupRestoreDrill(server.id, guideSet.id, {
        outcome: drillOutcome,
        notes: drillNotes.trim(),
      });
      setGuideSet(null);
      setDrillNotes("");
      await refreshOverview();
    } catch (cause) {
      setDrillError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  async function handleRunDrill() {
    if (!guideSet) return;
    setBusyAction("run-drill");
    setDrillError("");
    try {
      await triggerManualBackupRun(server.id, { action: "restore_drill", backupSetId: guideSet.id });
      setGuideSet(null);
      await refreshOverview();
    } catch (cause) {
      setDrillError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  async function handleReconcileSubmit(event: FormEvent) {
    event.preventDefault();
    if (!reconcileRun || !reconcileNote.trim()) return;
    setBusyAction("reconcile");
    setReconcileError("");
    try {
      await reconcileBackupJob(server.id, reconcileRun.jobId, {
        outcome: reconcileOutcome,
        note: reconcileNote.trim(),
      });
      setReconcileRun(null);
      setReconcileNote("");
      await refreshOverview();
    } catch (cause) {
      setReconcileError(errorMessage(cause));
    } finally {
      setBusyAction("");
    }
  }

  function toggleWeekDay(current: number[], day: number, setter: (days: number[]) => void) {
    if (current.includes(day)) {
      if (current.length > 1) setter(current.filter((d) => d !== day));
    } else {
      setter([...current, day].sort((a, b) => a - b));
    }
  }

  const availableSets = sets.filter((s) => s.availability === "available");
  const verifiedSet = sets.find((s) => s.latestDrill?.outcome === "succeeded");
  const activeSchedules = schedules.filter((s) => s.enabled);
  const nextScheduledRun = activeSchedules
    .map((s) => (s.nextRunAt ? { type: s.backupType, at: new Date(s.nextRunAt) } : null))
    .filter((x): x is { type: "full" | "diff"; at: Date } => x !== null)
    .sort((a, b) => a.at.getTime() - b.at.getTime())[0];

  const hasActiveRun = runs.some((r) => r.status === "queued" || r.status === "running");
  const canRunFull = Boolean(repo && repo.status === "active" && !overview?.awaitingReconcile && !hasActiveRun);
  const canRunDiff = Boolean(canRunFull && overview?.hasFullBackup);

  return (
    <section className="w-full min-w-0" aria-labelledby="backups-heading">
      {/* Header */}
      <div className="mb-5 flex flex-wrap items-start justify-between gap-4">
        <div>
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 id="backups-heading" className="text-2xl font-bold tracking-tight">
              pgBackRest Physical Backups
            </h1>
            {agent?.online ? (
              <Badge variant="ok">Agent online</Badge>
            ) : agent?.configured ? (
              <Badge variant="warn">Agent offline</Badge>
            ) : (
              <Badge variant="neutral">Agent not bound</Badge>
            )}
            {repo?.isCachedView && <Badge variant="neutral">Cached repository view</Badge>}
          </div>
          <p className="mt-1 text-sm text-muted-foreground">
            Outbound <span className="font-mono">pg-one agent</span> pull execution on{" "}
            <span className="font-semibold text-foreground">{server.name}</span> · direct local disk or S3 streaming
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" variant="outline" onClick={() => setAgentOpen(true)}>
            {agent?.configured ? "Agent setup & token" : "Connect backup agent"}
          </Button>
          <Button type="button" variant="outline" onClick={openRepoDialog}>
            {repo ? "Edit repository" : "Configure repository"}
          </Button>
          {repo && (
            <Button
              type="button"
              variant="outline"
              disabled={repo.status !== "active"}
              onClick={openScheduleDialog}
            >
              Schedule
            </Button>
          )}
          {repo && (
            <Button
              type="button"
              variant="outline"
              disabled={busyAction === "verify" || hasActiveRun}
              onClick={() => void handleVerifyRepo()}
            >
              {busyAction === "verify" ? "Queueing…" : repo.status === "active" ? "Re-verify" : "Verify & init stanza"}
            </Button>
          )}
          <Button
            type="button"
            variant="outline"
            disabled={!canRunDiff || busyAction === "run-diff"}
            title={
              !overview?.hasFullBackup
                ? "Run at least one Full backup before triggering a Differential backup"
                : undefined
            }
            onClick={() => void handleTriggerRun("backup", "diff")}
          >
            {busyAction === "run-diff" ? "Queueing…" : "Run Differential"}
          </Button>
          <Button
            type="button"
            disabled={!canRunFull || busyAction === "run-full"}
            onClick={() => void handleTriggerRun("backup", "full")}
          >
            {busyAction === "run-full" ? "Queueing…" : "Run Full backup"}
          </Button>
        </div>
      </div>

      {bannerError && (
        <div
          className="mb-5 rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-4 py-3 text-xs text-[#812231]"
          role="alert"
        >
          {bannerError}
        </div>
      )}

      {overview?.awaitingReconcile && (
        <div
          className="mb-5 flex flex-wrap items-center justify-between gap-3 rounded-r-md border-l-[3px] border-[#b45309] bg-[#fffbeb] px-4 py-3 text-xs text-[#78350f]"
          role="alert"
        >
          <div>
            <p className="font-semibold">Automatic &amp; new backups paused: previous run outcome awaits reconciliation</p>
            <p className="mt-0.5">
              The agent lease expired during an active backup. Once the agent is online, sync repository info to
              automatically confirm whether a backup set was written, or reconcile the run manually below.
            </p>
          </div>
          {repo && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={busyAction === "sync" || !agent?.online || hasActiveRun}
              title={!agent?.online ? "Bring pg-one agent online before syncing repository info" : undefined}
              onClick={() => void handleTriggerRun("sync_info")}
            >
              {busyAction === "sync" ? "Syncing…" : "Sync repository info"}
            </Button>
          )}
        </div>
      )}

      {repo && repo.status === "active" && !overview?.hasFullBackup && (
        <div className="mb-5 rounded-md border border-border bg-[#fbfbf9] px-4 py-3 text-xs text-muted-foreground">
          <span className="font-semibold text-foreground">First backup guidance:</span> Stanza{" "}
          <span className="font-mono">{repo.stanza}</span> is verified and ready. Run an initial{" "}
          <span className="font-semibold text-foreground">Full backup</span> to establish the base chain before running
          Differential backups.
        </div>
      )}

      {/* 4 Readiness Posture Cards: Agent / Repository & WAL / Schedule / Restore Verification */}
      <div className="mb-6 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">Database host agent</span>
            {agent?.online ? (
              <Badge variant="ok">Online</Badge>
            ) : agent?.configured ? (
              <Badge variant="warn">Offline</Badge>
            ) : (
              <Badge variant="neutral">Unbound</Badge>
            )}
          </div>
          {agent?.configured ? (
            <>
              <p className="mt-2 font-mono text-xs font-semibold wrap-anywhere">
                {agent.hostname || `Token ${agent.tokenPrefix}`}
              </p>
              <p className="mt-1 text-xs text-muted-foreground">
                {agent.pgbackrestVersion ? `pgBackRest ${agent.pgbackrestVersion} · ` : ""}
                {agent.lastSeenAt
                  ? `Seen ${new Date(agent.lastSeenAt).toLocaleTimeString()}`
                  : "Waiting for first outbound claim"}
              </p>
              {agent.identityMatch === false && (
                <p className="mt-1 text-[11px] font-semibold text-destructive">
                  Warning: PG system_identifier mismatch!
                </p>
              )}
            </>
          ) : (
            <p className="mt-2 text-xs text-muted-foreground">
              Issue a pull token and run <span className="font-mono">./pg-one agent</span> on the PostgreSQL host.
            </p>
          )}
        </div>

        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">Repository &amp; WAL archive</span>
            {!repo ? (
              <Badge variant="neutral">Not configured</Badge>
            ) : repo.status === "active" && repo.walArchiveOk ? (
              <Badge variant="ok">Repository readable</Badge>
            ) : repo.status === "verifying" ? (
              <Badge variant="default">Verifying</Badge>
            ) : repo.status === "check_failed" ? (
              <Badge variant="error">Check failed</Badge>
            ) : (
              <Badge variant="warn">Pending verify</Badge>
            )}
          </div>
          {repo ? (
            <>
              <p className="mt-2 font-mono text-xs font-semibold wrap-anywhere">
                {repo.kind.toUpperCase()} · {formatRepositoryLocation(repo)}
              </p>
              <p className="mt-1 text-xs text-muted-foreground">
                stanza=<span className="font-mono">{repo.stanza}</span> · retention {repo.retentionFull} full
                {repo.lastInfoAt ? ` · info ${new Date(repo.lastInfoAt).toLocaleTimeString()}` : ""}
              </p>
              {repo.lastError && (
                <p className="mt-1 font-mono text-[11px] text-destructive wrap-anywhere">{repo.lastError}</p>
              )}
            </>
          ) : (
            <p className="mt-2 text-xs text-muted-foreground">
              Configure a local mounted Disk directory or S3 bucket for physical backups.
            </p>
          )}
        </div>

        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">Automatic schedule</span>
            <Badge variant={activeSchedules.length > 0 ? "ok" : "neutral"}>
              {activeSchedules.length > 0 ? "Active" : "Paused"}
            </Badge>
          </div>
          {nextScheduledRun ? (
            <>
              <p className="mt-2 font-mono text-xs font-semibold">
                Next {nextScheduledRun.type.toUpperCase()}: {nextScheduledRun.at.toLocaleString()}
              </p>
              <p className="mt-1 text-xs text-muted-foreground">
                Timezone {activeSchedules[0]?.timezone} · serial per server
              </p>
            </>
          ) : (
            <p className="mt-2 text-xs text-muted-foreground">
              {repo?.status === "active"
                ? "Configure weekly Full and daily Differential schedules with IANA timezone."
                : "Verify the repository first to enable automatic scheduling."}
            </p>
          )}
        </div>

        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">Isolated restore drill</span>
            <Badge variant={verifiedSet ? "ok" : "warn"}>
              {verifiedSet ? "Restore verified" : "Unverified"}
            </Badge>
          </div>
          <p className="mt-2 text-xs text-foreground">
            {verifiedSet && verifiedSet.latestDrill
              ? `Set ${verifiedSet.label} verified on ${new Date(verifiedSet.latestDrill.verifiedAt).toLocaleDateString()}`
              : "Backup generated ≠ recovery proven. Record an isolated restore drill."}
          </p>
          {verifiedSet?.latestDrill && (
            <p className="mt-1 truncate text-xs text-muted-foreground">{verifiedSet.latestDrill.notes}</p>
          )}
        </div>
      </div>

      {/* Main Content Grid: Observed Backup Sets + Execution History */}
      <div className="grid gap-6 lg:grid-cols-[1.2fr_1fr]">
        {/* Observed Backup Sets */}
        <section className="rounded-lg border border-border bg-card" aria-labelledby="sets-heading">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-5 py-3.5">
            <div>
              <h2 id="sets-heading" className="font-semibold">
                Repository backup sets ({availableSets.length} available)
              </h2>
              <p className="text-xs text-muted-foreground">
                Synchronized from <span className="font-mono">pgbackrest info --output=json</span>
              </p>
            </div>
            {repo && (
              <Button
                type="button"
                size="sm"
                variant="ghost"
                disabled={busyAction === "sync" || hasActiveRun}
                onClick={() => void handleTriggerRun("sync_info")}
              >
                {busyAction === "sync" ? "Syncing…" : "Refresh info"}
              </Button>
            )}
          </div>

          {overviewQuery.isLoading ? (
            <p className="px-5 py-6 text-xs text-muted-foreground">Loading backup sets…</p>
          ) : sets.length === 0 ? (
            <div className="px-5 py-8 text-center text-xs text-muted-foreground">
              No backup sets observed in the repository yet. Connect the agent, verify the stanza, and run a Full
              backup.
            </div>
          ) : (
            <ul className="divide-y divide-border">
              {sets.map((set) => {
                const isRetiredRepo = repo && set.repositoryId !== repo.id;
                return (
                  <li key={set.id} className="px-5 py-4">
                    <div className="flex flex-wrap items-start justify-between gap-3">
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-2">
                          <Badge
                            variant={
                              set.availability !== "available"
                                ? "neutral"
                                : set.backupType === "full"
                                  ? "ok"
                                  : "default"
                            }
                          >
                            {set.backupType.toUpperCase()}
                          </Badge>
                          <span className="font-mono text-sm font-semibold wrap-anywhere">{set.label}</span>
                          {set.availability !== "available" && (
                            <Badge variant="neutral">{set.availability}</Badge>
                          )}
                          {isRetiredRepo && <Badge variant="neutral">Previous repo</Badge>}
                          {set.latestDrill?.outcome === "succeeded" && (
                            <Badge variant="ok">Drill verified</Badge>
                          )}
                          {set.latestDrill?.outcome === "failed" && (
                            <Badge variant="error">Drill failed</Badge>
                          )}
                        </div>
                        <p className="mt-1.5 text-xs text-muted-foreground">
                          Repo delta <span className="font-mono">{formatBytes(set.repoSizeBytes)}</span> (DB{" "}
                          <span className="font-mono">{formatBytes(set.sizeBytes)}</span>) ·{" "}
                          {new Date(set.stoppedAt ?? set.startedAt).toLocaleString()}
                        </p>
                        {(set.archiveStart || set.archiveStop) && (
                          <p className="mt-0.5 font-mono text-[11px] text-muted-foreground">
                            WAL {set.archiveStart || "?"} → {set.archiveStop || "?"}
                          </p>
                        )}
                        {set.parentLabel && (
                          <p className="mt-0.5 text-[11px] text-muted-foreground">
                            Depends on base: <span className="font-mono">{set.parentLabel}</span>
                          </p>
                        )}
                        {set.latestDrill && (
                          <p className="mt-1 text-[11px] text-muted-foreground">
                            Last drill ({set.latestDrill.outcome} by {set.latestDrill.verifiedBy}):{" "}
                            {set.latestDrill.notes}
                          </p>
                        )}
                      </div>

                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        onClick={() => {
                          setGuideSet(set);
                          setDrillOutcome(set.latestDrill?.outcome ?? "succeeded");
                          setDrillNotes(set.latestDrill?.notes ?? "");
                          setDrillError("");
                        }}
                      >
                        Restore guide &amp; drill
                      </Button>
                    </div>
                  </li>
                );
              })}
            </ul>
          )}

          {(overview?.retiredRepositories.length ?? 0) > 0 && (
            <div className="border-t border-border bg-[#fbfbf9] px-5 py-3 text-xs text-muted-foreground">
              <span className="font-semibold text-foreground">Historical repositories preserved:</span>{" "}
              {overview?.retiredRepositories
                .map((r) => `${r.kind.toUpperCase()} (${formatRepositoryLocation(r)})`)
                .join(", ")}
            </div>
          )}
        </section>

        {/* Execution History */}
        <section className="rounded-lg border border-border bg-card" aria-labelledby="runs-heading">
          <div className="border-b border-border px-5 py-3.5">
            <h2 id="runs-heading" className="font-semibold">
              Execution history ({runs.length}
              {runsHasMore ? "+" : ""})
            </h2>
            <p className="text-xs text-muted-foreground">
              Verification, manual backups, scheduled runs, and reconciliation state
            </p>
          </div>

          {runs.length === 0 ? (
            <p className="px-5 py-8 text-center text-xs text-muted-foreground">No backup tasks executed yet.</p>
          ) : (
            <ul className="divide-y divide-border text-xs">
              {runs.map((run) => (
                <li key={run.id} className="px-5 py-3.5">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge variant="mono">{formatRunTitle(run)}</Badge>
                      <span className="text-muted-foreground">via {run.source}</span>
                    </div>
                    <RunStatusBadge status={run.status} />
                  </div>

                  <p className="mt-1 font-mono text-[11px] text-muted-foreground">
                    {new Date(run.createdAt).toLocaleString()}
                    {run.durationMs !== undefined ? ` · ${(run.durationMs / 1000).toFixed(1)}s` : ""}
                    {run.backupSetLabel ? ` · set ${run.backupSetLabel}` : ""}
                  </p>

                  {run.requestedType && run.actualType && run.requestedType !== run.actualType && (
                    <p className="mt-1 text-[11px] text-muted-foreground">
                      Requested {run.requestedType.toUpperCase()} → promoted to {run.actualType.toUpperCase()} by
                      pgBackRest
                    </p>
                  )}

                  {run.skipReason && <p className="mt-1 text-[11px] text-muted-foreground">{run.skipReason}</p>}

                  {run.errorMessage && (
                    <p className="mt-1 font-mono text-[11px] text-destructive wrap-anywhere">{run.errorMessage}</p>
                  )}

                  {run.reconciliationNote && (
                    <p className="mt-1 text-[11px] text-muted-foreground">
                      Reconciled by <span className="font-mono">{run.reconciledBy}</span>: {run.reconciliationNote}
                    </p>
                  )}

                  {(run.status === "queued" || run.status === "running") && (
                    <div className="mt-2 flex justify-end">
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        disabled={busyAction === `cancel-${run.id}`}
                        onClick={() => void handleCancelRun(run)}
                      >
                        {busyAction === `cancel-${run.id}` ? "Cancelling…" : "Cancel"}
                      </Button>
                    </div>
                  )}

                  {run.status === "needs_reconciliation" && (
                    <div className="mt-2 flex justify-end gap-2">
                      <Button
                        type="button"
                        size="sm"
                        variant="outline"
                        onClick={() => {
                          setReconcileRun(run);
                          setReconcileOutcome("failed");
                          setReconcileNote("");
                          setReconcileError("");
                        }}
                      >
                        Reconcile manually
                      </Button>
                    </div>
                  )}
                </li>
              ))}
            </ul>
          )}
          {runs.length > 0 && runsHasMore && (
            <div className="border-t border-border px-5 py-3">
              <Button
                type="button"
                variant="outline"
                size="xs"
                className="w-full"
                disabled={loadingOlderRuns}
                onClick={() => void handleLoadOlderRuns()}
              >
                {loadingOlderRuns ? "Loading…" : "Load older runs"}
              </Button>
            </div>
          )}
        </section>
      </div>

      {/* 1. Agent Onboarding & Pull Token Dialog */}
      <Dialog open={agentOpen} onOpenChange={setAgentOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>Database host backup agent (Outbound Pull)</DialogTitle>
            <DialogDescription className="mt-1">
              Run the same <span className="font-mono">pg-one</span> binary with the <span className="font-mono">agent</span>{" "}
              subcommand on your PostgreSQL host. The agent initiates outbound HTTPS long-polling—no inbound firewall
              ports or mTLS certificates required on the database host.
            </DialogDescription>
          </div>

          <div className="grid gap-4 text-xs">
            <div className="rounded-md border border-border bg-[#fbfbf9] p-3.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <p className="font-semibold text-foreground">
                    {agent?.configured
                      ? `Bound token prefix: ${agent.tokenPrefix}`
                      : "No agent token issued for this server yet"}
                  </p>
                  <p className="mt-0.5 text-muted-foreground">
                    {agent?.online
                      ? `Connected from ${agent.hostname || "host"} · pgBackRest ${agent.pgbackrestVersion || "detected"} · PGDATA ${agent.pgDataPath || "—"}`
                      : "Plaintext tokens are shown only once on generation. Rotating immediately revokes the previous token."}
                  </p>
                </div>
                <Button
                  type="button"
                  size="sm"
                  disabled={busyAction === "token"}
                  onClick={() => void handleIssueAgentToken()}
                >
                  {busyAction === "token"
                    ? "Generating…"
                    : agent?.configured
                      ? "Rotate agent token"
                      : "Generate agent token"}
                </Button>
              </div>
            </div>

            {issuedToken && (
              <div className="grid gap-2 rounded-md border border-[#15803d]/40 bg-[#f0fdf4] p-3.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-semibold text-[#166534]">
                    One-time agent token (copy now — stored as SHA-256 hash only)
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => void copyText("cmd", issuedToken.startupCommand)}
                  >
                    {copiedKey === "cmd" ? "Copied!" : "Copy startup command"}
                  </Button>
                </div>
                <pre className="overflow-x-auto rounded border border-border bg-white p-2.5 font-mono text-[11px] leading-relaxed">
                  {issuedToken.startupCommand}
                </pre>
              </div>
            )}

            <div className="grid gap-1.5">
              <div className="flex items-center justify-between">
                <span className="font-semibold text-foreground">
                  PostgreSQL <span className="font-mono">postgresql.conf</span> WAL archive prerequisite
                </span>
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() =>
                    void copyText("wal", issuedToken?.archiveSnippet || overview?.archiveConfigSnippet || "")
                  }
                >
                  {copiedKey === "wal" ? "Copied!" : "Copy snippet"}
                </Button>
              </div>
              <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3 font-mono text-[11px] leading-relaxed">
                {issuedToken?.archiveSnippet || overview?.archiveConfigSnippet}
              </pre>
            </div>

            <div className="flex justify-end">
              <DialogClose render={<Button type="button" variant="outline" />}>Done</DialogClose>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      {/* 2. Repository Configuration Dialog (Disk & S3) */}
      <Dialog open={repoOpen} onOpenChange={setRepoOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>pgBackRest repository configuration</DialogTitle>
            <DialogDescription className="mt-1">
              Backup streams write directly from the PostgreSQL host to mounted disk or S3. Changing the physical
              repository target preserves historical backup metadata and requires stanza verification before scheduling.
            </DialogDescription>
          </div>

          <form onSubmit={(e) => void handleSaveRepo(e)} className="grid gap-3.5 text-sm">
            {repoFormError && (
              <div className="rounded-md border border-destructive/40 bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]">
                {repoFormError}
              </div>
            )}

            <div className="grid gap-3 sm:grid-cols-3">
              <div className="field">
                <Label htmlFor="repo-stanza">Stanza name</Label>
                <Input
                  id="repo-stanza"
                  value={stanza}
                  onChange={(e) => setStanza(e.target.value)}
                  className="font-mono"
                  required
                />
              </div>

              <div className="field">
                <Label htmlFor="repo-kind">Storage backend</Label>
                <Select value={repoKind} onValueChange={(v) => v && setRepoKind(v as "disk" | "s3")}>
                  <SelectTrigger id="repo-kind" className="w-full">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="disk">Mounted Disk (POSIX)</SelectItem>
                    <SelectItem value="s3">S3 Object Storage</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="field">
                <Label htmlFor="repo-ret">Retain full backups</Label>
                <Input
                  id="repo-ret"
                  type="number"
                  min={1}
                  max={99}
                  value={retentionFull}
                  onChange={(e) => setRetentionFull(e.target.value)}
                  className="font-mono"
                  required
                />
              </div>
            </div>

            {repoKind === "disk" ? (
              <div className="field">
                <Label htmlFor="repo-disk-path">Persistent directory path (on the database host)</Label>
                <Input
                  id="repo-disk-path"
                  value={repoPath}
                  onChange={(e) => setRepoPath(e.target.value)}
                  placeholder="/var/lib/pgbackrest"
                  className="font-mono"
                  required
                />
              </div>
            ) : (
              <div className="grid gap-3">
                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="field">
                    <Label htmlFor="repo-s3-bucket">S3 bucket</Label>
                    <Input
                      id="repo-s3-bucket"
                      value={s3Bucket}
                      onChange={(e) => setS3Bucket(e.target.value)}
                      placeholder="pgone-prod-backups"
                      className="font-mono"
                      required
                    />
                  </div>
                  <div className="field">
                    <Label htmlFor="repo-s3-region">Region</Label>
                    <Input
                      id="repo-s3-region"
                      value={s3Region}
                      onChange={(e) => setS3Region(e.target.value)}
                      placeholder="us-east-1"
                      className="font-mono"
                      required
                    />
                  </div>
                </div>

                <div className="grid gap-3 sm:grid-cols-2">
                  <div className="field">
                    <Label htmlFor="repo-s3-prefix">Repository path prefix</Label>
                    <Input
                      id="repo-s3-prefix"
                      value={s3PathPrefix}
                      onChange={(e) => setS3PathPrefix(e.target.value)}
                      placeholder="/pgbackrest/prod"
                      className="font-mono"
                      required
                    />
                  </div>
                  <div className="field">
                    <Label htmlFor="repo-s3-endpoint">Custom S3 endpoint (optional)</Label>
                    <Input
                      id="repo-s3-endpoint"
                      value={s3Endpoint}
                      onChange={(e) => setS3Endpoint(e.target.value)}
                      placeholder="s3.us-east-1.amazonaws.com"
                      className="font-mono"
                    />
                  </div>
                </div>

                <div className="grid gap-3 sm:grid-cols-3">
                  <div className="field">
                    <Label htmlFor="repo-s3-auth">Agent credential source</Label>
                    <Select value={s3AuthMode} onValueChange={(v) => v && setS3AuthMode(v as "env" | "role")}>
                      <SelectTrigger id="repo-s3-auth" className="w-full">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="env">Agent host env vars</SelectItem>
                        <SelectItem value="role">IAM instance / pod role</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                  {s3AuthMode === "env" && (
                    <>
                      <div className="field">
                        <Label htmlFor="repo-s3-key-env">Access key env var</Label>
                        <Input
                          id="repo-s3-key-env"
                          value={s3KeyEnv}
                          onChange={(e) => setS3KeyEnv(e.target.value)}
                          className="font-mono"
                          required
                        />
                      </div>
                      <div className="field">
                        <Label htmlFor="repo-s3-sec-env">Secret key env var</Label>
                        <Input
                          id="repo-s3-sec-env"
                          value={s3SecretEnv}
                          onChange={(e) => setS3SecretEnv(e.target.value)}
                          className="font-mono"
                          required
                        />
                      </div>
                    </>
                  )}
                </div>
              </div>
            )}

            <Label htmlFor="repo-auto-verify" className="flex cursor-pointer items-center gap-2 text-xs">
              <Checkbox
                id="repo-auto-verify"
                checked={autoVerifyAfterSave}
                onCheckedChange={(c) => setAutoVerifyAfterSave(Boolean(c))}
              />
              Immediately queue stanza initialization &amp; WAL archive verification on the agent
            </Label>

            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
              <Button type="submit" disabled={busyAction === "save-repo"}>
                {busyAction === "save-repo" ? "Saving…" : "Save repository"}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* 3. Automatic Schedule Dialog */}
      <Dialog open={scheduleOpen} onOpenChange={setScheduleOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>Automatic backup schedules</DialogTitle>
            <DialogDescription className="mt-1">
              Default template runs a weekly Full backup on Sunday and Differential backups Monday–Saturday. Same-slot
              conflicts give Full priority; active overlaps record as skipped without piling up.
            </DialogDescription>
          </div>

          <form onSubmit={(e) => void handleSaveSchedules(e)} className="grid gap-4 text-sm">
            {scheduleError && (
              <div className="rounded-md border border-destructive/40 bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]">
                {scheduleError}
              </div>
            )}

            <div className="flex flex-wrap items-end justify-between gap-3">
              <div className="field flex-1">
                <Label htmlFor="sched-tz">IANA timezone</Label>
                <Input
                  id="sched-tz"
                  value={timezone}
                  onChange={(e) => setTimezone(e.target.value)}
                  placeholder="UTC or Asia/Shanghai"
                  className="font-mono"
                  required
                />
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => {
                  setFullEnabled(true);
                  setFullDays([0]);
                  setFullTime("02:00");
                  setDiffEnabled(true);
                  setDiffDays([1, 2, 3, 4, 5, 6]);
                  setDiffTime("02:00");
                }}
              >
                Apply weekly Full + daily Diff template
              </Button>
            </div>

            {/* Full Schedule Row */}
            <div className="grid gap-2.5 rounded-md border border-border p-3.5">
              <div className="flex items-center justify-between gap-2">
                <Label htmlFor="sched-full-on" className="flex cursor-pointer items-center gap-2 font-semibold">
                  <Checkbox
                    id="sched-full-on"
                    checked={fullEnabled}
                    onCheckedChange={(c) => setFullEnabled(Boolean(c))}
                  />
                  Full backup schedule
                </Label>
                <Input
                  aria-label="Full backup local time"
                  value={fullTime}
                  onChange={(e) => setFullTime(e.target.value)}
                  placeholder="02:00"
                  className="w-24 font-mono text-xs"
                />
              </div>
              <div className="flex flex-wrap gap-1.5">
                {WEEK_DAY_LABELS.map((w) => (
                  <Button
                    key={`full-${w.day}`}
                    type="button"
                    size="sm"
                    variant={fullDays.includes(w.day) ? "default" : "outline"}
                    onClick={() => toggleWeekDay(fullDays, w.day, setFullDays)}
                  >
                    {w.short}
                  </Button>
                ))}
              </div>
            </div>

            {/* Differential Schedule Row */}
            <div className="grid gap-2.5 rounded-md border border-border p-3.5">
              <div className="flex items-center justify-between gap-2">
                <Label htmlFor="sched-diff-on" className="flex cursor-pointer items-center gap-2 font-semibold">
                  <Checkbox
                    id="sched-diff-on"
                    checked={diffEnabled}
                    onCheckedChange={(c) => setDiffEnabled(Boolean(c))}
                  />
                  Differential backup schedule
                </Label>
                <Input
                  aria-label="Differential backup local time"
                  value={diffTime}
                  onChange={(e) => setDiffTime(e.target.value)}
                  placeholder="02:00"
                  className="w-24 font-mono text-xs"
                />
              </div>
              <div className="flex flex-wrap gap-1.5">
                {WEEK_DAY_LABELS.map((w) => (
                  <Button
                    key={`diff-${w.day}`}
                    type="button"
                    size="sm"
                    variant={diffDays.includes(w.day) ? "default" : "outline"}
                    onClick={() => toggleWeekDay(diffDays, w.day, setDiffDays)}
                  >
                    {w.short}
                  </Button>
                ))}
              </div>
            </div>

            <div className="flex justify-end gap-2 pt-1">
              <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
              <Button type="submit" disabled={busyAction === "save-schedules"}>
                {busyAction === "save-schedules" ? "Saving…" : "Save schedules"}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* 4. Isolated Restore Guide & Drill Recording Dialog */}
      <Dialog open={guideSet !== null} onOpenChange={(open) => !open && setGuideSet(null)}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>Isolated restore guide · {guideSet?.label}</DialogTitle>
            <DialogDescription className="mt-1">
              Restore onto an isolated host matching the source PostgreSQL major version and record the result, or run
              an automated drill on an agent started with <code>--allow-restore-drills</code>.
            </DialogDescription>
          </div>

          {guideSet && (
            <div className="grid gap-3.5 text-xs">
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-[#fbfbf9] px-3 py-2">
                <span>
                  Stanza <span className="font-mono font-semibold">{guideSet.restoreGuide.stanza}</span> ·{" "}
                  <span className="font-mono">{guideSet.restoreGuide.repositorySummary}</span>
                </span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => void copyText("restore", guideSet.restoreGuide.commandSnippet)}
                >
                  {copiedKey === "restore" ? "Copied!" : "Copy commands"}
                </Button>
              </div>

              <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-[11px] leading-relaxed">
                {guideSet.restoreGuide.commandSnippet}
              </pre>

              {guideSet.availability === "available" && guideSet.repositoryId === repo?.id && (
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <p className="max-w-sm text-muted-foreground">
                    The agent restores to a temporary directory and verifies recovery over a private socket.
                  </p>
                  <Button type="button" variant="outline" onClick={() => void handleRunDrill()}
                    disabled={!agent?.online || overview?.awaitingReconcile || Boolean(busyAction)}>
                    {busyAction === "run-drill" ? "Queuing…" : "Run isolated restore drill"}
                  </Button>
                </div>
              )}

              <form onSubmit={(e) => void handleSaveDrill(e)} className="grid gap-3 border-t border-border pt-3">
                {drillError && (
                  <div className="rounded-md border border-destructive/40 bg-[#fcf0f1] px-3 py-2 text-[#812231]">
                    {drillError}
                  </div>
                )}
                <div className="grid gap-3 sm:grid-cols-[160px_1fr]">
                  <div className="field">
                    <Label htmlFor="drill-outcome">Drill outcome</Label>
                    <Select
                      value={drillOutcome}
                      onValueChange={(v) => v && setDrillOutcome(v as "succeeded" | "failed")}
                    >
                      <SelectTrigger id="drill-outcome" className="w-full">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="succeeded">Succeeded</SelectItem>
                        <SelectItem value="failed">Failed</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                  <div className="field">
                    <Label htmlFor="drill-notes">Verification notes</Label>
                    <Input
                      id="drill-notes"
                      value={drillNotes}
                      onChange={(e) => setDrillNotes(e.target.value)}
                      placeholder="e.g. Restored onto isolated host :55432 and verified orders count"
                      required
                    />
                  </div>
                </div>
                <div className="flex justify-end gap-2">
                  <DialogClose render={<Button type="button" variant="ghost" />}>Close</DialogClose>
                  <Button type="submit" disabled={busyAction === "save-drill"}>
                    {busyAction === "save-drill" ? "Recording…" : "Record restore drill"}
                  </Button>
                </div>
              </form>
            </div>
          )}
        </DialogContent>
      </Dialog>

      {/* 5. Reconcile Uncertain Run Dialog */}
      <Dialog open={reconcileRun !== null} onOpenChange={(open) => !open && setReconcileRun(null)}>
        <DialogContent>
          <div>
            <DialogTitle>Reconcile uncertain backup run</DialogTitle>
            <DialogDescription className="mt-1">
              Confirm whether the interrupted command produced a valid backup on the database host before resuming
              automated schedules.
            </DialogDescription>
          </div>

          <form onSubmit={(e) => void handleReconcileSubmit(e)} className="grid gap-3.5 text-sm">
            {reconcileError && (
              <div className="rounded-md border border-destructive/40 bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]">
                {reconcileError}
              </div>
            )}
            <div className="field">
              <Label htmlFor="recon-outcome">Observed outcome</Label>
              <Select
                value={reconcileOutcome}
                onValueChange={(v) => v && setReconcileOutcome(v as "succeeded" | "failed")}
              >
                <SelectTrigger id="recon-outcome" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="failed">Failed / Interrupted (no usable backup created)</SelectItem>
                  <SelectItem value="succeeded">Succeeded (confirmed in pgBackRest info)</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="field">
              <Label htmlFor="recon-note">Verification note</Label>
              <Textarea
                id="recon-note"
                value={reconcileNote}
                onChange={(e) => setReconcileNote(e.target.value)}
                placeholder="Describe what you verified via pgbackrest info on the database host…"
                required
              />
            </div>
            <div className="flex justify-end gap-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
              <Button type="submit" disabled={busyAction === "reconcile"}>
                {busyAction === "reconcile" ? "Saving…" : "Confirm reconciliation"}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>
    </section>
  );
}

function formatRunTitle(run: BackupRunItem): string {
  switch (run.action) {
    case "verify_and_init":
      return "VERIFY & STANZA INIT";
    case "sync_info":
      return "SYNC REPO INFO";
    case "restore_drill":
      return "RESTORE DRILL";
    case "backup":
      return `${(run.actualType || run.requestedType || "backup").toUpperCase()} BACKUP`;
  }
}

function RunStatusBadge({ status }: { status: BackupRunStatus }) {
  switch (status) {
    case "succeeded":
      return <Badge variant="ok">Succeeded</Badge>;
    case "failed":
      return <Badge variant="error">Failed</Badge>;
    case "running":
      return <Badge variant="default">Running</Badge>;
    case "queued":
      return <Badge variant="default">Queued</Badge>;
    case "cancelled":
      return <Badge variant="neutral">Cancelled</Badge>;
    case "skipped":
      return <Badge variant="neutral">Skipped</Badge>;
    case "needs_reconciliation":
      return <Badge variant="warn">Needs check</Badge>;
  }
}
