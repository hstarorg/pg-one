import { Badge } from "@/shared/ui/badge";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { TLS_MODES, type ProbeDiagnostic, type ProbeStageStatus, type TlsMode } from "./api";

export function TlsPolicyFields({
  tlsMode,
  onTlsModeChange,
  caCertRef,
  onCaCertRefChange,
  selectId,
  caInputId,
  label,
  showDescription = false,
}: {
  tlsMode: TlsMode;
  onTlsModeChange: (mode: TlsMode) => void;
  caCertRef: string;
  onCaCertRefChange: (ref: string) => void;
  selectId: string;
  caInputId: string;
  label: string;
  showDescription?: boolean;
}) {
  const needsCa = tlsMode === "verify-ca" || tlsMode === "verify-full";
  const activeTlsDescription = TLS_MODES.find((item) => item.value === tlsMode)?.description;

  return (
    <>
      <div className="field">
        <Label htmlFor={selectId}>{label}</Label>
        <Select
          value={tlsMode}
          onValueChange={(value) => {
            if (value) onTlsModeChange(value as TlsMode);
          }}
        >
          <SelectTrigger id={selectId} aria-label={label}>
            <SelectValue placeholder={`Select ${label}`}>
              {(value: TlsMode | null) => {
                const matched = TLS_MODES.find((item) => item.value === value);
                if (!matched) return `Select ${label}`;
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
        {showDescription && activeTlsDescription && <small>{activeTlsDescription}.</small>}
      </div>

      {needsCa && (
        <div className="field">
          <Label htmlFor={caInputId}>Root CA certificate reference</Label>
          <Input
            id={caInputId}
            value={caCertRef}
            onChange={(e) => onCaCertRefChange(e.target.value)}
            placeholder="/etc/pg-one/certs/root-ca.pem"
            className="font-mono"
          />
          {showDescription && (
            <small>Mounted CA bundle path or deployment secret reference used to verify the server certificate.</small>
          )}
        </div>
      )}
    </>
  );
}

const STAGE_TONE: Record<ProbeStageStatus, { variant: "ok" | "warn" | "error" | "neutral"; text: string }> = {
  ok: { variant: "ok", text: "Pass" },
  warning: { variant: "warn", text: "Note" },
  error: { variant: "error", text: "Fail" },
  skipped: { variant: "neutral", text: "Skip" },
};

export function ConnectionProbeCard({
  endpoint,
  probe,
  isFresh,
  testing,
  mode,
  className = "",
}: {
  endpoint: string;
  probe: ProbeDiagnostic | null;
  isFresh: boolean;
  testing: boolean;
  mode: "register" | "settings";
  className?: string;
}) {
  const headingId = `${mode}-probe-heading`;
  const badge = testing ? (
    <Badge variant="neutral">Probing…</Badge>
  ) : !probe ? (
    <Badge variant="neutral">Not tested</Badge>
  ) : !isFresh ? (
    <Badge variant="warn">Modified</Badge>
  ) : probe.overall === "ok" ? (
    <Badge variant="ok">Verified</Badge>
  ) : (
    <Badge variant="error">Failed</Badge>
  );

  return (
    <section className={`rounded-lg border border-border bg-card ${className}`} aria-labelledby={headingId}>
      <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-4">
        <div>
          <h2 id={headingId} className="font-semibold">
            Connection verification
          </h2>
          <p className="mt-0.5 font-mono text-xs text-muted-foreground wrap-anywhere">{endpoint}</p>
        </div>
        {badge}
      </div>

      {!probe ? (
        mode === "register" ? (
          <div className="grid gap-4 px-5 py-5 text-sm">
            <p className="text-muted-foreground">
              Run <strong>Test connection</strong> before saving to inspect TCP reachability, TLS negotiation, role
              credentials, and PostgreSQL cluster identity.
            </p>
            <div className="rounded-md border border-border bg-muted/40 px-3.5 py-3 text-xs text-muted-foreground">
              <p className="font-semibold text-foreground">Verification checks</p>
              <ul className="mt-1.5 list-disc space-y-1 pl-4">
                <li>TCP socket reachability &amp; round-trip latency</li>
                <li>TLS handshake &amp; server certificate CA chain</li>
                <li>Admin role privileges on maintenance database</li>
                <li>Isolated <code className="font-mono">READ ONLY</code> session check for query role</li>
              </ul>
            </div>
          </div>
        ) : (
          <div className="px-5 py-4 text-xs text-muted-foreground">
            Click <strong>Test connection</strong> to verify your updated TLS policy or rotated role credentials against
            PostgreSQL before saving. Leaving a password field blank tests using the encrypted stored secret.
          </div>
        )
      ) : (
        <div className="grid gap-4 px-5 py-4 text-xs">
          {!isFresh && (
            <p className="rounded-md border border-[#d9c99e] bg-[#fdf9ec] px-3 py-2 text-[#6e5314]">
              Connection settings changed since the last check. Click <strong>Test connection</strong> to verify before
              saving.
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
            {[
              { label: "1. TCP network", stage: probe.stages.network },
              { label: "2. TLS handshake", stage: probe.stages.tls },
              { label: "3. Admin role", stage: probe.stages.adminAuth },
              { label: "4. Query role", stage: probe.stages.queryAuth },
            ].map(({ label, stage }) => {
              const tone = STAGE_TONE[stage.status];
              return (
                <li key={label} className="rounded-md border border-border px-3 py-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-semibold">{label}</span>
                    <Badge variant={tone.variant}>{tone.text}</Badge>
                  </div>
                  <p className="mt-1 font-mono text-[11px] leading-relaxed text-muted-foreground wrap-anywhere">
                    {stage.detail}
                  </p>
                </li>
              );
            })}
          </ul>

          {probe.pgVersion && (
            <dl className="grid grid-cols-2 gap-2.5 rounded-md border border-border bg-[#fbfbf9] p-3">
              <div>
                <dt className="text-muted-foreground">Server version</dt>
                <dd className="mt-0.5 font-mono font-semibold">{probe.pgVersion}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Round-trip</dt>
                <dd className="mt-0.5 font-mono">{probe.latencyMs} ms</dd>
              </div>
              {probe.systemIdentifier && (
                <div className="col-span-2">
                  <dt className="text-muted-foreground">System identifier</dt>
                  <dd className="mt-0.5 font-mono wrap-anywhere">{probe.systemIdentifier}</dd>
                </div>
              )}
            </dl>
          )}

          {mode === "register" && (
            <div className="border-t border-border pt-3.5">
              <h3 className="mb-2 text-xs font-semibold text-muted-foreground">Capabilities after registration</h3>
              <ul className="grid gap-2">
                {[
                  { title: "Catalog, roles & tickets", cap: probe.capabilities.admin, pending: "Disabled" },
                  { title: "SQL workbench & data preview", cap: probe.capabilities.query, pending: "Disabled" },
                  { title: "pgBackRest physical backup", cap: probe.capabilities.backup, pending: "Setup later" },
                ].map(({ title, cap, pending }) => (
                  <li key={title} className="flex items-start justify-between gap-3 rounded-md border border-border px-3 py-2">
                    <div className="min-w-0">
                      <p className="font-semibold text-foreground">{title}</p>
                      <p className="mt-0.5 text-[11px] text-muted-foreground">{cap.detail}</p>
                    </div>
                    <Badge variant={cap.enabled ? "ok" : "neutral"}>{cap.enabled ? "Ready" : pending}</Badge>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
