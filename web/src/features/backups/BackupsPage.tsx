import { useEffect, useMemo, useState, type FormEvent } from "react";
import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { formatDate, formatDateTime, formatTime } from "@/i18n";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { copyToClipboard } from "@/shared/ui/clipboard";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { Textarea } from "@/shared/ui/textarea";
import { TicketStatusBadge } from "../servers/ServerHomePage";
import type { ManagedServer } from "../servers/api";
import { cancelServerJob, reconcileServerJob } from "../tickets/api";
import {
  formatBytes,
  formatRepositoryLocation,
  getServerBackupOverview,
  issueBackupAgentToken,
  listServerBackupRunsPage,
  recordBackupRestoreDrill,
  saveBackupRepository,
  saveBackupSchedules,
  triggerManualBackupRun,
  verifyBackupRepository,
  type BackupRunItem,
  type BackupSetItem,
  type IssueAgentTokenResponse,
} from "./api";

const WEEK_DAY_KEYS = [
  { day: 0, key: "common.weekDays.sun" as const },
  { day: 1, key: "common.weekDays.mon" as const },
  { day: 2, key: "common.weekDays.tue" as const },
  { day: 3, key: "common.weekDays.wed" as const },
  { day: 4, key: "common.weekDays.thu" as const },
  { day: 5, key: "common.weekDays.fri" as const },
  { day: 6, key: "common.weekDays.sat" as const },
];

export function BackupsPage({ server }: { server: ManagedServer }) {
  const { t, i18n } = useTranslation();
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

  const olderRunsQuery = useInfiniteQuery({
    queryKey: ["backups", server.id, "older-runs", baseRuns[0]?.id] as const,
    initialPageParam: overview?.runsNextCursor,
    queryFn: ({ pageParam, signal }) => listServerBackupRunsPage(server.id, { cursor: pageParam, limit: 30 }, signal),
    getNextPageParam: (last) => (last.hasMore ? last.nextCursor : undefined),
    enabled: false,
  });

  const runs = useMemo(() => {
    const extra = olderRunsQuery.data?.pages.flatMap((p) => p.runs) ?? [];
    if (extra.length === 0) return baseRuns;
    const seen = new Set(baseRuns.map((r) => r.id));
    return [...baseRuns, ...extra.filter((r) => !seen.has(r.id))];
  }, [baseRuns, olderRunsQuery.data]);

  const runsHasMore = olderRunsQuery.data ? Boolean(olderRunsQuery.hasNextPage) : Boolean(overview?.runsHasMore);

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
    if (await copyToClipboard(text)) {
      setCopiedKey(key);
      setTimeout(() => setCopiedKey((prev) => (prev === key ? "" : prev)), 1800);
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
      await cancelServerJob(server.id, run.jobId);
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
      await reconcileServerJob(server.id, reconcileRun.jobId, {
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
              {t("backups.title")}
            </h1>
            {agent?.online ? (
              <Badge variant="ok">{t("backups.agentOnline")}</Badge>
            ) : agent?.configured ? (
              <Badge variant="warn">{t("backups.agentOffline")}</Badge>
            ) : (
              <Badge variant="neutral">{t("backups.agentNotBound")}</Badge>
            )}
            {repo?.isCachedView && <Badge variant="neutral">{t("backups.cachedView")}</Badge>}
          </div>
          <p className="mt-1 text-sm text-muted-foreground">
            {t("backups.subtitlePrefix")}
            <span className="font-mono">pg-one agent</span>
            {t("backups.subtitleMid")}
            <span className="font-semibold text-foreground">{server.name}</span>
            {t("backups.subtitleSuffix")}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" variant="outline" onClick={() => setAgentOpen(true)}>
            {agent?.configured ? t("backups.agentSetupBtn") : t("backups.connectAgentBtn")}
          </Button>
          <Button type="button" variant="outline" onClick={openRepoDialog}>
            {repo ? t("backups.editRepoBtn") : t("backups.configureRepoBtn")}
          </Button>
          {repo && (
            <Button
              type="button"
              variant="outline"
              disabled={repo.status !== "active"}
              onClick={openScheduleDialog}
            >
              {t("backups.scheduleBtn")}
            </Button>
          )}
          {repo && (
            <Button
              type="button"
              variant="outline"
              disabled={busyAction === "verify" || hasActiveRun}
              onClick={() => void handleVerifyRepo()}
            >
              {busyAction === "verify"
                ? t("backups.queueing")
                : repo.status === "active"
                  ? t("backups.reverifyBtn")
                  : t("backups.verifyInitBtn")}
            </Button>
          )}
          <Button
            type="button"
            variant="outline"
            disabled={!canRunDiff || busyAction === "run-diff"}
            title={!overview?.hasFullBackup ? t("backups.diffNeedsFullTitle") : undefined}
            onClick={() => void handleTriggerRun("backup", "diff")}
          >
            {busyAction === "run-diff" ? t("backups.queueing") : t("backups.runDiffBtn")}
          </Button>
          <Button
            type="button"
            disabled={!canRunFull || busyAction === "run-full"}
            onClick={() => void handleTriggerRun("backup", "full")}
          >
            {busyAction === "run-full" ? t("backups.queueing") : t("backups.runFullBtn")}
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
            <p className="font-semibold">{t("backups.reconcileAlertTitle")}</p>
            <p className="mt-0.5">{t("backups.reconcileAlertDesc")}</p>
          </div>
          {repo && (
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={busyAction === "sync" || !agent?.online || hasActiveRun}
              title={!agent?.online ? t("backups.bringAgentOnlineTitle") : undefined}
              onClick={() => void handleTriggerRun("sync_info")}
            >
              {busyAction === "sync" ? t("backups.syncing") : t("backups.syncRepoInfo")}
            </Button>
          )}
        </div>
      )}

      {repo && repo.status === "active" && !overview?.hasFullBackup && (
        <div className="mb-5 rounded-md border border-border bg-[#fbfbf9] px-4 py-3 text-xs text-muted-foreground">
          <span className="font-semibold text-foreground">{t("backups.firstBackupTitle")}</span>
          {t("backups.firstBackup1")}
          <span className="font-mono">{repo.stanza}</span>
          {t("backups.firstBackup2")}
          <span className="font-semibold text-foreground">{t("backups.firstBackupStrong")}</span>
          {t("backups.firstBackup3")}
        </div>
      )}

      {/* 4 Readiness Posture Cards: Agent / Repository & WAL / Schedule / Restore Verification */}
      <div className="mb-6 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">{t("backups.cards.agentTitle")}</span>
            {agent?.online ? (
              <Badge variant="ok">{t("backups.cards.online")}</Badge>
            ) : agent?.configured ? (
              <Badge variant="warn">{t("backups.cards.offline")}</Badge>
            ) : (
              <Badge variant="neutral">{t("backups.cards.unbound")}</Badge>
            )}
          </div>
          {agent?.configured ? (
            <>
              <p className="mt-2 font-mono text-xs font-semibold wrap-anywhere">
                {agent.hostname || t("backups.cards.tokenPrefix", { prefix: agent.tokenPrefix ?? "" })}
              </p>
              <p className="mt-1 text-xs text-muted-foreground">
                {agent.pgbackrestVersion ? `pgBackRest ${agent.pgbackrestVersion} · ` : ""}
                {agent.lastSeenAt
                  ? t("backups.cards.seenAt", { time: formatTime(agent.lastSeenAt, i18n.language) })
                  : t("backups.cards.waitingClaim")}
              </p>
              {agent.identityMatch === false && (
                <p className="mt-1 text-[11px] font-semibold text-destructive">
                  {t("backups.cards.idMismatch")}
                </p>
              )}
            </>
          ) : (
            <p className="mt-2 text-xs text-muted-foreground">
              {t("backups.cards.unboundDesc1")}
              <span className="font-mono">./pg-one agent</span>
              {t("backups.cards.unboundDesc2")}
            </p>
          )}
        </div>

        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">{t("backups.cards.repoTitle")}</span>
            {!repo ? (
              <Badge variant="neutral">{t("backups.cards.notConfigured")}</Badge>
            ) : repo.status === "active" && repo.walArchiveOk ? (
              <Badge variant="ok">{t("backups.cards.repoReadable")}</Badge>
            ) : repo.status === "verifying" ? (
              <Badge variant="default">{t("backups.cards.verifying")}</Badge>
            ) : repo.status === "check_failed" ? (
              <Badge variant="error">{t("backups.cards.checkFailed")}</Badge>
            ) : (
              <Badge variant="warn">{t("backups.cards.pendingVerify")}</Badge>
            )}
          </div>
          {repo ? (
            <>
              <p className="mt-2 font-mono text-xs font-semibold wrap-anywhere">
                {repo.kind.toUpperCase()} · {formatRepositoryLocation(repo)}
              </p>
              <p className="mt-1 text-xs text-muted-foreground">
                stanza=<span className="font-mono">{repo.stanza}</span> ·{" "}
                {t("backups.cards.retentionFull", { count: repo.retentionFull })}
                {repo.lastInfoAt ? t("backups.cards.infoAt", { time: formatTime(repo.lastInfoAt, i18n.language) }) : ""}
              </p>
              {repo.lastError && (
                <p className="mt-1 font-mono text-[11px] text-destructive wrap-anywhere">{repo.lastError}</p>
              )}
            </>
          ) : (
            <p className="mt-2 text-xs text-muted-foreground">
              {t("backups.cards.repoUnconfiguredDesc")}
            </p>
          )}
        </div>

        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">{t("backups.cards.scheduleTitle")}</span>
            <Badge variant={activeSchedules.length > 0 ? "ok" : "neutral"}>
              {activeSchedules.length > 0 ? t("backups.cards.active") : t("backups.cards.paused")}
            </Badge>
          </div>
          {nextScheduledRun ? (
            <>
              <p className="mt-2 font-mono text-xs font-semibold">
                {t("backups.cards.nextRun", {
                  type: nextScheduledRun.type.toUpperCase(),
                  time: formatDateTime(nextScheduledRun.at, i18n.language),
                })}
              </p>
              <p className="mt-1 text-xs text-muted-foreground">
                {t("backups.cards.timezoneDetail", { tz: activeSchedules[0]?.timezone ?? "" })}
              </p>
            </>
          ) : (
            <p className="mt-2 text-xs text-muted-foreground">
              {repo?.status === "active"
                ? t("backups.cards.scheduleActiveRepoDesc")
                : t("backups.cards.scheduleInactiveRepoDesc")}
            </p>
          )}
        </div>

        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between gap-2">
            <span className="text-xs font-semibold text-muted-foreground">{t("backups.cards.drillTitle")}</span>
            <Badge variant={verifiedSet ? "ok" : "warn"}>
              {verifiedSet ? t("backups.cards.restoreVerified") : t("backups.cards.unverified")}
            </Badge>
          </div>
          <p className="mt-2 text-xs text-foreground">
            {verifiedSet && verifiedSet.latestDrill
              ? t("backups.cards.setVerifiedOn", {
                  label: verifiedSet.label,
                  date: formatDate(verifiedSet.latestDrill.verifiedAt, i18n.language),
                })
              : t("backups.cards.drillUnverifiedDesc")}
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
                {t("backups.sets.title", { count: availableSets.length })}
              </h2>
              <p className="text-xs text-muted-foreground">
                {t("backups.sets.subtitlePrefix")}
                <span className="font-mono">pgbackrest info --output=json</span>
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
                {busyAction === "sync" ? t("backups.syncing") : t("backups.sets.refreshInfo")}
              </Button>
            )}
          </div>

          {overviewQuery.isLoading ? (
            <p className="px-5 py-6 text-xs text-muted-foreground">{t("backups.sets.loading")}</p>
          ) : sets.length === 0 ? (
            <div className="px-5 py-8 text-center text-xs text-muted-foreground">
              {t("backups.sets.empty")}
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
                          {isRetiredRepo && <Badge variant="neutral">{t("backups.sets.previousRepo")}</Badge>}
                          {set.latestDrill?.outcome === "succeeded" && (
                            <Badge variant="ok">{t("backups.sets.drillVerified")}</Badge>
                          )}
                          {set.latestDrill?.outcome === "failed" && (
                            <Badge variant="error">{t("backups.sets.drillFailed")}</Badge>
                          )}
                        </div>
                        <p className="mt-1.5 text-xs text-muted-foreground">
                          {t("backups.sets.repoDelta")} <span className="font-mono">{formatBytes(set.repoSizeBytes)}</span> (
                          {t("backups.sets.dbSize")} <span className="font-mono">{formatBytes(set.sizeBytes)}</span>) ·{" "}
                          {formatDateTime(set.stoppedAt ?? set.startedAt, i18n.language)}
                        </p>
                        {(set.archiveStart || set.archiveStop) && (
                          <p className="mt-0.5 font-mono text-[11px] text-muted-foreground">
                            WAL {set.archiveStart || "?"} → {set.archiveStop || "?"}
                          </p>
                        )}
                        {set.parentLabel && (
                          <p className="mt-0.5 text-[11px] text-muted-foreground">
                            {t("backups.sets.dependsOnBase")} <span className="font-mono">{set.parentLabel}</span>
                          </p>
                        )}
                        {set.latestDrill && (
                          <p className="mt-1 text-[11px] text-muted-foreground">
                            {t("backups.sets.lastDrill", {
                              outcome: set.latestDrill.outcome,
                              actor: set.latestDrill.verifiedBy,
                              notes: set.latestDrill.notes,
                            })}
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
                        {t("backups.sets.restoreGuideBtn")}
                      </Button>
                    </div>
                  </li>
                );
              })}
            </ul>
          )}

          {(overview?.retiredRepositories.length ?? 0) > 0 && (
            <div className="border-t border-border bg-[#fbfbf9] px-5 py-3 text-xs text-muted-foreground">
              <span className="font-semibold text-foreground">{t("backups.sets.historicalRepos")}</span>{" "}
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
              {t("backups.runs.title", { count: runs.length, plus: runsHasMore ? "+" : "" })}
            </h2>
            <p className="text-xs text-muted-foreground">
              {t("backups.runs.subtitle")}
            </p>
          </div>

          {runs.length === 0 ? (
            <p className="px-5 py-8 text-center text-xs text-muted-foreground">{t("backups.runs.empty")}</p>
          ) : (
            <ul className="divide-y divide-border text-xs">
              {runs.map((run) => (
                <li key={run.id} className="px-5 py-3.5">
                  <div className="flex items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge variant="mono">{formatRunTitle(run, t)}</Badge>
                      <span className="text-muted-foreground">{t("backups.runs.viaSource", { source: run.source })}</span>
                    </div>
                    <TicketStatusBadge status={run.status} />
                  </div>

                  <p className="mt-1 font-mono text-[11px] text-muted-foreground">
                    {formatDateTime(run.createdAt, i18n.language)}
                    {run.durationMs !== undefined ? ` · ${(run.durationMs / 1000).toFixed(1)}s` : ""}
                    {run.backupSetLabel ? t("backups.runs.setLabel", { label: run.backupSetLabel }) : ""}
                  </p>

                  {run.requestedType && run.actualType && run.requestedType !== run.actualType && (
                    <p className="mt-1 text-[11px] text-muted-foreground">
                      {t("backups.runs.promoted", {
                        requested: run.requestedType.toUpperCase(),
                        actual: run.actualType.toUpperCase(),
                      })}
                    </p>
                  )}

                  {run.skipReason && <p className="mt-1 text-[11px] text-muted-foreground">{run.skipReason}</p>}

                  {run.errorMessage && (
                    <p className="mt-1 font-mono text-[11px] text-destructive wrap-anywhere">{run.errorMessage}</p>
                  )}

                  {run.reconciliationNote && (
                    <p className="mt-1 text-[11px] text-muted-foreground">
                      {t("backups.runs.reconciledBy")}
                      <span className="font-mono">{run.reconciledBy}</span>: {run.reconciliationNote}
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
                        {busyAction === `cancel-${run.id}` ? t("common.cancelling") : t("common.cancel")}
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
                        {t("backups.runs.reconcileManually")}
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
                disabled={olderRunsQuery.isFetching}
                onClick={() => void olderRunsQuery.fetchNextPage()}
              >
                {olderRunsQuery.isFetching ? t("common.loading") : t("backups.runs.loadOlderRuns")}
              </Button>
            </div>
          )}
        </section>
      </div>

      {/* 1. Agent Onboarding & Pull Token Dialog */}
      <Dialog open={agentOpen} onOpenChange={setAgentOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>{t("backups.agentModal.title")}</DialogTitle>
            <DialogDescription className="mt-1">
              {t("backups.agentModal.desc1")}
              <span className="font-mono">pg-one</span>
              {t("backups.agentModal.desc2")}
              <span className="font-mono">agent</span>
              {t("backups.agentModal.desc3")}
            </DialogDescription>
          </div>

          <div className="grid gap-4 text-xs">
            <div className="rounded-md border border-border bg-[#fbfbf9] p-3.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <p className="font-semibold text-foreground">
                    {agent?.configured
                      ? t("backups.agentModal.boundToken", { prefix: agent.tokenPrefix ?? "" })
                      : t("backups.agentModal.noTokenYet")}
                  </p>
                  <p className="mt-0.5 text-muted-foreground">
                    {agent?.online
                      ? t("backups.agentModal.connectedFrom", {
                          host: agent.hostname || t("backups.agentModal.hostFallback"),
                          version: agent.pgbackrestVersion || t("backups.agentModal.detectedFallback"),
                          pgdata: agent.pgDataPath || "—",
                        })
                      : t("backups.agentModal.tokenHint")}
                  </p>
                </div>
                <Button
                  type="button"
                  size="sm"
                  disabled={busyAction === "token"}
                  onClick={() => void handleIssueAgentToken()}
                >
                  {busyAction === "token"
                    ? t("backups.agentModal.generating")
                    : agent?.configured
                      ? t("backups.agentModal.rotateToken")
                      : t("backups.agentModal.generateToken")}
                </Button>
              </div>
            </div>

            {issuedToken && (
              <div className="grid gap-2 rounded-md border border-[#15803d]/40 bg-[#f0fdf4] p-3.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="font-semibold text-[#166534]">
                    {t("backups.agentModal.oneTimeToken")}
                  </span>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => void copyText("cmd", issuedToken.startupCommand)}
                  >
                    {copiedKey === "cmd" ? t("common.copied") : t("backups.agentModal.copyStartupCmd")}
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
                  {t("backups.agentModal.walPrereqPrefix")}
                  <span className="font-mono">postgresql.conf</span>
                  {t("backups.agentModal.walPrereqSuffix")}
                </span>
                <Button
                  type="button"
                  size="sm"
                  variant="ghost"
                  onClick={() =>
                    void copyText("wal", issuedToken?.archiveSnippet || overview?.archiveConfigSnippet || "")
                  }
                >
                  {copiedKey === "wal" ? t("common.copied") : t("backups.agentModal.copySnippet")}
                </Button>
              </div>
              <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3 font-mono text-[11px] leading-relaxed">
                {issuedToken?.archiveSnippet || overview?.archiveConfigSnippet}
              </pre>
            </div>

            <div className="flex justify-end">
              <DialogClose render={<Button type="button" variant="outline" />}>{t("common.done")}</DialogClose>
            </div>
          </div>
        </DialogContent>
      </Dialog>

      {/* 2. Repository Configuration Dialog (Disk & S3) */}
      <Dialog open={repoOpen} onOpenChange={setRepoOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>{t("backups.repoModal.title")}</DialogTitle>
            <DialogDescription className="mt-1">
              {t("backups.repoModal.description")}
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
                <Label htmlFor="repo-stanza">{t("backups.repoModal.stanzaName")}</Label>
                <Input
                  id="repo-stanza"
                  value={stanza}
                  onChange={(e) => setStanza(e.target.value)}
                  className="font-mono"
                  required
                />
              </div>

              <div className="field">
                <Label htmlFor="repo-kind">{t("backups.repoModal.storageBackend")}</Label>
                <Select value={repoKind} onValueChange={(v) => v && setRepoKind(v as "disk" | "s3")}>
                  <SelectTrigger id="repo-kind" className="w-full">
                    <SelectValue>
                      {(v: string | null) =>
                        v === "s3" ? t("backups.repoModal.s3Option") : t("backups.repoModal.diskOption")
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="disk">{t("backups.repoModal.diskOption")}</SelectItem>
                    <SelectItem value="s3">{t("backups.repoModal.s3Option")}</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              <div className="field">
                <Label htmlFor="repo-ret">{t("backups.repoModal.retainFull")}</Label>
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
                <Label htmlFor="repo-disk-path">{t("backups.repoModal.diskPathLabel")}</Label>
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
                    <Label htmlFor="repo-s3-bucket">{t("backups.repoModal.s3Bucket")}</Label>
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
                    <Label htmlFor="repo-s3-region">{t("backups.repoModal.s3Region")}</Label>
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
                    <Label htmlFor="repo-s3-prefix">{t("backups.repoModal.s3Prefix")}</Label>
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
                    <Label htmlFor="repo-s3-endpoint">{t("backups.repoModal.s3Endpoint")}</Label>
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
                    <Label htmlFor="repo-s3-auth">{t("backups.repoModal.s3AuthSource")}</Label>
                    <Select value={s3AuthMode} onValueChange={(v) => v && setS3AuthMode(v as "env" | "role")}>
                      <SelectTrigger id="repo-s3-auth" className="w-full">
                        <SelectValue>
                          {(v: string | null) =>
                            v === "role" ? t("backups.repoModal.s3AuthRole") : t("backups.repoModal.s3AuthEnv")
                          }
                        </SelectValue>
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="env">{t("backups.repoModal.s3AuthEnv")}</SelectItem>
                        <SelectItem value="role">{t("backups.repoModal.s3AuthRole")}</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                  {s3AuthMode === "env" && (
                    <>
                      <div className="field">
                        <Label htmlFor="repo-s3-key-env">{t("backups.repoModal.s3KeyEnv")}</Label>
                        <Input
                          id="repo-s3-key-env"
                          value={s3KeyEnv}
                          onChange={(e) => setS3KeyEnv(e.target.value)}
                          className="font-mono"
                          required
                        />
                      </div>
                      <div className="field">
                        <Label htmlFor="repo-s3-sec-env">{t("backups.repoModal.s3SecretEnv")}</Label>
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
              {t("backups.repoModal.autoVerifyLabel")}
            </Label>

            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>{t("common.cancel")}</DialogClose>
              <Button type="submit" disabled={busyAction === "save-repo"}>
                {busyAction === "save-repo" ? t("common.saving") : t("backups.repoModal.saveRepo")}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* 3. Automatic Schedule Dialog */}
      <Dialog open={scheduleOpen} onOpenChange={setScheduleOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>{t("backups.scheduleModal.title")}</DialogTitle>
            <DialogDescription className="mt-1">
              {t("backups.scheduleModal.description")}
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
                <Label htmlFor="sched-tz">{t("backups.scheduleModal.ianaTimezone")}</Label>
                <Input
                  id="sched-tz"
                  value={timezone}
                  onChange={(e) => setTimezone(e.target.value)}
                  placeholder={t("backups.scheduleModal.tzPlaceholder")}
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
                {t("backups.scheduleModal.applyTemplate")}
              </Button>
            </div>

            {[
              {
                key: "full",
                checkboxId: "sched-full-on",
                title: t("backups.scheduleModal.fullTitle"),
                timeLabel: t("backups.scheduleModal.fullTimeAria"),
                enabled: fullEnabled,
                setEnabled: setFullEnabled,
                time: fullTime,
                setTime: setFullTime,
                days: fullDays,
                setDays: setFullDays,
              },
              {
                key: "diff",
                checkboxId: "sched-diff-on",
                title: t("backups.scheduleModal.diffTitle"),
                timeLabel: t("backups.scheduleModal.diffTimeAria"),
                enabled: diffEnabled,
                setEnabled: setDiffEnabled,
                time: diffTime,
                setTime: setDiffTime,
                days: diffDays,
                setDays: setDiffDays,
              },
            ].map((row) => (
              <div key={row.key} className="grid gap-2.5 rounded-md border border-border p-3.5">
                <div className="flex items-center justify-between gap-2">
                  <Label htmlFor={row.checkboxId} className="flex cursor-pointer items-center gap-2 font-semibold">
                    <Checkbox
                      id={row.checkboxId}
                      checked={row.enabled}
                      onCheckedChange={(c) => row.setEnabled(Boolean(c))}
                    />
                    {row.title}
                  </Label>
                  <Input
                    aria-label={row.timeLabel}
                    value={row.time}
                    onChange={(e) => row.setTime(e.target.value)}
                    placeholder="02:00"
                    className="w-24 font-mono text-xs"
                  />
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {WEEK_DAY_KEYS.map((w) => (
                    <Button
                      key={`${row.key}-${w.day}`}
                      type="button"
                      size="sm"
                      variant={row.days.includes(w.day) ? "default" : "outline"}
                      onClick={() => toggleWeekDay(row.days, w.day, row.setDays)}
                    >
                      {t(w.key)}
                    </Button>
                  ))}
                </div>
              </div>
            ))}

            <div className="flex justify-end gap-2 pt-1">
              <DialogClose render={<Button type="button" variant="ghost" />}>{t("common.cancel")}</DialogClose>
              <Button type="submit" disabled={busyAction === "save-schedules"}>
                {busyAction === "save-schedules" ? t("common.saving") : t("backups.scheduleModal.saveSchedules")}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* 4. Isolated Restore Guide & Drill Recording Dialog */}
      <Dialog open={guideSet !== null} onOpenChange={(open) => !open && setGuideSet(null)}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>{t("backups.guideModal.title", { label: guideSet?.label ?? "" })}</DialogTitle>
            <DialogDescription className="mt-1">
              {t("backups.guideModal.descPrefix")}
              <code>--allow-restore-drills</code>.
            </DialogDescription>
          </div>

          {guideSet && (
            <div className="grid gap-3.5 text-xs">
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-[#fbfbf9] px-3 py-2">
                <span>
                  {t("backups.guideModal.stanzaLabel")}{" "}
                  <span className="font-mono font-semibold">{guideSet.restoreGuide.stanza}</span> ·{" "}
                  <span className="font-mono">{guideSet.restoreGuide.repositorySummary}</span>
                </span>
                <Button
                  type="button"
                  size="sm"
                  variant="outline"
                  onClick={() => void copyText("restore", guideSet.restoreGuide.commandSnippet)}
                >
                  {copiedKey === "restore" ? t("common.copied") : t("backups.guideModal.copyCommands")}
                </Button>
              </div>

              <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-[11px] leading-relaxed">
                {guideSet.restoreGuide.commandSnippet}
              </pre>

              {guideSet.availability === "available" && guideSet.repositoryId === repo?.id && (
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <p className="max-w-sm text-muted-foreground">
                    {t("backups.guideModal.autoDrillDesc")}
                  </p>
                  <Button type="button" variant="outline" onClick={() => void handleRunDrill()}
                    disabled={!agent?.online || overview?.awaitingReconcile || Boolean(busyAction)}>
                    {busyAction === "run-drill" ? t("backups.guideModal.queuing") : t("backups.guideModal.runAutoDrill")}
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
                    <Label htmlFor="drill-outcome">{t("backups.guideModal.drillOutcome")}</Label>
                    <Select
                      value={drillOutcome}
                      onValueChange={(v) => v && setDrillOutcome(v as "succeeded" | "failed")}
                    >
                      <SelectTrigger id="drill-outcome" className="w-full">
                        <SelectValue>
                          {(v: string | null) =>
                            v === "failed" ? t("common.status.failed") : t("common.status.succeeded")
                          }
                        </SelectValue>
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="succeeded">{t("common.status.succeeded")}</SelectItem>
                        <SelectItem value="failed">{t("common.status.failed")}</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                  <div className="field">
                    <Label htmlFor="drill-notes">{t("backups.guideModal.verificationNotes")}</Label>
                    <Input
                      id="drill-notes"
                      value={drillNotes}
                      onChange={(e) => setDrillNotes(e.target.value)}
                      placeholder={t("backups.guideModal.notesPlaceholder")}
                      required
                    />
                  </div>
                </div>
                <div className="flex justify-end gap-2">
                  <DialogClose render={<Button type="button" variant="ghost" />}>{t("common.close")}</DialogClose>
                  <Button type="submit" disabled={busyAction === "save-drill"}>
                    {busyAction === "save-drill" ? t("backups.guideModal.recording") : t("backups.guideModal.recordDrill")}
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
            <DialogTitle>{t("backups.reconcileModal.title")}</DialogTitle>
            <DialogDescription className="mt-1">
              {t("backups.reconcileModal.description")}
            </DialogDescription>
          </div>

          <form onSubmit={(e) => void handleReconcileSubmit(e)} className="grid gap-3.5 text-sm">
            {reconcileError && (
              <div className="rounded-md border border-destructive/40 bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]">
                {reconcileError}
              </div>
            )}
            <div className="field">
              <Label htmlFor="recon-outcome">{t("backups.reconcileModal.observedOutcome")}</Label>
              <Select
                value={reconcileOutcome}
                onValueChange={(v) => v && setReconcileOutcome(v as "succeeded" | "failed")}
              >
                <SelectTrigger id="recon-outcome" className="w-full">
                  <SelectValue>
                    {(v: string | null) =>
                      v === "succeeded"
                        ? t("backups.reconcileModal.optionSucceeded")
                        : t("backups.reconcileModal.optionFailed")
                    }
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="failed">{t("backups.reconcileModal.optionFailed")}</SelectItem>
                  <SelectItem value="succeeded">{t("backups.reconcileModal.optionSucceeded")}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="field">
              <Label htmlFor="recon-note">{t("backups.reconcileModal.verificationNote")}</Label>
              <Textarea
                id="recon-note"
                value={reconcileNote}
                onChange={(e) => setReconcileNote(e.target.value)}
                placeholder={t("backups.reconcileModal.notePlaceholder")}
                required
              />
            </div>
            <div className="flex justify-end gap-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>{t("common.cancel")}</DialogClose>
              <Button type="submit" disabled={busyAction === "reconcile"}>
                {busyAction === "reconcile" ? t("common.saving") : t("backups.reconcileModal.confirmReconciliation")}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>
    </section>
  );
}

function formatRunTitle(run: BackupRunItem, t: TFunction): string {
  switch (run.action) {
    case "verify_and_init":
      return t("backups.runs.actionVerifyInit");
    case "sync_info":
      return t("backups.runs.actionSyncInfo");
    case "restore_drill":
      return t("backups.runs.actionRestoreDrill");
    case "backup":
      return t("backups.runs.actionBackup", {
        type: (run.actualType || run.requestedType || "backup").toUpperCase(),
      });
  }
}
