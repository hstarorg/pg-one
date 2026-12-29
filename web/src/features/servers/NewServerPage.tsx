import { useState, type FormEvent } from "react";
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
    if (!host.trim()) return "Enter the PostgreSQL host or IP address.";
    if (!Number.isInteger(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
      return "Enter a valid TCP port between 1 and 65535.";
    }
    if (!maintenanceDatabase.trim()) return "Enter a maintenance database (usually postgres).";
    if (!adminUsername.trim()) return "Enter an admin connection role.";
    if (!adminPassword) return "Enter the password for the admin connection role.";
    if (queryConnectionEnabled) {
      if (!queryUsername.trim()) return "Enter a read-only query role, or uncheck the separate query connection.";
      if (queryUsername.trim() === adminUsername.trim()) {
        return "Use a separate low-privilege role for the query connection instead of the admin role.";
      }
      if (!queryPassword) return "Enter the password for the query connection role.";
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
      setFormError("Enter a display name for this server.");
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
          setFormError("Connection check failed. Fix the highlighted issue below before registering this server.");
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
              Servers
            </Link>
            <span aria-hidden="true">/</span>
            <span>Register instance</span>
          </div>
          <h1 id="register-server-heading" className="text-3xl font-bold tracking-tight">
            Add PostgreSQL server
          </h1>
          <p className="mt-1.5 max-w-2xl text-sm text-muted-foreground">
            Register an existing PostgreSQL cluster with separate admin and read-only query roles. Passwords are only
            used during verification and never echoed back.
          </p>
        </div>
      </div>

      <form onSubmit={submit} className="grid items-start gap-6 lg:grid-cols-[1.35fr_1fr]" noValidate>
        <div className="grid gap-5 rounded-lg border border-border border-t-[3px] border-t-primary bg-card p-5 sm:p-7">
          {/* Section 1: Instance & Network */}
          <fieldset className="grid gap-4 border-0 p-0 m-0">
            <legend className="text-base font-semibold">Instance &amp; endpoint</legend>
            <div className="field">
              <Label htmlFor="server-name">Display name</Label>
              <Input
                id="server-name"
                name="name"
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="Production primary"
                maxLength={64}
                required
              />
            </div>

            <div className="grid gap-4 sm:grid-cols-[1fr_132px]">
              <div className="field">
                <Label htmlFor="server-host">Host</Label>
                <Input
                  id="server-host"
                  name="host"
                  value={host}
                  onChange={(e) => setHost(e.target.value)}
                  placeholder="db.internal or 127.0.0.1"
                  className="font-mono"
                  maxLength={255}
                  required
                />
              </div>
              <div className="field">
                <Label htmlFor="server-port">Port</Label>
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
              <Label htmlFor="maintenance-db">Maintenance database</Label>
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
              <small>Initial database used to verify cluster identity and discover databases.</small>
            </div>
          </fieldset>

          <hr className="border-0 border-t border-border" />

          {/* Section 2: Transport Security */}
          <fieldset className="grid gap-4 border-0 p-0 m-0">
            <legend className="text-base font-semibold">TLS &amp; transport security</legend>
            <TlsPolicyFields
              tlsMode={tlsMode}
              onTlsModeChange={setTlsMode}
              caCertRef={caCertRef}
              onCaCertRefChange={setCaCertRef}
              selectId="tls-mode"
              caInputId="ca-cert-ref"
              label="SSL / TLS mode"
              showDescription
            />
          </fieldset>

          <hr className="border-0 border-t border-border" />

          {/* Section 3: Admin Connection */}
          <fieldset className="grid gap-4 border-0 p-0 m-0">
            <div>
              <legend className="text-base font-semibold">Admin connection</legend>
              <p className="mt-1 text-xs text-muted-foreground">
                Used for catalog discovery, creating databases/schemas, managing roles, and executing DDL/DML tickets.
              </p>
            </div>
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="field">
                <Label htmlFor="admin-username">Admin role</Label>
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
                <Label htmlFor="admin-password">Password</Label>
                <Input
                  id="admin-password"
                  name="adminPassword"
                  type="password"
                  value={adminPassword}
                  onChange={(e) => setAdminPassword(e.target.value)}
                  placeholder="Enter admin role password"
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
                <legend className="text-base font-semibold">Separate read-only query role (optional)</legend>
                <p className="mt-1 text-xs text-muted-foreground">
                  Optional low-privilege role for SQL workbench and previews. Leave off to use the admin connection in
                  strict <code className="font-mono">READ ONLY</code> transaction mode.
                </p>
              </div>
              <Label htmlFor="configure-query-now" className="cursor-pointer">
                <Checkbox
                  id="configure-query-now"
                  checked={queryConnectionEnabled}
                  onCheckedChange={(checked) => setQueryConnectionEnabled(Boolean(checked))}
                />
                Enable dedicated query role
              </Label>
            </div>

            {queryConnectionEnabled ? (
              <div className="grid gap-4 sm:grid-cols-2">
                <div className="field">
                  <Label htmlFor="query-username">Query role</Label>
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
                  <Label htmlFor="query-password">Password</Label>
                  <Input
                    id="query-password"
                    name="queryPassword"
                    type="password"
                    value={queryPassword}
                    onChange={(e) => setQueryPassword(e.target.value)}
                    placeholder="Enter query role password"
                    autoComplete="new-password"
                  />
                </div>
              </div>
            ) : (
              <div className="rounded-md border border-border bg-muted/50 px-3.5 py-2.5 text-xs text-muted-foreground">
                Default mode: SQL workbench and table data previews will run via{" "}
                <code className="font-mono">{adminUsername || "admin"}</code> inside an enforced{" "}
                <code className="font-mono">SET TRANSACTION READ ONLY</code> transaction with static SQL guard checks.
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
                {testing ? "Testing connection…" : "Test connection"}
              </Button>
              <Button className="min-h-11 px-5" type="submit" disabled={testing || submitting}>
                {submitting
                  ? "Registering…"
                  : probeIsFresh && probe?.overall === "ok"
                    ? "Register server"
                    : "Test & register server"}
              </Button>
            </div>
            <Button render={<Link to="/servers" />} variant="ghost" className="min-h-11">
              Cancel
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
