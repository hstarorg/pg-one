import { useState, type FormEvent } from "react";
import { Link } from "react-router";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/shared/ui/select";
import {
  TLS_MODES,
  formatServerAddress,
  simulateConnectionProbe,
  type ProbeDiagnostic,
  type ProbeStageStatus,
  type ServerDetails,
  type TlsMode,
} from "./mockServers";

export function NewServerPage({ onAdd }: { onAdd: (details: ServerDetails) => void }) {
  const [name, setName] = useState("");
  const [host, setHost] = useState("127.0.0.1");
  const [port, setPort] = useState("5432");
  const [maintenanceDatabase, setMaintenanceDatabase] = useState("postgres");
  const [tlsMode, setTlsMode] = useState<TlsMode>("prefer");
  const [caCertRef, setCaCertRef] = useState("");

  const [adminUsername, setAdminUsername] = useState("pgone_admin");
  const [adminPassword, setAdminPassword] = useState("");

  const [queryConnectionEnabled, setQueryConnectionEnabled] = useState(true);
  const [queryUsername, setQueryUsername] = useState("pgone_reader");
  const [queryPassword, setQueryPassword] = useState("");

  const [testing, setTesting] = useState(false);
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

  function runConnectionTest() {
    setFormError("");
    const validationError = validateConnectionFields();
    if (validationError) {
      setFormError(validationError);
      return;
    }

    setTesting(true);
    const snapshotSignature = currentSignature;
    const input = {
      host: host.trim(),
      port: parsedPort,
      maintenanceDatabase: maintenanceDatabase.trim(),
      tlsMode,
      caCertRef: needsCa ? caCertRef.trim() : undefined,
      adminUsername: adminUsername.trim(),
      adminPassword,
      queryConnectionEnabled,
      queryUsername: queryConnectionEnabled ? queryUsername.trim() : undefined,
      queryPassword: queryConnectionEnabled ? queryPassword : undefined,
    };

    window.setTimeout(() => {
      const result = simulateConnectionProbe(input);
      setProbe(result);
      setTestedSignature(snapshotSignature);
      setTesting(false);
    }, 260);
  }

  function fillSamplePreset(preset: "local" | "prod-tls") {
    setFormError("");
    if (preset === "local") {
      setName((prev) => prev || "Local PostgreSQL 17");
      setHost("127.0.0.1");
      setPort("5432");
      setMaintenanceDatabase("postgres");
      setTlsMode("prefer");
      setCaCertRef("");
      setAdminUsername("postgres");
      setAdminPassword("local-dev-secret");
      setQueryConnectionEnabled(true);
      setQueryUsername("app_readonly");
      setQueryPassword("readonly-secret");
    } else {
      setName("Prod Primary · ap-northeast");
      setHost("pg-prod-01.internal");
      setPort("5432");
      setMaintenanceDatabase("postgres");
      setTlsMode("verify-full");
      setCaCertRef("/etc/pg-one/certs/internal-root-ca.pem");
      setAdminUsername("pgone_admin");
      setAdminPassword("prod-admin-scram-secret");
      setQueryConnectionEnabled(true);
      setQueryUsername("pgone_reader");
      setQueryPassword("prod-reader-scram-secret");
    }
  }

  function submit(event: FormEvent<HTMLFormElement>) {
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

    const finalProbe =
      probeIsFresh && probe
        ? probe
        : simulateConnectionProbe({
            host: host.trim(),
            port: parsedPort,
            maintenanceDatabase: maintenanceDatabase.trim(),
            tlsMode,
            caCertRef: needsCa ? caCertRef.trim() : undefined,
            adminUsername: adminUsername.trim(),
            adminPassword,
            queryConnectionEnabled,
            queryUsername: queryConnectionEnabled ? queryUsername.trim() : undefined,
            queryPassword: queryConnectionEnabled ? queryPassword : undefined,
          });

    setProbe(finalProbe);
    setTestedSignature(currentSignature);

    if (finalProbe.overall !== "ok") {
      setFormError("Connection check failed. Fix the highlighted issue below before registering this server.");
      return;
    }

    onAdd({
      name: name.trim(),
      host: host.trim(),
      port: parsedPort,
      maintenanceDatabase: maintenanceDatabase.trim(),
      tlsMode,
      caCertRef: needsCa && caCertRef.trim() ? caCertRef.trim() : undefined,
      adminUsername: adminUsername.trim(),
      hasAdminPassword: true,
      queryConnectionEnabled,
      queryUsername: queryConnectionEnabled ? queryUsername.trim() : undefined,
      hasQueryPassword: queryConnectionEnabled ? true : undefined,
      probe: finalProbe,
    });
  }

  const activeTlsDescription = TLS_MODES.find((item) => item.value === tlsMode)?.description;
  const previewEndpoint = host.trim()
    ? `${formatServerAddress({ host: host.trim(), port: Number.isInteger(parsedPort) && parsedPort > 0 ? parsedPort : 5432 })}/${maintenanceDatabase.trim() || "postgres"}`
    : "host:5432/postgres";

  return (
    <section className="w-full max-w-5xl" aria-labelledby="register-server-heading">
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
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-xs text-muted-foreground">Mock presets:</span>
          <Button type="button" variant="outline" size="sm" onClick={() => fillSamplePreset("local")}>
            Fill local dev
          </Button>
          <Button type="button" variant="outline" size="sm" onClick={() => fillSamplePreset("prod-tls")}>
            Fill TLS prod
          </Button>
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
            <div className="field">
              <Label htmlFor="tls-mode">SSL / TLS mode</Label>
              <Select
                value={tlsMode}
                onValueChange={(value) => {
                  if (value) setTlsMode(value as TlsMode);
                }}
                name="tlsMode"
              >
                <SelectTrigger id="tls-mode" aria-label="SSL / TLS mode">
                  <SelectValue placeholder="Select SSL / TLS mode">
                    {(value: TlsMode | null) => {
                      const matched = TLS_MODES.find((item) => item.value === value);
                      if (!matched) return "Select SSL / TLS mode";
                      return (
                        <span className="flex items-center gap-2 truncate">
                          <span className="font-mono font-semibold">{matched.label}</span>
                          <span className="truncate text-xs text-muted-foreground">{matched.description}</span>
                        </span>
                      );
                    }}
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {TLS_MODES.map((mode) => (
                    <SelectItem key={mode.value} value={mode.value}>
                      <span className="font-mono font-semibold">{mode.label}</span>
                      <span className="text-xs text-muted-foreground">{mode.description}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              {activeTlsDescription && <small>{activeTlsDescription}.</small>}
            </div>

            {needsCa && (
              <div className="field">
                <Label htmlFor="ca-cert-ref">Root CA certificate reference</Label>
                <Input
                  id="ca-cert-ref"
                  name="caCertRef"
                  value={caCertRef}
                  onChange={(e) => setCaCertRef(e.target.value)}
                  placeholder="/etc/pg-one/certs/root-ca.pem"
                  className="font-mono"
                />
                <small>Mounted CA bundle path or deployment secret reference used to verify the server certificate.</small>
              </div>
            )}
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
                <legend className="text-base font-semibold">Read-only query connection</legend>
                <p className="mt-1 text-xs text-muted-foreground">
                  Isolated low-privilege role used exclusively for the SQL workbench and table data preview.
                </p>
              </div>
              <Label htmlFor="configure-query-now" className="cursor-pointer">
                <Checkbox
                  id="configure-query-now"
                  checked={queryConnectionEnabled}
                  onCheckedChange={(checked) => setQueryConnectionEnabled(Boolean(checked))}
                />
                Configure now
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
                Skipped for now. Catalog metadata will load via the admin connection; SQL workbench and table data
                preview will stay disabled until a query role is added in Server Settings.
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
                onClick={runConnectionTest}
                disabled={testing}
              >
                {testing ? "Testing connection…" : "Test connection"}
              </Button>
              <Button className="min-h-11 px-5" type="submit" disabled={testing}>
                {probeIsFresh && probe?.overall === "ok" ? "Register server" : "Test & register server"}
              </Button>
            </div>
            <Button render={<Link to="/servers" />} variant="ghost" className="min-h-11">
              Cancel
            </Button>
          </div>
        </div>

        {/* Right Sticky Diagnostic Rail */}
        <aside
          className="rounded-lg border border-border bg-card lg:sticky lg:top-[88px]"
          aria-labelledby="probe-panel-heading"
        >
          <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-4">
            <div>
              <h2 id="probe-panel-heading" className="font-semibold">
                Connection verification
              </h2>
              <p className="mt-0.5 font-mono text-xs text-muted-foreground wrap-anywhere">{previewEndpoint}</p>
            </div>
            <ProbeBadge probe={probe} isFresh={probeIsFresh} testing={testing} />
          </div>

          {!probe ? (
            <div className="grid gap-4 px-5 py-5 text-sm">
              <p className="text-muted-foreground">
                Run <strong>Test connection</strong> before saving to inspect TCP reachability, TLS negotiation, role
                credentials, and PostgreSQL cluster identity.
              </p>
              <div className="rounded-md border border-border bg-muted/40 px-3.5 py-3 text-xs text-muted-foreground">
                <p className="font-semibold text-foreground">Tip for mock preview</p>
                <ul className="mt-1.5 list-disc space-y-1 pl-4">
                  <li>
                    Use <strong>Fill local dev</strong> or enter any password to simulate a healthy cluster probe.
                  </li>
                  <li>
                    Include <code className="font-mono">unreachable</code> in Host to preview a network timeout.
                  </li>
                  <li>
                    Choose <code className="font-mono">verify-full</code> without a CA path to preview a TLS error.
                  </li>
                  <li>
                    Enter <code className="font-mono">wrong</code> as a password to preview an authentication failure.
                  </li>
                </ul>
              </div>
            </div>
          ) : (
            <div className="grid gap-5 px-5 py-5 text-sm">
              {!probeIsFresh && (
                <p className="rounded-md border border-[#d9c99e] bg-[#fdf9ec] px-3 py-2 text-xs text-[#6e5314]">
                  Connection inputs changed since the last probe. Re-run <strong>Test connection</strong> to verify
                  updated settings.
                </p>
              )}

              {probe.errorMessage && (
                <div
                  className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-3.5 py-2.5 text-xs text-[#812231]"
                  role="status"
                >
                  <p className="font-semibold">Probe failed at {probe.errorStage?.toUpperCase()} stage</p>
                  <p className="mt-1 font-mono wrap-anywhere">{probe.errorMessage}</p>
                </div>
              )}

              {/* Probe stages */}
              <div>
                <h3 className="mb-2.5 text-xs font-semibold text-muted-foreground">Verification stages</h3>
                <ul className="grid gap-2.5">
                  <StageRow label="1. TCP network" stage={probe.stages.network} />
                  <StageRow label="2. TLS handshake" stage={probe.stages.tls} />
                  <StageRow label="3. Admin role" stage={probe.stages.adminAuth} />
                  <StageRow label="4. Query role" stage={probe.stages.queryAuth} />
                </ul>
              </div>

              {/* Cluster Identity */}
              {probe.pgVersion && (
                <div className="border-t border-border pt-4">
                  <h3 className="mb-2.5 text-xs font-semibold text-muted-foreground">Cluster identity</h3>
                  <dl className="grid grid-cols-2 gap-3 rounded-md border border-border bg-[#fbfbf9] p-3 text-xs">
                    <div>
                      <dt className="text-muted-foreground">Server version</dt>
                      <dd className="mt-0.5 font-mono font-semibold">{probe.pgVersion}</dd>
                    </div>
                    <div>
                      <dt className="text-muted-foreground">Round-trip</dt>
                      <dd className="mt-0.5 font-mono">{probe.latencyMs} ms</dd>
                    </div>
                    <div className="col-span-2">
                      <dt className="text-muted-foreground">System identifier</dt>
                      <dd className="mt-0.5 font-mono wrap-anywhere">{probe.systemIdentifier}</dd>
                    </div>
                  </dl>
                </div>
              )}

              {/* Feature Readiness */}
              <div className="border-t border-border pt-4">
                <h3 className="mb-2.5 text-xs font-semibold text-muted-foreground">Capabilities after registration</h3>
                <ul className="grid gap-2 text-xs">
                  <CapabilityItem
                    title="Catalog, roles & tickets"
                    enabled={probe.capabilities.admin.enabled}
                    detail={probe.capabilities.admin.detail}
                  />
                  <CapabilityItem
                    title="SQL workbench & data preview"
                    enabled={probe.capabilities.query.enabled}
                    detail={probe.capabilities.query.detail}
                  />
                  <CapabilityItem
                    title="pgBackRest physical backup"
                    enabled={probe.capabilities.backup.enabled}
                    detail={probe.capabilities.backup.detail}
                    pendingLabel="Setup later"
                  />
                </ul>
              </div>
            </div>
          )}
        </aside>
      </form>
    </section>
  );
}

function ProbeBadge({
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

function StageRow({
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
        <span className="text-xs font-semibold">{label}</span>
        <span className={`rounded border px-1.5 py-0.2 text-[11px] font-semibold ${current.badge}`}>
          {current.text}
        </span>
      </div>
      <p className="mt-1 font-mono text-[11px] leading-relaxed text-muted-foreground wrap-anywhere">{stage.detail}</p>
    </li>
  );
}

function CapabilityItem({
  title,
  enabled,
  detail,
  pendingLabel = "Disabled",
}: {
  title: string;
  enabled: boolean;
  detail: string;
  pendingLabel?: string;
}) {
  return (
    <li className="flex items-start justify-between gap-3 rounded-md border border-border px-3 py-2">
      <div className="min-w-0">
        <p className="font-semibold text-foreground">{title}</p>
        <p className="mt-0.5 text-[11px] text-muted-foreground">{detail}</p>
      </div>
      <span
        className={`shrink-0 rounded border px-1.5 py-0.5 text-[11px] font-medium ${
          enabled
            ? "border-[#a9d5ba] bg-[#edf8f1] text-[#1b6539]"
            : "border-border bg-muted text-muted-foreground"
        }`}
      >
        {enabled ? "Ready" : pendingLabel}
      </span>
    </li>
  );
}
