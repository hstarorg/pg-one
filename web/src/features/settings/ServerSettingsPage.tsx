import { useEffect, useMemo, useState, type FormEvent } from "react";
import { useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router";
import { formatDateTime } from "@/i18n";
import { APIError, errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { ConnectionProbeCard, TlsPolicyFields } from "../servers/ConnectionProbeCard";
import {
  formatServerAddress,
  listServerAuditEventsPage,
  retireServerConnection,
  testServerConnection,
  updateServerConfig,
  type ManagedServer,
  type ProbeDiagnostic,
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
  const { t, i18n } = useTranslation();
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

  const auditQuery = useInfiniteQuery({
    queryKey: ["servers", server.id, "audit-events", auditActionFilter, auditOutcomeFilter] as const,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam, signal }) =>
      listServerAuditEventsPage(
        server.id,
        {
          action: auditActionFilter === "__all__" ? undefined : auditActionFilter,
          outcome: auditOutcomeFilter === "__all__" ? undefined : auditOutcomeFilter,
          cursor: pageParam,
          limit: 40,
        },
        signal,
      ),
    getNextPageParam: (lastPage) => (lastPage.hasMore ? lastPage.nextCursor : undefined),
    staleTime: 5_000,
  });

  const auditEvents = useMemo(
    () => auditQuery.data?.pages.flatMap((p) => p.events) ?? [],
    [auditQuery.data],
  );
  const auditHasMore = Boolean(auditQuery.hasNextPage);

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
      return t("settings.validation.adminRoleRequired");
    }
    if (trimmedAdmin !== server.adminUsername && !newAdminPassword) {
      return t("settings.validation.adminPasswordOnRoleChange");
    }
    if (queryEnabled) {
      const trimmedQuery = queryUsername.trim();
      if (!trimmedQuery) {
        return t("settings.validation.queryRoleRequired");
      }
      if (trimmedQuery === trimmedAdmin) {
        return t("settings.validation.queryRoleDistinct");
      }
      if (!server.queryConnectionEnabled && !newQueryPassword) {
        return t("settings.validation.queryPasswordOnEnable");
      }
      if (server.queryConnectionEnabled && trimmedQuery !== (server.queryUsername ?? "") && !newQueryPassword) {
        return t("settings.validation.queryPasswordOnRoleChange");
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
      setErrorNotice(t("settings.validation.nameRequired"));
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
      setSavedNotice(t("settings.savedNotice"));
      await queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] });
      window.setTimeout(() => setSavedNotice(""), 3500);
    } catch (cause) {
      if (cause instanceof APIError && cause.details && typeof cause.details === "object" && "probe" in cause.details) {
        const failedProbe = (cause.details as { probe?: ProbeDiagnostic }).probe;
        if (failedProbe) {
          setProbe(failedProbe);
          setTestedSignature(snapshot);
          setErrorNotice(t("settings.validation.probeFailed"));
          await queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] });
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
          {t("settings.title")}
        </h1>
        <p className="mt-1 text-sm text-muted-foreground">
          {t("settings.subtitle")}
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
            <h2 className="text-base font-semibold">{t("settings.connectionTitle")}</h2>
            <p className="mt-0.5 font-mono text-xs text-muted-foreground">
              {t("settings.boundEndpoint", { endpoint })}
            </p>
          </div>

          <div className="field">
            <Label htmlFor="set-name">{t("settings.displayName")}</Label>
            <Input
              id="set-name"
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              maxLength={64}
              required
            />
          </div>

          <TlsPolicyFields
            tlsMode={tlsMode}
            onTlsModeChange={setTlsMode}
            caCertRef={caCertRef}
            onCaCertRefChange={setCaCertRef}
            selectId="set-tls"
            caInputId="set-ca-ref"
            label={t("settings.tlsPolicy")}
          />

          <hr className="border-0 border-t border-border" />

          <div className="grid gap-1.5">
            <h3 className="text-sm font-semibold">{t("settings.credentialsTitle")}</h3>
            <p className="text-xs text-muted-foreground">
              {t("settings.credentialsHelp")}
            </p>
          </div>

          <div className="grid gap-3 sm:grid-cols-2">
            <div className="field">
              <Label htmlFor="set-admin-user">{t("settings.adminRole")}</Label>
              <Input
                id="set-admin-user"
                value={adminUsername}
                onChange={(e) => setAdminUsername(e.target.value)}
                className="font-mono"
                autoComplete="off"
              />
            </div>
            <div className="field">
              <Label htmlFor="set-admin-pass">{t("settings.adminPassword")}</Label>
              <Input
                id="set-admin-pass"
                type="password"
                value={newAdminPassword}
                onChange={(e) => setNewAdminPassword(e.target.value)}
                placeholder={t("settings.keepSavedPasswordPlaceholder")}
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
              {t("settings.useSeparateQueryRole")}
            </Label>
            {!queryEnabled && (
              <p className="pl-6 text-xs text-muted-foreground">
                {t("settings.queryUncheckedPrefix")}
                <code className="font-mono">{adminUsername || server.adminUsername}</code>
                {t("settings.queryUncheckedMid")}
                <code className="font-mono">SET TRANSACTION READ ONLY</code>
                {t("settings.queryUncheckedSuffix")}
              </p>
            )}

            {queryEnabled && (
              <div className="grid gap-3 sm:grid-cols-2">
                <div className="field">
                  <Label htmlFor="set-query-user">{t("settings.queryRole")}</Label>
                  <Input
                    id="set-query-user"
                    value={queryUsername}
                    onChange={(e) => setQueryUsername(e.target.value)}
                    className="font-mono"
                    autoComplete="off"
                  />
                </div>
                <div className="field">
                  <Label htmlFor="set-query-pass">{t("settings.queryPassword")}</Label>
                  <Input
                    id="set-query-pass"
                    type="password"
                    value={newQueryPassword}
                    onChange={(e) => setNewQueryPassword(e.target.value)}
                    placeholder={
                      server.queryConnectionEnabled && queryUsername.trim() === (server.queryUsername ?? "")
                        ? t("settings.keepSavedPasswordPlaceholder")
                        : t("settings.enterQueryPasswordPlaceholder")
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
              {testing ? t("settings.testingConnection") : t("settings.testConnection")}
            </Button>

            <Button type="submit" className="min-h-10 px-5" disabled={testing || saving}>
              {saving ? t("settings.savingSettings") : t("settings.saveSettings")}
            </Button>
          </div>
        </form>

        {/* Right Column: Live Connection Verification + Audit Trail + Retire Instance */}
        <div className="grid content-start gap-6">
          <ConnectionProbeCard
            endpoint={endpoint}
            probe={probe}
            isFresh={probeIsFresh}
            testing={testing || saving}
            mode="settings"
          />

          {/* 2. Persisted Server Audit Events */}
          <section className="rounded-lg border border-border bg-card" aria-labelledby="audit-log-heading">
            <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-5 py-3.5">
              <div>
                <h2 id="audit-log-heading" className="font-semibold">
                  {t("settings.audit.title", { count: auditEvents.length, plus: auditHasMore ? "+" : "" })}
                </h2>
                <p className="text-xs text-muted-foreground">{t("settings.audit.subtitle")}</p>
              </div>
              <div className="flex flex-wrap items-center gap-1.5">
                <Select
                  value={auditActionFilter}
                  onValueChange={(v) => {
                    if (v) setAuditActionFilter(v);
                  }}
                >
                  <SelectTrigger className="h-7 w-28 bg-card text-[11px]" aria-label={t("settings.audit.categoryAria")}>
                    <SelectValue>
                      {(val: string | null) => {
                        switch (val) {
                          case "server.":
                            return t("settings.audit.catServer");
                          case "role.":
                            return t("settings.audit.catRoles");
                          case "ticket.":
                            return t("settings.audit.catTickets");
                          case "backup.":
                            return t("settings.audit.catBackups");
                          default:
                            return t("settings.audit.allActions");
                        }
                      }}
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__all__">{t("settings.audit.allActions")}</SelectItem>
                    <SelectItem value="server.">{t("settings.audit.catServer")}</SelectItem>
                    <SelectItem value="role.">{t("settings.audit.catRoles")}</SelectItem>
                    <SelectItem value="ticket.">{t("settings.audit.catTickets")}</SelectItem>
                    <SelectItem value="backup.">{t("settings.audit.catBackups")}</SelectItem>
                  </SelectContent>
                </Select>
                <Select
                  value={auditOutcomeFilter}
                  onValueChange={(v) => {
                    if (v) setAuditOutcomeFilter(v);
                  }}
                >
                  <SelectTrigger className="h-7 w-28 bg-card text-[11px]" aria-label={t("settings.audit.outcomeAria")}>
                    <SelectValue>
                      {(val: string | null) =>
                        val === "succeeded"
                          ? t("settings.audit.outcomeSucceeded")
                          : val === "failed"
                            ? t("settings.audit.outcomeFailed")
                            : t("settings.audit.allOutcomes")
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="__all__">{t("settings.audit.allOutcomes")}</SelectItem>
                    <SelectItem value="succeeded">{t("settings.audit.outcomeSucceeded")}</SelectItem>
                    <SelectItem value="failed">{t("settings.audit.outcomeFailed")}</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>
            {auditQuery.isLoading ? (
              <p className="px-5 py-4 text-xs text-muted-foreground">{t("settings.audit.loading")}</p>
            ) : auditEvents.length === 0 ? (
              <p className="px-5 py-4 text-xs text-muted-foreground">
                {t("settings.audit.empty")}
              </p>
            ) : (
              <>
                <ul className="max-h-72 divide-y divide-border overflow-y-auto text-xs">
                  {auditEvents.map((evt) => (
                    <li key={evt.id} className="px-5 py-3">
                      <div className="flex items-center justify-between gap-2">
                        <div className="flex items-center gap-1.5">
                          <span className="font-mono font-semibold">{evt.action}</span>
                          {evt.outcome === "failed" && <Badge variant="error">{t("settings.audit.failedBadge")}</Badge>}
                        </div>
                        <Badge variant="mono">{evt.actor}</Badge>
                      </div>
                      <p className="mt-1 text-muted-foreground">{evt.detail}</p>
                      <p className="mt-0.5 font-mono text-[10px] text-muted-foreground">
                        {evt.target} · {formatDateTime(evt.createdAt, i18n.language)}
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
                      disabled={auditQuery.isFetchingNextPage}
                      onClick={() => void auditQuery.fetchNextPage()}
                    >
                      {auditQuery.isFetchingNextPage ? t("common.loading") : t("settings.audit.loadOlder")}
                    </Button>
                  </div>
                )}
              </>
            )}
          </section>

          {/* 3. Retire Server Connection */}
          <section className="rounded-lg border border-[#e3b2b9] bg-card p-5">
            <h2 className="text-sm font-semibold text-[#812231]">{t("settings.retire.title")}</h2>
            <p className="mt-1 text-xs text-muted-foreground">
              {t("settings.retire.descriptionPrefix")}
              <strong>{server.name}</strong>
              {t("settings.retire.descriptionSuffix")}
            </p>
            <div className="mt-4 flex flex-wrap items-center justify-between gap-3">
              <Label htmlFor="confirm-retire" className="cursor-pointer text-xs">
                <Checkbox
                  id="confirm-retire"
                  checked={confirmRetire}
                  onCheckedChange={(c) => setConfirmRetire(Boolean(c))}
                />
                {t("settings.retire.confirmLabel")}
              </Label>
              <Button
                type="button"
                variant="destructive"
                size="sm"
                disabled={!confirmRetire || retiring}
                onClick={() => void handleRetire()}
              >
                {retiring ? t("settings.retire.retiring") : t("settings.retire.retireButton")}
              </Button>
            </div>
          </section>
        </div>
      </div>
    </section>
  );
}
