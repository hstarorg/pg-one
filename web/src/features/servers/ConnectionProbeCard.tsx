import { useTranslation } from "react-i18next";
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
  const { t } = useTranslation();
  const needsCa = tlsMode === "verify-ca" || tlsMode === "verify-full";
  const activeTlsDescription = t(`servers.tlsModes.${tlsMode}`);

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
            <SelectValue placeholder={t("servers.tlsFields.selectPlaceholder", { label })}>
              {(value: TlsMode | null) => {
                const matched = TLS_MODES.find((item) => item.value === value);
                if (!matched) return t("servers.tlsFields.selectPlaceholder", { label });
                return (
                  <span className="flex items-center gap-2 truncate">
                    <span className="font-mono font-semibold">{matched.label}</span>
                    <span className="truncate text-xs text-muted-foreground">
                      {t(`servers.tlsModes.${matched.value}`)}
                    </span>
                  </span>
                );
              }}
            </SelectValue>
          </SelectTrigger>
          <SelectContent>
            {TLS_MODES.map((mode) => (
              <SelectItem key={mode.value} value={mode.value}>
                <span className="font-mono font-semibold">{mode.label}</span>
                <span className="text-xs text-muted-foreground">{t(`servers.tlsModes.${mode.value}`)}</span>
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        {showDescription && activeTlsDescription && <small>{activeTlsDescription}.</small>}
      </div>

      {needsCa && (
        <div className="field">
          <Label htmlFor={caInputId}>{t("servers.tlsFields.caCertLabel")}</Label>
          <Input
            id={caInputId}
            value={caCertRef}
            onChange={(e) => onCaCertRefChange(e.target.value)}
            placeholder="/etc/pg-one/certs/root-ca.pem"
            className="font-mono"
          />
          {showDescription && <small>{t("servers.tlsFields.caCertHelp")}</small>}
        </div>
      )}
    </>
  );
}

const STAGE_TONE: Record<
  ProbeStageStatus,
  { variant: "ok" | "warn" | "error" | "neutral"; textKey: "servers.probe.stagePass" | "servers.probe.stageNote" | "servers.probe.stageFail" | "servers.probe.stageSkip" }
> = {
  ok: { variant: "ok", textKey: "servers.probe.stagePass" },
  warning: { variant: "warn", textKey: "servers.probe.stageNote" },
  error: { variant: "error", textKey: "servers.probe.stageFail" },
  skipped: { variant: "neutral", textKey: "servers.probe.stageSkip" },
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
  const { t } = useTranslation();
  const headingId = `${mode}-probe-heading`;
  const badge = testing ? (
    <Badge variant="neutral">{t("servers.probe.probing")}</Badge>
  ) : !probe ? (
    <Badge variant="neutral">{t("servers.probe.notTested")}</Badge>
  ) : !isFresh ? (
    <Badge variant="warn">{t("servers.probe.modified")}</Badge>
  ) : probe.overall === "ok" ? (
    <Badge variant="ok">{t("servers.probe.verified")}</Badge>
  ) : (
    <Badge variant="error">{t("servers.probe.failed")}</Badge>
  );

  return (
    <section className={`rounded-lg border border-border bg-card ${className}`} aria-labelledby={headingId}>
      <div className="flex items-center justify-between gap-2 border-b border-border px-5 py-4">
        <div>
          <h2 id={headingId} className="font-semibold">
            {t("servers.probe.title")}
          </h2>
          <p className="mt-0.5 font-mono text-xs text-muted-foreground wrap-anywhere">{endpoint}</p>
        </div>
        {badge}
      </div>

      {!probe ? (
        mode === "register" ? (
          <div className="grid gap-4 px-5 py-5 text-sm">
            <p className="text-muted-foreground">
              {t("servers.probe.registerIntroPrefix")}
              <strong>{t("servers.probe.registerIntroAction")}</strong>
              {t("servers.probe.registerIntroSuffix")}
            </p>
            <div className="rounded-md border border-border bg-muted/40 px-3.5 py-3 text-xs text-muted-foreground">
              <p className="font-semibold text-foreground">{t("servers.probe.checksTitle")}</p>
              <ul className="mt-1.5 list-disc space-y-1 pl-4">
                <li>{t("servers.probe.checkNetwork")}</li>
                <li>{t("servers.probe.checkTls")}</li>
                <li>{t("servers.probe.checkAdmin")}</li>
                <li>
                  {t("servers.probe.checkQueryPrefix")}
                  <code className="font-mono">READ ONLY</code>
                  {t("servers.probe.checkQuerySuffix")}
                </li>
              </ul>
            </div>
          </div>
        ) : (
          <div className="px-5 py-4 text-xs text-muted-foreground">
            {t("servers.probe.settingsIntroPrefix")}
            <strong>{t("servers.probe.settingsIntroAction")}</strong>
            {t("servers.probe.settingsIntroSuffix")}
          </div>
        )
      ) : (
        <div className="grid gap-4 px-5 py-4 text-xs">
          {!isFresh && (
            <p className="rounded-md border border-[#d9c99e] bg-[#fdf9ec] px-3 py-2 text-[#6e5314]">
              {t("servers.probe.staleNoticePrefix")}
              <strong>{t("servers.probe.staleNoticeAction")}</strong>
              {t("servers.probe.staleNoticeSuffix")}
            </p>
          )}

          {probe.errorMessage && (
            <div
              className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-3.5 py-2.5 text-[#812231]"
              role="status"
            >
              <p className="font-semibold">
                {t("servers.probe.failedAtStage", { stage: probe.errorStage?.toUpperCase() ?? "" })}
              </p>
              <p className="mt-1 font-mono wrap-anywhere">{probe.errorMessage}</p>
            </div>
          )}

          <ul className="grid gap-2">
            {[
              { label: t("servers.probe.stageNetwork"), stage: probe.stages.network },
              { label: t("servers.probe.stageTls"), stage: probe.stages.tls },
              { label: t("servers.probe.stageAdmin"), stage: probe.stages.adminAuth },
              { label: t("servers.probe.stageQuery"), stage: probe.stages.queryAuth },
            ].map(({ label, stage }) => {
              const tone = STAGE_TONE[stage.status];
              return (
                <li key={label} className="rounded-md border border-border px-3 py-2">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-semibold">{label}</span>
                    <Badge variant={tone.variant}>{t(tone.textKey)}</Badge>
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
                <dt className="text-muted-foreground">{t("servers.probe.serverVersion")}</dt>
                <dd className="mt-0.5 font-mono font-semibold">{probe.pgVersion}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">{t("servers.probe.roundTrip")}</dt>
                <dd className="mt-0.5 font-mono">{t("servers.probe.latencyMs", { ms: probe.latencyMs })}</dd>
              </div>
              {probe.systemIdentifier && (
                <div className="col-span-2">
                  <dt className="text-muted-foreground">{t("servers.probe.systemIdentifier")}</dt>
                  <dd className="mt-0.5 font-mono wrap-anywhere">{probe.systemIdentifier}</dd>
                </div>
              )}
            </dl>
          )}

          {mode === "register" && (
            <div className="border-t border-border pt-3.5">
              <h3 className="mb-2 text-xs font-semibold text-muted-foreground">
                {t("servers.probe.capabilitiesTitle")}
              </h3>
              <ul className="grid gap-2">
                {[
                  { title: t("servers.probe.capAdmin"), cap: probe.capabilities.admin, pending: t("servers.probe.capDisabled") },
                  { title: t("servers.probe.capQuery"), cap: probe.capabilities.query, pending: t("servers.probe.capDisabled") },
                  { title: t("servers.probe.capBackup"), cap: probe.capabilities.backup, pending: t("servers.probe.capSetupLater") },
                ].map(({ title, cap, pending }) => (
                  <li key={title} className="flex items-start justify-between gap-3 rounded-md border border-border px-3 py-2">
                    <div className="min-w-0">
                      <p className="font-semibold text-foreground">{title}</p>
                      <p className="mt-0.5 text-[11px] text-muted-foreground">{cap.detail}</p>
                    </div>
                    <Badge variant={cap.enabled ? "ok" : "neutral"}>
                      {cap.enabled ? t("servers.probe.capReady") : pending}
                    </Badge>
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
