import { useEffect, useMemo, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "react-router";
import { APIError, errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import {
  TLS_MODES,
  formatServerAddress,
  listServerAuditEventsPage,
  retireServerConnection,
  testServerConnection,
  updateServerConfig,
  type ManagedServer,
  type ProbeDiagnostic,
  type ProbeStageStatus,
  type ServerAuditEvent,
  type TlsMode,
} from "../servers/api";

export function ServerSettingsPage({
  server,
  onUpdated,
  onRetired,
}: {
  server: ManagedServer;
  onUpdated: (server: ManagedServer) => void;
  onRetired: (id: string) => void;
}) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();

  const [displayName, setDisplayName] = useState(server.name);
  const [tlsMode, setTlsMode] = useState<TlsMode>(server.tlsMode);
  const [caCertRef, setCaCertRef] = useState(server.caCertRef ?? "");
  const [adminUsername, setAdminUsername] = useState(server.adminUsername);
  const [newAdminPassword, setNewAdminPassword] = useState("");
  const [queryEnabled, setQueryEnabled] = useState(server.queryConnectionEnabled);
  const [queryUsername, setQueryUsername] = useState(server.queryUsername ?? "pgone_reader");
  const [newQueryPassword, setNewQueryPassword] = useState("");

  const [testing, setTesting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [retiring, setRetiring] = useState(false);
  const [probe, setProbe] = useState<ProbeDiagnostic | null>(server.probe ?? null);
  const [testedSignature, setTestedSignature] = useState<string | null>(null);
  const [savedNotice, setSavedNotice] = useState("");
  const [errorNotice, setErrorNotice] = useState("");
  const [confirmRetire, setConfirmRetire] = useState(false);

  // Sync form state if active server switches
  useEffect(() => {
    setDisplayName(server.name);
    setTlsMode(server.tlsMode);
    setCaCertRef(server.caCertRef ?? "");
    setAdminUsername(server.adminUsername);
    setNewAdminPassword("");
    setQueryEnabled(server.queryConnectionEnabled);
    setQueryUsername(server.queryUsername ?? "pgone_reader");
    setNewQueryPassword("");
    setProbe(server.probe ?? null);
    setTestedSignature(null);
    setSavedNotice("");
    setErrorNotice("");
    setConfirmRetire(false);
  }, [server.id]);

  const [auditActionFilter, setAuditActionFilter] = useState<string>("__all__");
  const [auditOutcomeFilter, setAuditOutcomeFilter] = useState<string>("__all__");
  const [olderAudit, setOlderAudit] = useState<{
    scopeKey: string;
    baseTopId: string;
    events: ServerAuditEvent[];
    hasMore: boolean;
    nextCursor?: string;
  } | null>(null);
  const [loadingOlderAudit, setLoadingOlderAudit] = useState(false);

  const auditScopeKey = `${server.id}:${auditActionFilter}:${auditOutcomeFilter}`;
  const auditQueryKey = ["servers", server.id, "audit-events", auditActionFilter, auditOutcomeFilter] as const;
  const auditQuery = useQuery({
    queryKey: auditQueryKey,
    queryFn: ({ signal }) =>
      listServerAuditEventsPage(
        server.id,
        {
          action: auditActionFilter === "__all__" ? undefined : auditActionFilter,
          outcome: auditOutcomeFilter === "__all__" ? undefined : auditOutcomeFilter,
          limit: 40,
        },
        signal,
      ),
    staleTime: 5_000,
  });

  const firstAuditPage = auditQuery.data;
  const baseAuditTopId = firstAuditPage?.events[0]?.id ?? "";
  const validOlderAudit =
    olderAudit && olderAudit.scopeKey === auditScopeKey && olderAudit.baseTopId === baseAuditTopId ? olderAudit : null;

  const auditEvents = useMemo(() => {
    const base = firstAuditPage?.events ?? [];
    if (!validOlderAudit || validOlderAudit.events.length === 0) return base;
    const seen = new Set(base.map((e) => e.id));
    return [...base, ...validOlderAudit.events.filter((e) => !seen.has(e.id))];
  }, [firstAuditPage?.events, validOlderAudit]);

  const auditHasMore = validOlderAudit ? validOlderAudit.hasMore : Boolean(firstAuditPage?.hasMore);
  const auditNextCursor = validOlderAudit ? validOlderAudit.nextCursor : firstAuditPage?.nextCursor;

  async function handleLoadOlderAudit() {
    if (!auditNextCursor || loadingOlderAudit) return;
    setLoadingOlderAudit(true);
    try {
      const nextPage = await listServerAuditEventsPage(server.id, {
        action: auditActionFilter === "__all__" ? undefined : auditActionFilter,
        outcome: auditOutcomeFilter === "__all__" ? undefined : auditOutcomeFilter,
        cursor: auditNextCursor,
        limit: 40,
      });
      setOlderAudit((prev) => {
        const existing =
          prev && prev.scopeKey === auditScopeKey && prev.baseTopId === baseAuditTopId ? prev.events : [];
        return {
          scopeKey: auditScopeKey,
          baseTopId: baseAuditTopId,
          events: [...existing, ...nextPage.events],
          hasMore: nextPage.hasMore,
          nextCursor: nextPage.nextCursor,
        };
      });
    } finally {
      setLoadingOlderAudit(false);
    }
  }

  const needsCa = tlsMode === "verify-ca" || tlsMode === "verify-full";

  const currentConnectionSignature = JSON.stringify({
    tlsMode,
    caCertRef: needsCa ? caCertRef.trim() : "",
    adminUsername: adminUsername.trim(),
    newAdminPassword,
    queryEnabled,
    queryUsername: queryEnabled ? queryUsername.trim() : "",
    newQueryPassword: queryEnabled ? newQueryPassword : "",
  });

  const baselineConnectionSignature = JSON.stringify({
    tlsMode: server.tlsMode,
    caCertRef: server.tlsMode === "verify-ca" || server.tlsMode === "verify-full" ? (server.caCertRef ?? "") : "",
    adminUsername: server.adminUsername,
    newAdminPassword: "",
    queryEnabled: server.queryConnectionEnabled,
    queryUsername: server.queryConnectionEnabled ? (server.queryUsername ?? "") : "",
    newQueryPassword: "",
  });

  const connectionInputsModified = currentConnectionSignature !== baselineConnectionSignature;
  const probeIsFresh =
    probe !== null &&
    (testedSignature === currentConnectionSignature || (!connectionInputsModified && testedSignature === null));

  function validateSettingsFields(): string | null {
    const trimmedAdmin = adminUsername.trim();
    if (!trimmedAdmin) {
      return "Enter an admin connection role.";
    }
    if (trimmedAdmin !== server.adminUsername && !newAdminPassword) {
      return "Enter the password when changing the admin connection role.";
    }
    if (queryEnabled) {
      const trimmedQuery = queryUsername.trim();
      if (!trimmedQuery) {
        return "Enter a read-only query role, or uncheck the dedicated query connection pool.";
      }
      if (trimmedQuery === trimmedAdmin) {
        return "Use a separate low-privilege role for the query connection instead of the admin role.";
      }
      if (!server.queryConnectionEnabled && !newQueryPassword) {
        return "Enter the password when enabling a dedicated read-only query role.";
      }
      if (server.queryConnectionEnabled && trimmedQuery !== (server.queryUsername ?? "") && !newQueryPassword) {
        return "Enter the password when changing the query connection role.";
      }
    }
    return null;
  }

  async function handleTestConnection() {
    setErrorNotice("");
    setSavedNotice("");
    const validationErr = validateSettingsFields();
    if (validationErr) {
      setErrorNotice(validationErr);
      return;
    }

    setTesting(true);
    const snapshot = currentConnectionSignature;
    try {
      const result = await testServerConnection({
        serverId: server.id,
        host: server.host,
        port: server.port,
        maintenanceDatabase: server.maintenanceDatabase,
        tlsMode,
        caCertRef: needsCa && caCertRef.trim() ? caCertRef.trim() : undefined,
        adminUsername: adminUsername.trim(),
        adminPassword: newAdminPassword || undefined,
        queryConnectionEnabled: queryEnabled,
        queryUsername: queryEnabled ? queryUsername.trim() : undefined,
        queryPassword: queryEnabled && newQueryPassword ? newQueryPassword : undefined,
      });
      setProbe(result);
      setTestedSignature(snapshot);
    } catch (cause) {
      setErrorNotice(errorMessage(cause));
    } finally {
      setTesting(false);
    }
  }

  async function handleSave(e: FormEvent) {
    e.preventDefault();
    if (!displayName.trim()) {
      setErrorNotice("Enter a display name for this server.");
      return;
    }
    const validationErr = validateSettingsFields();
    if (validationErr) {
      setErrorNotice(validationErr);
      return;
    }

    setErrorNotice("");
    setSavedNotice("");
    setSaving(true);
    const snapshot = currentConnectionSignature;

    try {
      const updated = await updateServerConfig(server.id, {
        name: displayName.trim(),
        tlsMode,
        caCertRef: needsCa ? caCertRef.trim() : "",
        adminUsername: adminUsername.trim(),
        adminPassword: newAdminPassword || undefined,
        queryConnectionEnabled: queryEnabled,
        queryUsername: queryEnabled ? queryUsername.trim() : undefined,
        queryPassword: queryEnabled && newQueryPassword ? newQueryPassword : undefined,
      });

      onUpdated(updated);
      if (updated.probe) {
        setProbe(updated.probe);
      }
      setTestedSignature(null);
      setNewAdminPassword("");
      setNewQueryPassword("");
      setSavedNotice("Settings verified, saved, and connection pool revision incremented.");
      await queryClient.invalidateQueries({ queryKey: auditQueryKey });
      window.setTimeout(() => setSavedNotice(""), 3500);
    } catch (cause) {
      if (cause instanceof APIError && cause.details && typeof cause.details === "object" && "probe" in cause.details) {
        const failedProbe = (cause.details as { probe?: ProbeDiagnostic }).probe;
        if (failedProbe) {
          setProbe(failedProbe);
          setTestedSignature(snapshot);
          setErrorNotice("Connection verification failed. Fix the highlighted stage below before saving changes.");
          await queryClient.invalidateQueries({ queryKey: auditQueryKey });
          return;
        }
      }
      setErrorNotice(errorMessage(cause));
    } finally {
      setSaving(false);
    }
  }

  async function handleRetire() {
    setErrorNotice("");
    setRetiring(true);
    try {
      await retireServerConnection(server.id);
      onRetired(server.id);
      navigate("/servers", { replace: true });
    } catch (cause) {
      setErrorNotice(errorMessage(cause));
      setRetiring(false);
    }
  }

  const endpoint = `${formatServerAddress(server)}/${server.maintenanceDatabase}`;

  return (
    <section className="mx-auto w-full max-w-6xl" aria-labelledby="settings-heading">
      <div className="mb-6">
        <h1 id="settings-heading" className="text-3xl font-bold tracking-tight">
          Server settings
        </h1>
        <p className="mt-1 text-sm text-muted-foreground">
          Update display name, test and update the PostgreSQL connection credentials saved in PGOne, review audit
          events, or retire this server connection.
        </p>
      </div>

      {savedNotice && (
        <div className="mb-5 rounded-md border border-[#a9d5ba] bg-[#edf8f1] px-4 py-3 text-xs font-medium text-[#1b6539]">
          {savedNotice}
        </div>
      )}

      {errorNotice && (
        <div
          className="mb-5 rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-4 py-3 text-xs text-[#812231]"
          role="alert"
        >
          {errorNotice}
        </div>
      )}

      <div className="grid items-start gap-6 lg:grid-cols-[1.18fr_1fr]">
        {/* Left Column: Connection & Credential Rotation Form */}
        <form
          onSubmit={(e) => void handleSave(e)}
          className="grid content-start gap-5 rounded-lg border border-border border-t-[3px] border-t-primary bg-card p-6"
          noValidate
        >
          <div>
            <h2 className="text-base font-semibold">PostgreSQL connection settings</h2>
            <p className="mt-0.5 font-mono text-xs text-muted-foreground">Bound endpoint: {endpoint}</p>
          </div>

          <div className="field">
            <Label htmlFor="set-name">Display name</Label>
            <Input
              id="set-name"
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              maxLength={64}
              required
            />
          </div>

          <div className="field">
            <Label htmlFor="set-tls">TLS policy</Label>
            <Select
              value={tlsMode}
              onValueChange={(v) => {
                if (v) setTlsMode(v as TlsMode);
              }}
            >
              <SelectTrigger id="set-tls" aria-label="TLS policy">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {TLS_MODES.map((m) => (
                  <SelectItem key={m.value} value={m.value}>
                    <span className="font-mono font-semibold">{m.label}</span>
                    <span className="text-xs text-muted-foreground">{m.description}</span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          {needsCa && (
            <div className="field">
              <Label htmlFor="set-ca-ref">Root CA certificate reference</Label>
              <Input
                id="set-ca-ref"
                value={caCertRef}
                onChange={(e) => setCaCertRef(e.target.value)}
                placeholder="/etc/pg-one/certs/root-ca.pem"
                className="font-mono"
              />
            </div>
          )}

          <hr className="border-0 border-t border-border" />

          <div className="grid gap-1.5">
            <h3 className="text-sm font-semibold">Database connection credentials</h3>
            <p className="text-xs text-muted-foreground">
              Updates the PostgreSQL role credentials stored by PGOne to connect to this server (does not alter role
              passwords inside PostgreSQL or your PGOne web login).
            </p>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div className="field">
              <Label htmlFor="set-admin-user">Admin connection role</Label>
              <Input
                id="set-admin-user"
                value={adminUsername}
                onChange={(e) => setAdminUsername(e.target.value)}
                className="font-mono"
                autoComplete="off"
              />
            </div>
            <div className="field">
              <Label htmlFor="set-admin-pass">Admin connection password</Label>
              <Input
                id="set-admin-pass"
                type="password"
                value={newAdminPassword}
                onChange={(e) => setNewAdminPassword(e.target.value)}
                placeholder="Leave blank to keep saved password"
                autoComplete="new-password"
              />
            </div>
          </div>

          <div className="grid gap-2">
            <Label htmlFor="set-query-toggle" className="cursor-pointer">
              <Checkbox
                id="set-query-toggle"
                checked={queryEnabled}
                onCheckedChange={(c) => setQueryEnabled(Boolean(c))}
              />
              Use separate read-only query connection role (optional)
            </Label>
            {!queryEnabled && (
              <p className="pl-6 text-xs text-muted-foreground">
                When unchecked, SQL workbench and table previews use <code className="font-mono">{adminUsername || server.adminUsername}</code>{" "}
                inside a strict <code className="font-mono">SET TRANSACTION READ ONLY</code> session.
              </p>
            )}

            {queryEnabled && (
              <div className="grid gap-3 sm:grid-cols-2">
                <div className="field">
                  <Label htmlFor="set-query-user">Query connection role</Label>
                  <Input
                    id="set-query-user"
                    value={queryUsername}
                    onChange={(e) => setQueryUsername(e.target.value)}
                    className="font-mono"
                    autoComplete="off"
                  />
                </div>
                <div className="field">
                  <Label htmlFor="set-query-pass">Query connection password</Label>
                  <Input
                    id="set-query-pass"
                    type="password"
                    value={newQueryPassword}
                    onChange={(e) => setNewQueryPassword(e.target.value)}
                    placeholder={
                      server.queryConnectionEnabled && queryUsername.trim() === (server.queryUsername ?? "")
                        ? "Leave blank to keep saved password"
                        : "Enter query role password"
                    }
                    autoComplete="new-password"
                  />
                </div>
              </div>
            )}
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2.5 border-t border-border pt-4">
            <Button
              type="button"
              variant="outline"
              className="min-h-10 px-4"
              disabled={testing || saving}
              onClick={() => void handleTestConnection()}
            >
              {testing ? "Testing connection…" : "Test connection"}
            </Button>

            <Button type="submit" className="min-h-10 px-5" disabled={testing || saving}>
              {saving ? "Verifying & saving…" : "Save connection settings"}
            </Button>
          </div>
        </form>

        {/* Right Column: Live Connection Verification + Audit Trail + Retire Instance */}
        <div className="grid content-start gap-6">
          {/* 1. Connection Verification Diagnostic Card */}
          <section className="rounded-lg border border-border bg-card" aria-labelledby="settings-probe-heading">
            <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-3.5">
              <div>
                <h2 id="settings-probe-heading" className="font-semibold">
                  Connection verification
                </h2>
                <p className="mt-0.5 font-mono text-xs text-muted-foreground wrap-anywhere">{endpoint}</p>
              </div>
              <ProbeStatusBadge probe={probe} isFresh={probeIsFresh} testing={testing || saving} />
            </div>

            {!probe ? (
              <div className="px-5 py-4 text-xs text-muted-foreground">
                Click <strong>Test connection</strong> to verify your updated TLS policy or rotated role credentials
                against PostgreSQL before saving. Leaving a password field blank tests using the encrypted stored secret.
              </div>
            ) : (
              <div className="grid gap-4 px-5 py-4 text-xs">
                {!probeIsFresh && (
                  <p className="rounded-md border border-[#d9c99e] bg-[#fdf9ec] px-3 py-2 text-[#6e5314]">
                    Connection settings changed since the last check. Click <strong>Test connection</strong> to verify
                    before saving.
                  </p>
                )}

                {probe.errorMessage && (
                  <div
                    className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-3.5 py-2.5 text-[#812231]"
                    role="status"
                  >
                    <p className="font-semibold">Probe failed at {probe.errorStage?.toUpperCase()} stage</p>
                    <p className="mt-1 font-mono wrap-anywhere">{probe.errorMessage}</p>
                  </div>
                )}

                <ul className="grid gap-2">
                  <StageItem label="1. TCP network" stage={probe.stages.network} />
                  <StageItem label="2. TLS handshake" stage={probe.stages.tls} />
                  <StageItem label="3. Admin role" stage={probe.stages.adminAuth} />
                  <StageItem label="4. Query role" stage={probe.stages.queryAuth} />
                </ul>

                {probe.pgVersion && (
                  <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-[#fbfbf9] px-3 py-2 font-mono text-[11px]">
                    <span className="font-semibold">{probe.pgVersion}</span>
                    <span className="text-muted-foreground">{probe.latencyMs} ms round-trip</span>
                  </div>
                )}
              </div>
            )}
          </section>

          {/* 2. Persisted Server Audit Events */}
          <section className="rounded-lg border border-border bg-card" aria-labelledby="audit-log-heading">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-5 py-3.5">
              <div>
                <h2 id="audit-log-heading" className="font-semibold">
                  Server operation events ({auditEvents.length}
                  {auditHasMore ? "+" : ""})
                </h2>
                <p className="text-xs text-muted-foreground">Append-only SQLite audit log with credential redaction</p>
              </div>
              <div className="flex flex-wrap items-center gap-1.5">
                <Select
                  value={auditActionFilter}
                  onValueChange={(v) => {
                    if (v) setAuditActionFilter(v);
                  }}
                >
                  <SelectTrigger className="h-7 w-28 bg-card text-[11px]" aria-label="Filter audit events by category">
                    <SelectValue>
                      {(val: string | null) => {
                        switch (val) {
                          case "server.":
                            return "Server";
                          case "role.":
                            return "Roles";
                          case "ticket.":
                            return "Tickets";
                          case "backup.":
                            return "Backups";
                          default:
                            return "All actions";
                        }
                      }}
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__all__">All actions</SelectItem>
                    <SelectItem value="server.">Server</SelectItem>
                    <SelectItem value="role.">Roles</SelectItem>
                    <SelectItem value="ticket.">Tickets</SelectItem>
                    <SelectItem value="backup.">Backups</SelectItem>
                  </SelectContent>
                </Select>
                <Select
                  value={auditOutcomeFilter}
                  onValueChange={(v) => {
                    if (v) setAuditOutcomeFilter(v);
                  }}
                >
                  <SelectTrigger className="h-7 w-28 bg-card text-[11px]" aria-label="Filter audit events by outcome">
                    <SelectValue>
                      {(val: string | null) =>
                        val === "succeeded" ? "Succeeded" : val === "failed" ? "Failed" : "All outcomes"
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__all__">All outcomes</SelectItem>
                    <SelectItem value="succeeded">Succeeded</SelectItem>
                    <SelectItem value="failed">Failed</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
            {auditQuery.isLoading ? (
              <p className="px-5 py-4 text-xs text-muted-foreground">Loading audit events…</p>
            ) : auditEvents.length === 0 ? (
              <p className="px-5 py-4 text-xs text-muted-foreground">
                No audited operations matched the selected filters.
              </p>
            ) : (
              <>
                <ul className="max-h-72 divide-y divide-border overflow-y-auto text-xs">
                  {auditEvents.map((evt) => (
                    <li key={evt.id} className="px-5 py-3">
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex items-center gap-1.5">
                          <span className="font-mono font-semibold">{evt.action}</span>
                          {evt.outcome === "failed" && <Badge variant="error">failed</Badge>}
                        </div>
                        <Badge variant="mono">{evt.actor}</Badge>
                      </div>
                      <p className="mt-1 text-muted-foreground">{evt.detail}</p>
                      <p className="mt-0.5 font-mono text-[10px] text-muted-foreground">
                        {evt.target} · {new Date(evt.createdAt).toLocaleString()}
                      </p>
                    </li>
                  ))}
                </ul>
                {auditHasMore && (
                  <div className="border-t border-border px-5 py-2.5">
                    <Button
                      type="button"
                      variant="outline"
                      size="xs"
                      className="w-full"
                      disabled={loadingOlderAudit}
                      onClick={() => void handleLoadOlderAudit()}
                    >
                      {loadingOlderAudit ? "Loading…" : "Load older events"}
                    </Button>
                  </div>
                )}
              </>
            )}
          </section>

          {/* 3. Retire Server Connection */}
          <section className="rounded-lg border border-[#e3b2b9] bg-card p-5">
            <h2 className="text-sm font-semibold text-[#812231]">Retire server connection</h2>
            <p className="mt-1 text-xs text-muted-foreground">
              Stops future scheduled backups and removes <strong>{server.name}</strong> from active navigation. Database
              objects, roles, and existing pgBackRest repositories remain untouched on their hosts.
            </p>
            <div className="mt-4 flex flex-wrap items-center justify-between gap-3">
              <Label htmlFor="confirm-retire" className="cursor-pointer text-xs">
                <Checkbox
                  id="confirm-retire"
                  checked={confirmRetire}
                  onCheckedChange={(c) => setConfirmRetire(Boolean(c))}
                />
                Confirm no active jobs are running
              </Label>
              <Button
                type="button"
                variant="destructive"
                size="sm"
                disabled={!confirmRetire || retiring}
                onClick={() => void handleRetire()}
              >
                {retiring ? "Retiring…" : "Retire server"}
              </Button>
            </div>
          </section>
        </div>
      </div>
    </section>
  );
}

function ProbeStatusBadge({
  probe,
  isFresh,
  testing,
}: {
  probe: ProbeDiagnostic | null;
  isFresh: boolean;
  testing: boolean;
}) {
  if (testing) {
    return (
      <span className="rounded-full border border-border bg-muted px-2.5 py-0.5 text-xs font-medium text-muted-foreground">
        Probing…
      </span>
    );
  }
  if (!probe) {
    return (
      <span className="rounded-full border border-border bg-muted px-2.5 py-0.5 text-xs font-medium text-muted-foreground">
        Not tested
      </span>
    );
  }
  if (!isFresh) {
    return (
      <span className="rounded-full border border-[#d9c99e] bg-[#fdf9ec] px-2.5 py-0.5 text-xs font-medium text-[#6e5314]">
        Modified
      </span>
    );
  }
  if (probe.overall === "ok") {
    return (
      <span className="rounded-full border border-[#a9d5ba] bg-[#edf8f1] px-2.5 py-0.5 text-xs font-semibold text-[#1b6539]">
        Verified
      </span>
    );
  }
  return (
    <span className="rounded-full border border-[#e3b2b9] bg-[#fcf0f1] px-2.5 py-0.5 text-xs font-semibold text-[#812231]">
      Failed
    </span>
  );
}

function StageItem({
  label,
  stage,
}: {
  label: string;
  stage: { status: ProbeStageStatus; detail: string };
}) {
  const tone: Record<ProbeStageStatus, { badge: string; text: string }> = {
    ok: { badge: "bg-[#edf8f1] text-[#1b6539] border-[#a9d5ba]", text: "Pass" },
    warning: { badge: "bg-[#fdf9ec] text-[#6e5314] border-[#d9c99e]", text: "Note" },
    error: { badge: "bg-[#fcf0f1] text-[#812231] border-[#e3b2b9]", text: "Fail" },
    skipped: { badge: "bg-muted text-muted-foreground border-border", text: "Skip" },
  };
  const current = tone[stage.status];

  return (
    <li className="rounded-md border border-border px-3 py-2">
      <div className="flex items-center justify-between gap-2">
        <span className="font-semibold">{label}</span>
        <span className={`rounded border px-1.5 py-0.2 text-[11px] font-semibold ${current.badge}`}>
          {current.text}
        </span>
      </div>
      <p className="mt-1 font-mono text-[11px] leading-relaxed text-muted-foreground wrap-anywhere">{stage.detail}</p>
    </li>
  );
}
