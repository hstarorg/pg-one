import { useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { Link } from "react-router";
import { APIError, errorMessage } from "@/shared/api/client";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { ConnectionProbeCard, TlsPolicyFields } from "./ConnectionProbeCard";
import {
  formatServerAddress,
  registerServer,
  testServerConnection,
  type ManagedServer,
  type ProbeDiagnostic,
  type TlsMode,
} from "./api";

export function NewServerPage({ onCreated }: { onCreated: (server: ManagedServer) => void }) {
  const { t } = useTranslation();
  const [name, setName] = useState("");
  const [host, setHost] = useState("127.0.0.1");
  const [port, setPort] = useState("5432");
  const [maintenanceDatabase, setMaintenanceDatabase] = useState("postgres");
  const [tlsMode, setTlsMode] = useState<TlsMode>("prefer");
  const [caCertRef, setCaCertRef] = useState("");

  const [adminUsername, setAdminUsername] = useState("pgone_admin");
  const [adminPassword, setAdminPassword] = useState("");

  const [queryConnectionEnabled, setQueryConnectionEnabled] = useState(false);
  const [queryUsername, setQueryUsername] = useState("pgone_reader");
  const [queryPassword, setQueryPassword] = useState("");

  const [testing, setTesting] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [probe, setProbe] = useState<ProbeDiagnostic | null>(null);
  const [testedSignature, setTestedSignature] = useState<string | null>(null);
  const [formError, setFormError] = useState("");

  const parsedPort = Number(port);
  const needsCa = tlsMode === "verify-ca" || tlsMode === "verify-full";

  const currentSignature = JSON.stringify({
    host: host.trim(),
    port: parsedPort,
    maintenanceDatabase: maintenanceDatabase.trim(),
    tlsMode,
    caCertRef: needsCa ? caCertRef.trim() : "",
    adminUsername: adminUsername.trim(),
    adminPassword,
    queryConnectionEnabled,
    queryUsername: queryConnectionEnabled ? queryUsername.trim() : "",
    queryPassword: queryConnectionEnabled ? queryPassword : "",
  });

  const probeIsFresh = probe !== null && testedSignature === currentSignature;

  function validateConnectionFields(): string | null {
    if (!host.trim()) return t("servers.new.validation.hostRequired");
    if (!Number.isInteger(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
      return t("servers.new.validation.portInvalid");
    }
    if (!maintenanceDatabase.trim()) return t("servers.new.validation.maintenanceDbRequired");
    if (!adminUsername.trim()) return t("servers.new.validation.adminRoleRequired");
    if (!adminPassword) return t("servers.new.validation.adminPasswordRequired");
    if (queryConnectionEnabled) {
      if (!queryUsername.trim()) return t("servers.new.validation.queryRoleRequired");
      if (queryUsername.trim() === adminUsername.trim()) {
        return t("servers.new.validation.queryRoleDistinct");
      }
      if (!queryPassword) return t("servers.new.validation.queryPasswordRequired");
    }
    return null;
  }

  async function runConnectionTest() {
    setFormError("");
    const validationError = validateConnectionFields();
    if (validationError) {
      setFormError(validationError);
      return;
    }

    setTesting(true);
    const snapshotSignature = currentSignature;
    try {
      const result = await testServerConnection({
        host: host.trim(),
        port: parsedPort,
        maintenanceDatabase: maintenanceDatabase.trim(),
        tlsMode,
        caCertRef: needsCa && caCertRef.trim() ? caCertRef.trim() : undefined,
        adminUsername: adminUsername.trim(),
        adminPassword,
        queryConnectionEnabled,
        queryUsername: queryConnectionEnabled ? queryUsername.trim() : undefined,
        queryPassword: queryConnectionEnabled ? queryPassword : undefined,
      });
      setProbe(result);
      setTestedSignature(snapshotSignature);
    } catch (cause) {
      setFormError(errorMessage(cause));
    } finally {
      setTesting(false);
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setFormError("");

    if (!name.trim()) {
      setFormError(t("servers.new.validation.nameRequired"));
      return;
    }

    const validationError = validateConnectionFields();
    if (validationError) {
      setFormError(validationError);
      return;
    }

    setSubmitting(true);
    const snapshotSignature = currentSignature;
    try {
      const created = await registerServer({
        name: name.trim(),
        host: host.trim(),
        port: parsedPort,
        maintenanceDatabase: maintenanceDatabase.trim(),
        tlsMode,
        caCertRef: needsCa && caCertRef.trim() ? caCertRef.trim() : undefined,
        adminUsername: adminUsername.trim(),
        adminPassword,
        queryConnectionEnabled,
        queryUsername: queryConnectionEnabled ? queryUsername.trim() : undefined,
        queryPassword: queryConnectionEnabled ? queryPassword : undefined,
      });
      if (created.probe) {
        setProbe(created.probe);
        setTestedSignature(snapshotSignature);
      }
      onCreated(created);
    } catch (cause) {
      if (cause instanceof APIError && cause.details && typeof cause.details === "object" && "probe" in cause.details) {
        const failedProbe = (cause.details as { probe?: ProbeDiagnostic }).probe;
        if (failedProbe) {
          setProbe(failedProbe);
          setTestedSignature(snapshotSignature);
          setFormError(t("servers.new.validation.probeFailed"));
          return;
        }
      }
      setFormError(errorMessage(cause));
    } finally {
      setSubmitting(false);
    }
  }

  const previewEndpoint = host.trim()
    ? `${formatServerAddress({ host: host.trim(), port: Number.isInteger(parsedPort) && parsedPort > 0 ? parsedPort : 5432 })}/${maintenanceDatabase.trim() || "postgres"}`
    : "host:5432/postgres";

  return (
    <section className="mx-auto w-full max-w-6xl" aria-labelledby="register-server-heading">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-4">
        <div>
          <div className="mb-2 flex items-center gap-2 text-sm text-muted-foreground">
            <Link to="/servers" className="text-link">
              {t("servers.new.breadcrumbServers")}
            </Link>
            <span aria-hidden="true">/</span>
            <span>{t("servers.new.breadcrumbRegister")}</span>
          </div>
          <h1 id="register-server-heading" className="text-3xl font-bold tracking-tight">
            {t("servers.new.title")}
          </h1>
          <p className="mt-1.5 max-w-2xl text-sm text-muted-foreground">
            {t("servers.new.subtitle")}
          </p>
        </div>
      </div>

      <form onSubmit={submit} className="grid items-start gap-6 lg:grid-cols-[1.35fr_1fr]" noValidate>
        <div className="grid gap-5 rounded-lg border border-border border-t-[3px] border-t-primary bg-card p-5 sm:p-7">
          {/* Section 1: Instance & Network */}
          <fieldset className="grid gap-4 border-0 p-0 m-0">
            <legend className="text-base font-semibold">{t("servers.new.sectionInstance")}</legend>
            <div className="field">
              <Label htmlFor="server-name">{t("servers.new.displayName")}</Label>
              <Input
                id="server-name"
                name="name"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={t("servers.new.displayNamePlaceholder")}
                maxLength={64}
                required
              />
            </div>

            <div className="grid gap-4 sm:grid-cols-[1fr_132px]">
              <div className="field">
                <Label htmlFor="server-host">{t("servers.new.host")}</Label>
                <Input
                  id="server-host"
                  name="host"
                  value={host}
                  onChange={(e) => setHost(e.target.value)}
                  placeholder={t("servers.new.hostPlaceholder")}
                  className="font-mono"
                  maxLength={255}
                  required
                />
              </div>
              <div className="field">
                <Label htmlFor="server-port">{t("servers.new.port")}</Label>
                <Input
                  id="server-port"
                  name="port"
                  type="number"
                  min={1}
                  max={65535}
                  value={port}
                  onChange={(e) => setPort(e.target.value)}
                  className="font-mono"
                  required
                />
              </div>
            </div>

            <div className="field">
              <Label htmlFor="maintenance-db">{t("servers.new.maintenanceDb")}</Label>
              <Input
                id="maintenance-db"
                name="maintenanceDatabase"
                value={maintenanceDatabase}
                onChange={(e) => setMaintenanceDatabase(e.target.value)}
                placeholder="postgres"
                className="font-mono"
                maxLength={63}
                required
              />
              <small>{t("servers.new.maintenanceDbHint")}</small>
            </div>
          </fieldset>

          <hr className="border-0 border-t border-border" />

          {/* Section 2: Transport Security */}
          <fieldset className="grid gap-4 border-0 p-0 m-0">
            <legend className="text-base font-semibold">{t("servers.new.sectionTls")}</legend>
            <TlsPolicyFields
              tlsMode={tlsMode}
              onTlsModeChange={setTlsMode}
              caCertRef={caCertRef}
              onCaCertRefChange={setCaCertRef}
              selectId="tls-mode"
              caInputId="ca-cert-ref"
              label={t("servers.new.tlsModeLabel")}
              showDescription
            />
          </fieldset>

          <hr className="border-0 border-t border-border" />

          {/* Section 3: Admin Connection */}
          <fieldset className="grid gap-4 border-0 p-0 m-0">
            <div>
              <legend className="text-base font-semibold">{t("servers.new.sectionAdmin")}</legend>
              <p className="mt-1 text-xs text-muted-foreground">
                {t("servers.new.adminDescription")}
              </p>
            </div>
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="field">
                <Label htmlFor="admin-username">{t("servers.new.adminRole")}</Label>
                <Input
                  id="admin-username"
                  name="adminUsername"
                  value={adminUsername}
                  onChange={(e) => setAdminUsername(e.target.value)}
                  placeholder="pgone_admin"
                  className="font-mono"
                  autoComplete="off"
                  required
                />
              </div>
              <div className="field">
                <Label htmlFor="admin-password">{t("servers.new.password")}</Label>
                <Input
                  id="admin-password"
                  name="adminPassword"
                  type="password"
                  value={adminPassword}
                  onChange={(e) => setAdminPassword(e.target.value)}
                  placeholder={t("servers.new.adminPasswordPlaceholder")}
                  autoComplete="new-password"
                  required
                />
              </div>
            </div>
          </fieldset>

          <hr className="border-0 border-t border-border" />

          {/* Section 4: Query Connection */}
          <fieldset className="grid gap-4 border-0 p-0 m-0">
            <div className="flex items-start justify-between gap-3">
              <div>
                <legend className="text-base font-semibold">{t("servers.new.sectionQuery")}</legend>
                <p className="mt-1 text-xs text-muted-foreground">
                  {t("servers.new.queryDescriptionPrefix")}
                  <code className="font-mono">READ ONLY</code>
                  {t("servers.new.queryDescriptionSuffix")}
                </p>
              </div>
              <Label htmlFor="configure-query-now" className="cursor-pointer">
                <Checkbox
                  id="configure-query-now"
                  checked={queryConnectionEnabled}
                  onCheckedChange={(checked) => setQueryConnectionEnabled(Boolean(checked))}
                />
                {t("servers.new.enableQueryRole")}
              </Label>
            </div>

            {queryConnectionEnabled ? (
              <div className="grid gap-4 sm:grid-cols-2">
                <div className="field">
                  <Label htmlFor="query-username">{t("servers.new.queryRole")}</Label>
                  <Input
                    id="query-username"
                    name="queryUsername"
                    value={queryUsername}
                    onChange={(e) => setQueryUsername(e.target.value)}
                    placeholder="pgone_reader"
                    className="font-mono"
                    autoComplete="off"
                  />
                </div>
                <div className="field">
                  <Label htmlFor="query-password">{t("servers.new.password")}</Label>
                  <Input
                    id="query-password"
                    name="queryPassword"
                    type="password"
                    value={queryPassword}
                    onChange={(e) => setQueryPassword(e.target.value)}
                    placeholder={t("servers.new.queryPasswordPlaceholder")}
                    autoComplete="new-password"
                  />
                </div>
              </div>
            ) : (
              <div className="rounded-md border border-border bg-muted/50 px-3.5 py-2.5 text-xs text-muted-foreground">
                {t("servers.new.defaultQueryNoticePrefix")}
                <code className="font-mono">{adminUsername || "admin"}</code>
                {t("servers.new.defaultQueryNoticeMid")}
                <code className="font-mono">SET TRANSACTION READ ONLY</code>
                {t("servers.new.defaultQueryNoticeSuffix")}
              </div>
            )}
          </fieldset>

          {formError && (
            <p
              className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-3.5 py-2.5 text-sm text-[#812231]"
              role="alert"
            >
              {formError}
            </p>
          )}

          <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border pt-4">
            <div className="flex flex-wrap gap-2.5">
              <Button
                type="button"
                variant="outline"
                className="min-h-11 px-4"
                onClick={() => void runConnectionTest()}
                disabled={testing || submitting}
              >
                {testing ? t("servers.new.testingConnection") : t("servers.new.testConnection")}
              </Button>
              <Button className="min-h-11 px-5" type="submit" disabled={testing || submitting}>
                {submitting
                  ? t("servers.new.registering")
                  : probeIsFresh && probe?.overall === "ok"
                    ? t("servers.new.registerServer")
                    : t("servers.new.testAndRegister")}
              </Button>
            </div>
            <Button render={<Link to="/servers" />} variant="ghost" className="min-h-11">
              {t("common.cancel")}
            </Button>
          </div>
        </div>

        <ConnectionProbeCard
          endpoint={previewEndpoint}
          probe={probe}
          isFresh={probeIsFresh}
          testing={testing || submitting}
          mode="register"
          className="lg:sticky lg:top-[88px]"
        />
      </form>
    </section>
  );
}
