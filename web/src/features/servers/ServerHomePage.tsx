import { useEffect, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import {
  formatBytes,
  formatRepositoryLocation,
  getServerBackupOverview,
} from "../backups/api";
import { listServerDatabases } from "../catalog/api";
import { listServerTickets } from "../tickets/api";
import {
  formatServerAddress,
  listServerAuditEvents,
  serverPath,
  testServerConnection,
  type ManagedServer,
  type ProbeDiagnostic,
} from "./api";

export function ServerHomePage({
  server,
  onServerUpdated,
}: {
  server: ManagedServer;
  onServerUpdated?: (server: ManagedServer) => void;
}) {
  const [liveProbe, setLiveProbe] = useState<ProbeDiagnostic | undefined>(server.probe);
  const [reprobing, setReprobing] = useState(false);
  const [probeError, setProbeError] = useState("");

  useEffect(() => {
    setLiveProbe(server.probe);
  }, [server.id, server.probe]);

  const probe = liveProbe ?? server.probe;
  const base = serverPath(server.id);
  const endpoint = `${formatServerAddress(server)}/${server.maintenanceDatabase}`;
  const dbsQuery = useQuery({
    queryKey: ["catalog", server.id, "databases"] as const,
    queryFn: ({ signal }) => listServerDatabases(server.id, signal),
    staleTime: 10_000,
  });
  const auditQuery = useQuery({
    queryKey: ["servers", server.id, "audit-events"] as const,
    queryFn: ({ signal }) => listServerAuditEvents(server.id, 6, signal),
    staleTime: 5_000,
  });
  const ticketsQuery = useQuery({
    queryKey: ["tickets", server.id, "recent"] as const,
    queryFn: ({ signal }) => listServerTickets(server.id, { limit: 10 }, signal),
    staleTime: 5_000,
  });
  const backupQuery = useQuery({
    queryKey: ["backups", server.id, "overview"] as const,
    queryFn: ({ signal }) => getServerBackupOverview(server.id, signal),
    staleTime: 10_000,
  });
  const userDatabases = (dbsQuery.data?.databases ?? []).filter((d) => !d.isTemplate);
  const backupOverview = backupQuery.data;
  const backupRepo = backupOverview?.repository;
  const latestBackup = (backupOverview?.sets ?? []).find((s) => s.availability === "available");
  const nextSched = (backupOverview?.schedules ?? [])
    .filter((s) => s.enabled && s.nextRunAt)
    .sort((a, b) => new Date(a.nextRunAt!).getTime() - new Date(b.nextRunAt!).getTime())[0];
  const allRecentTickets = ticketsQuery.data ?? [];
  const recentTickets = allRecentTickets.slice(0, 4);
  const failedTickets = allRecentTickets.filter(
    (t) => t.status === "failed" || t.status === "needs_reconciliation",
  );

  async function handleReprobe() {
    setReprobing(true);
    setProbeError("");
    try {
      const updated = await testServerConnection({
        serverId: server.id,
        host: server.host,
        port: server.port,
        maintenanceDatabase: server.maintenanceDatabase,
        tlsMode: server.tlsMode,
        caCertRef: server.caCertRef,
        adminUsername: server.adminUsername,
        queryConnectionEnabled: server.queryConnectionEnabled,
        queryUsername: server.queryUsername,
      });
      setLiveProbe(updated);
      onServerUpdated?.({ ...server, probe: updated });
    } catch (cause) {
      setProbeError(errorMessage(cause));
    } finally {
      setReprobing(false);
    }
  }

  return (
    <section className="w-full min-w-0" aria-labelledby="server-heading">
      {/* Header */}
      <div className="mb-6 flex flex-wrap items-start justify-between gap-4">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 id="server-heading" className="text-3xl font-bold tracking-tight wrap-anywhere">
              {server.name}
            </h1>
            <Badge variant={probe?.overall === "error" ? "error" : "ok"}>
              {probe?.overall === "error" ? "Degraded" : "Connected"}
            </Badge>
            {probe?.pgVersion && <Badge variant="mono">{probe.pgVersion}</Badge>}
          </div>
          <p className="mt-1.5 font-mono text-sm text-muted-foreground wrap-anywhere">
            {endpoint} · tls={server.tlsMode}
            {probe?.checkedAt ? ` · Last probed ${new Date(probe.checkedAt).toLocaleTimeString()}` : ""}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            variant="outline"
            className="min-h-9"
            onClick={() => void handleReprobe()}
            disabled={reprobing}
          >
            {reprobing ? "Probing…" : "Re-test connection"}
          </Button>
          <Button render={<Link to={`${base}/sql`} />} variant="outline" className="min-h-9">
            Open SQL workbench
          </Button>
          <Button render={<Link to={`${base}/tickets/new`} />} className="min-h-9">
            New change ticket
          </Button>
        </div>
      </div>

      {(probeError || (probe?.overall === "error" && probe.errorMessage)) && (
        <div
          className="mb-5 rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-4 py-3 text-xs text-[#812231]"
          role="alert"
        >
          {probeError || probe?.errorMessage}
        </div>
      )}

      {/* Independent Health Strip: Connection / Query Isolation / WAL & Backup Repo */}
      <div className="mb-6 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <HealthCard
          title="Database connection"
          badge={probe?.overall === "error" ? "Check required" : "Healthy"}
          variant={probe?.overall === "error" ? "warn" : "ok"}
          detail={
            probe
              ? `${probe.latencyMs} ms round-trip · admin="${server.adminUsername}"`
              : `TCP ${formatServerAddress(server)}`
          }
        />
        <HealthCard
          title="Read-only query mode"
          badge={server.queryConnectionEnabled && server.queryUsername ? "Dedicated role" : "READ ONLY tx"}
          variant="ok"
          detail={
            server.queryConnectionEnabled && server.queryUsername
              ? `SQL & previews isolated as "${server.queryUsername}"`
              : `Enforces READ ONLY tx via "${server.adminUsername}"`
          }
        />
        <HealthCard
          title="WAL archiving"
          badge={
            !backupRepo
              ? "Not configured"
              : backupRepo.walArchiveOk
                ? "Archiving OK"
                : "Check required"
          }
          variant={!backupRepo ? "neutral" : backupRepo.walArchiveOk ? "ok" : "warn"}
          detail={
            backupRepo
              ? `stanza="${backupRepo.stanza}" · ${backupOverview?.agent.online ? "agent online" : "agent offline"}`
              : "Connect pg-one agent & configure pgBackRest"
          }
        />
        <HealthCard
          title="Backup repository"
          badge={
            !backupRepo
              ? "Unconfigured"
              : backupRepo.status === "active"
                ? `${backupRepo.kind.toUpperCase()} active`
                : backupRepo.status === "check_failed"
                  ? "Check failed"
                  : "Pending verify"
          }
          variant={!backupRepo ? "neutral" : backupRepo.status === "active" ? "ok" : "warn"}
          detail={
            latestBackup
              ? `Latest ${latestBackup.backupType.toUpperCase()}: ${formatBytes(latestBackup.repoSizeBytes)}`
              : "No backup set observed yet"
          }
        />
      </div>

      {/* Main Dashboard Grid */}
      <div className="grid gap-6 lg:grid-cols-[1.25fr_1fr]">
        {/* Left column: Databases + Recent Tickets */}
        <div className="grid content-start gap-6">
          <section className="rounded-lg border border-border bg-card" aria-labelledby="overview-dbs-heading">
            <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-3.5">
              <div>
                <h2 id="overview-dbs-heading" className="font-semibold">
                  Databases ({userDatabases.length})
                </h2>
                <p className="text-xs text-muted-foreground">Browse schemas, table structures, and live row previews</p>
              </div>
              <Button render={<Link to={`${base}/databases`} />} variant="outline" size="sm">
                Manage databases
              </Button>
            </div>
            <ul className="divide-y divide-border">
              {dbsQuery.isLoading ? (
                <li className="px-5 py-4 text-xs text-muted-foreground">Loading live PostgreSQL databases…</li>
              ) : userDatabases.length === 0 ? (
                <li className="px-5 py-4 text-xs text-muted-foreground">No non-template databases discovered yet.</li>
              ) : (
                userDatabases.map((db) => (
                  <li key={db.id}>
                    <Link
                      to={`${base}/databases/${db.id}`}
                      className="flex items-center justify-between gap-4 px-5 py-3.5 hover:bg-accent/60"
                    >
                      <div className="min-w-0">
                        <div className="flex items-center gap-2">
                          <span className="font-mono font-semibold text-foreground">{db.name}</span>
                          <Badge variant="mono">{db.sizeLabel}</Badge>
                          <Badge variant="mono">{db.encoding}</Badge>
                        </div>
                        <p className="mt-0.5 text-xs text-muted-foreground">
                          owner: <span className="font-mono">{db.owner}</span> · OID {db.oid}
                        </p>
                      </div>
                      <span className="shrink-0 text-xs font-semibold text-primary">Explore</span>
                    </Link>
                  </li>
                ))
              )}
            </ul>
          </section>

          <section className="rounded-lg border border-border bg-card" aria-labelledby="overview-tickets-heading">
            <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-3.5">
              <div className="flex items-center gap-2">
                <h2 id="overview-tickets-heading" className="font-semibold">
                  Recent change tickets
                </h2>
                {failedTickets.length > 0 && (
                  <Badge variant="error">{failedTickets.length} failed</Badge>
                )}
              </div>
              <Button render={<Link to={`${base}/tickets`} />} variant="outline" size="sm">
                All tickets
              </Button>
            </div>
            <ul className="divide-y divide-border">
              {ticketsQuery.isLoading ? (
                <li className="px-5 py-4 text-xs text-muted-foreground">Loading change tickets…</li>
              ) : recentTickets.length === 0 ? (
                <li className="px-5 py-4 text-xs text-muted-foreground">
                  No DDL/DML change tickets executed on this server yet.
                </li>
              ) : (
                recentTickets.map((ticket) => (
                  <li key={ticket.id}>
                    <Link
                      to={`${base}/tickets/${ticket.id}`}
                      className="flex items-start justify-between gap-3 px-5 py-3.5 hover:bg-accent/60"
                    >
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="font-mono text-xs text-muted-foreground">#{ticket.number}</span>
                          <Badge variant="mono">{ticket.kind}</Badge>
                          {ticket.source === "ui_role" && <Badge variant="neutral">Role &amp; Grant</Badge>}
                          {ticket.source === "ui_catalog" && <Badge variant="neutral">Catalog UI</Badge>}
                          <span className="font-medium text-sm truncate">{ticket.title}</span>
                        </div>
                        <p className="mt-1 text-xs text-muted-foreground">
                          db: <span className="font-mono">{ticket.databaseName}</span> · role:{" "}
                          <span className="font-mono">{ticket.executionRole}</span>
                        </p>
                        {(ticket.status === "failed" || ticket.status === "needs_reconciliation") &&
                          ticket.errorMessage && (
                            <p className="mt-1 font-mono text-[11px] text-destructive truncate">
                              {ticket.errorMessage}
                            </p>
                          )}
                      </div>
                      <TicketStatusBadge status={ticket.status} />
                    </Link>
                  </li>
                ))
              )}
            </ul>
          </section>
        </div>

        {/* Right column: Latest Backup + Connection & Audit */}
        <div className="grid content-start gap-6">
          <section className="rounded-lg border border-border bg-card" aria-labelledby="overview-backup-heading">
            <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-3.5">
              <h2 id="overview-backup-heading" className="font-semibold">
                pgBackRest recovery posture
              </h2>
              <Button render={<Link to={`${base}/backups`} />} variant="outline" size="sm">
                Backups &amp; schedule
              </Button>
            </div>
            <div className="grid gap-3.5 px-5 py-4 text-sm">
              {latestBackup ? (
                <div className="rounded-md border border-border bg-[#fbfbf9] p-3.5">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="text-xs font-semibold text-muted-foreground">Latest successful backup</span>
                    <Badge variant="ok">{latestBackup.backupType.toUpperCase()}</Badge>
                  </div>
                  <p className="mt-1.5 font-mono text-xs font-semibold wrap-anywhere">{latestBackup.label}</p>
                  <p className="mt-1 text-xs text-muted-foreground">
                    Repo size {formatBytes(latestBackup.repoSizeBytes)} · Completed{" "}
                    {new Date(latestBackup.stoppedAt ?? latestBackup.startedAt).toLocaleString()}
                  </p>
                </div>
              ) : (
                <p className="text-xs text-muted-foreground">No backups completed yet.</p>
              )}

              <dl className="grid grid-cols-2 gap-3 text-xs">
                <div>
                  <dt className="text-muted-foreground">Active repository</dt>
                  <dd className="mt-0.5 font-mono font-medium wrap-anywhere">
                    {backupRepo ? `${backupRepo.kind.toUpperCase()} · ${formatRepositoryLocation(backupRepo)}` : "Not configured"}
                  </dd>
                </div>
                <div>
                  <dt className="text-muted-foreground">Retention policy</dt>
                  <dd className="mt-0.5 font-mono font-medium">
                    {backupRepo ? `${backupRepo.retentionFull} full chains` : "—"}
                  </dd>
                </div>
                <div className="col-span-2">
                  <dt className="text-muted-foreground">Next scheduled run</dt>
                  <dd className="mt-0.5 font-mono">
                    {nextSched && nextSched.nextRunAt
                      ? `${nextSched.backupType.toUpperCase()} · ${new Date(nextSched.nextRunAt).toLocaleString()} (${nextSched.timezone})`
                      : "Schedule paused"}
                  </dd>
                </div>
              </dl>
            </div>
          </section>

          <section className="rounded-lg border border-border bg-card" aria-labelledby="overview-conn-heading">
            <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-3.5">
              <h2 id="overview-conn-heading" className="font-semibold">
                Cluster identity &amp; pools
              </h2>
              <Button render={<Link to={`${base}/settings`} />} variant="ghost" size="sm">
                Settings
              </Button>
            </div>
            <dl className="grid grid-cols-2 gap-3.5 px-5 py-4 text-xs">
              <div className="min-w-0">
                <dt className="text-muted-foreground">Endpoint</dt>
                <dd className="mt-0.5 font-mono font-medium wrap-anywhere">{endpoint}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">TLS policy</dt>
                <dd className="mt-0.5 font-mono font-medium">{server.tlsMode}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Admin role</dt>
                <dd className="mt-0.5 font-mono font-medium">{server.adminUsername}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Query session</dt>
                <dd className="mt-0.5 font-mono font-medium">
                  {server.queryConnectionEnabled && server.queryUsername
                    ? server.queryUsername
                    : `${server.adminUsername} (READ ONLY)`}
                </dd>
              </div>
              {probe?.systemIdentifier && (
                <div className="col-span-2 border-t border-border pt-2.5">
                  <dt className="text-muted-foreground">System identifier</dt>
                  <dd className="mt-0.5 font-mono">{probe.systemIdentifier}</dd>
                </div>
              )}
            </dl>
          </section>

          <section className="rounded-lg border border-border bg-card" aria-labelledby="overview-events-heading">
            <div className="border-b border-border px-5 py-3.5">
              <h2 id="overview-events-heading" className="font-semibold">
                Recent audit events
              </h2>
            </div>
            <ul className="divide-y divide-border text-xs">
              {auditQuery.isLoading ? (
                <li className="px-5 py-3.5 text-muted-foreground">Loading audit events…</li>
              ) : (auditQuery.data ?? []).length === 0 ? (
                <li className="px-5 py-3.5 text-muted-foreground">No operation events recorded yet.</li>
              ) : (
                (auditQuery.data ?? []).slice(0, 4).map((evt) => (
                  <li key={evt.id} className="px-5 py-3">
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono font-semibold text-foreground">{evt.action}</span>
                      <span className="text-[11px] text-muted-foreground">
                        {new Date(evt.createdAt).toLocaleDateString()}
                      </span>
                    </div>
                    <p className="mt-0.5 text-muted-foreground">{evt.detail}</p>
                  </li>
                ))
              )}
            </ul>
          </section>
        </div>
      </div>
    </section>
  );
}

function HealthCard({
  title,
  badge,
  variant,
  detail,
}: {
  title: string;
  badge: string;
  variant: "ok" | "warn" | "neutral";
  detail: string;
}) {
  return (
    <div className="rounded-lg border border-border bg-card px-4 py-3.5">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-semibold text-muted-foreground">{title}</span>
        <Badge variant={variant}>{badge}</Badge>
      </div>
      <p className="mt-2 text-xs text-foreground wrap-anywhere">{detail}</p>
    </div>
  );
}

export function TicketStatusBadge({ status }: { status: string }) {
  switch (status) {
    case "succeeded":
      return <Badge variant="ok">Succeeded</Badge>;
    case "failed":
      return <Badge variant="error">Failed</Badge>;
    case "running":
      return <Badge variant="default">Running</Badge>;
    case "queued":
      return <Badge variant="default">Queued</Badge>;
    case "needs_reconciliation":
      return <Badge variant="warn">Needs check</Badge>;
    case "draft":
      return <Badge variant="neutral">Ready to execute</Badge>;
    case "cancelled":
      return <Badge variant="neutral">Cancelled</Badge>;
    case "skipped":
      return <Badge variant="neutral">Skipped</Badge>;
    default:
      return <Badge variant="neutral">{status}</Badge>;
  }
}
