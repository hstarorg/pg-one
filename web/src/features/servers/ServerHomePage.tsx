import { useState } from "react";
import { Link } from "react-router";
import { Button } from "@/shared/ui/button";
import { formatServerAddress, simulateConnectionProbe, type MockServer, type ProbeDiagnostic } from "./mockServers";

export function ServerHomePage({ server }: { server: MockServer }) {
  const [liveProbe, setLiveProbe] = useState<ProbeDiagnostic | undefined>(server.probe);
  const [reprobing, setReprobing] = useState(false);

  const probe = liveProbe ?? server.probe;
  const endpoint = `${formatServerAddress(server)}/${server.maintenanceDatabase}`;

  function handleReprobe() {
    setReprobing(true);
    window.setTimeout(() => {
      const updated = simulateConnectionProbe({
        host: server.host,
        port: server.port,
        maintenanceDatabase: server.maintenanceDatabase,
        tlsMode: server.tlsMode,
        caCertRef: server.caCertRef,
        adminUsername: server.adminUsername,
        adminPassword: "saved-encrypted-credential",
        queryConnectionEnabled: server.queryConnectionEnabled,
        queryUsername: server.queryUsername,
        queryPassword: server.queryConnectionEnabled ? "saved-encrypted-credential" : undefined,
      });
      setLiveProbe(updated);
      setReprobing(false);
    }, 240);
  }

  return (
    <section className="w-full max-w-5xl" aria-labelledby="server-heading">
      {/* Header */}
      <div className="mb-6 flex flex-wrap items-start justify-between gap-4">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2.5">
            <h1 id="server-heading" className="text-3xl font-bold tracking-tight wrap-anywhere">
              {server.name}
            </h1>
            <span className="rounded-full border border-[#a9d5ba] bg-[#edf8f1] px-2.5 py-0.5 text-xs font-semibold text-[#1b6539]">
              Connected (mock)
            </span>
          </div>
          <p className="mt-1.5 font-mono text-sm text-muted-foreground wrap-anywhere">
            {endpoint}
            {probe?.pgVersion ? ` · ${probe.pgVersion}` : ""}
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <Button type="button" variant="outline" className="min-h-10" onClick={handleReprobe} disabled={reprobing}>
            {reprobing ? "Probing…" : "Re-test connection"}
          </Button>
          <Button render={<Link to="/servers" />} variant="outline" className="min-h-10">
            All servers
          </Button>
        </div>
      </div>

      {/* Top Health Strip */}
      <div className="mb-6 grid gap-3 sm:grid-cols-3">
        <StatusCard
          title="Database connection"
          badge="Healthy"
          tone="ok"
          detail={
            probe
              ? `${probe.pgVersion ?? "PostgreSQL"} · ${probe.latencyMs} ms round-trip`
              : `TCP ${formatServerAddress(server)}`
          }
        />
        <StatusCard
          title="Query role isolation"
          badge={server.queryConnectionEnabled && server.queryUsername ? "Isolated" : "Not configured"}
          tone={server.queryConnectionEnabled && server.queryUsername ? "ok" : "warn"}
          detail={
            server.queryConnectionEnabled && server.queryUsername
              ? `Read-only sessions run as "${server.queryUsername}"`
              : "Catalog loads via admin role; SQL workbench awaits query role"
          }
        />
        <StatusCard
          title="WAL & pgBackRest backup"
          badge="Pending setup"
          tone="neutral"
          detail="Stanza and repository not bound yet"
        />
      </div>

      <div className="grid gap-6 lg:grid-cols-[1.2fr_1fr]">
        {/* Endpoint & Identity */}
        <section className="rounded-lg border border-border bg-card" aria-labelledby="connection-heading">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-5 py-4">
            <h2 id="connection-heading" className="font-semibold">
              Cluster endpoint &amp; transport
            </h2>
            {probe?.checkedAt && (
              <span className="text-xs text-muted-foreground">
                Last probed {new Date(probe.checkedAt).toLocaleTimeString()}
              </span>
            )}
          </div>
          <dl className="grid gap-4 px-5 py-5 text-sm sm:grid-cols-2">
            <div className="min-w-0">
              <dt className="text-xs text-muted-foreground">Host</dt>
              <dd className="mt-1 font-mono font-medium wrap-anywhere">{server.host}</dd>
            </div>
            <div>
              <dt className="text-xs text-muted-foreground">Port</dt>
              <dd className="mt-1 font-mono font-medium">{server.port}</dd>
            </div>
            <div>
              <dt className="text-xs text-muted-foreground">Maintenance database</dt>
              <dd className="mt-1 font-mono font-medium">{server.maintenanceDatabase}</dd>
            </div>
            <div>
              <dt className="text-xs text-muted-foreground">TLS policy</dt>
              <dd className="mt-1 font-mono font-medium">
                {server.tlsMode}
                {server.caCertRef ? " (custom CA)" : ""}
              </dd>
            </div>
            {server.caCertRef && (
              <div className="col-span-full min-w-0">
                <dt className="text-xs text-muted-foreground">CA certificate reference</dt>
                <dd className="mt-1 font-mono text-xs wrap-anywhere">{server.caCertRef}</dd>
              </div>
            )}
            {probe?.systemIdentifier && (
              <div className="col-span-full border-t border-border pt-3">
                <dt className="text-xs text-muted-foreground">PostgreSQL system identifier</dt>
                <dd className="mt-1 font-mono text-xs wrap-anywhere">{probe.systemIdentifier}</dd>
              </div>
            )}
          </dl>
        </section>

        {/* Connection Roles */}
        <section className="rounded-lg border border-border bg-card" aria-labelledby="roles-heading">
          <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-4">
            <h2 id="roles-heading" className="font-semibold">
              Registered connection pools
            </h2>
            <span className="text-xs text-muted-foreground">Credentials redacted</span>
          </div>

          <div className="grid gap-3.5 px-5 py-5 text-sm">
            <div className="rounded-md border border-border bg-[#fbfbf9] p-3.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-semibold">Admin connection</span>
                <span className="rounded border border-[#a9d5ba] bg-[#edf8f1] px-2 py-0.5 text-[11px] font-medium text-[#1b6539]">
                  Active
                </span>
              </div>
              <p className="mt-1.5 font-mono text-sm font-semibold">{server.adminUsername}</p>
              <p className="mt-1 text-xs text-muted-foreground">
                Password stored (masked) · Handles catalog discovery, database/role management, and DDL/DML tickets.
              </p>
            </div>

            <div className="rounded-md border border-border bg-[#fbfbf9] p-3.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-semibold">Read-only query connection</span>
                {server.queryConnectionEnabled && server.queryUsername ? (
                  <span className="rounded border border-[#a9d5ba] bg-[#edf8f1] px-2 py-0.5 text-[11px] font-medium text-[#1b6539]">
                    Active
                  </span>
                ) : (
                  <span className="rounded border border-[#d9c99e] bg-[#fdf9ec] px-2 py-0.5 text-[11px] font-medium text-[#6e5314]">
                    Unconfigured
                  </span>
                )}
              </div>
              {server.queryConnectionEnabled && server.queryUsername ? (
                <>
                  <p className="mt-1.5 font-mono text-sm font-semibold">{server.queryUsername}</p>
                  <p className="mt-1 text-xs text-muted-foreground">
                    Password stored (masked) · Enforces <code className="font-mono">READ ONLY</code> transactions for
                    SQL workbench and table data preview.
                  </p>
                </>
              ) : (
                <p className="mt-1.5 text-xs text-muted-foreground">
                  No dedicated query role configured yet. SQL workbench and table data preview remain disabled until a
                  read-only role is bound.
                </p>
              )}
            </div>
          </div>
        </section>
      </div>
    </section>
  );
}

function StatusCard({
  title,
  badge,
  tone,
  detail,
}: {
  title: string;
  badge: string;
  tone: "ok" | "warn" | "neutral";
  detail: string;
}) {
  const badgeClasses = {
    ok: "border-[#a9d5ba] bg-[#edf8f1] text-[#1b6539]",
    warn: "border-[#d9c99e] bg-[#fdf9ec] text-[#6e5314]",
    neutral: "border-border bg-muted text-muted-foreground",
  }[tone];

  return (
    <div className="rounded-lg border border-border bg-card px-4 py-3.5">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-semibold text-muted-foreground">{title}</span>
        <span className={`rounded border px-2 py-0.5 text-[11px] font-semibold ${badgeClasses}`}>{badge}</span>
      </div>
      <p className="mt-2 text-xs text-foreground wrap-anywhere">{detail}</p>
    </div>
  );
}
