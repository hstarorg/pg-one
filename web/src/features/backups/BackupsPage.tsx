import { useState, type FormEvent } from "react";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import type { MockServer } from "../servers/mockServers";
import { useMockWorkspace, type MockBackupSet } from "../workspace/mockWorkspace";

export function BackupsPage({ server }: { server: MockServer }) {
  const { getWorkspace, triggerManualBackup, updateBackupRepo, recordRestoreDrill } = useMockWorkspace();
  const ws = getWorkspace(server);
  const repo = ws.backupRepo;

  const [runningType, setRunningType] = useState<"full" | "diff" | null>(null);
  const [configOpen, setConfigOpen] = useState(false);
  const [repoKind, setRepoKind] = useState<"disk" | "s3">(repo.kind);
  const [pathOrBucket, setPathOrBucket] = useState(repo.pathOrBucket);
  const [region, setRegion] = useState(repo.region ?? "ap-northeast-1");
  const [prefix, setPrefix] = useState(repo.prefix ?? `/pgbackrest/${repo.stanza}`);
  const [retentionFull, setRetentionFull] = useState(String(repo.retentionFull));
  const [scheduleEnabled, setScheduleEnabled] = useState(repo.scheduleEnabled);
  const [localTime, setLocalTime] = useState(repo.localTime);
  const [timezone, setTimezone] = useState(repo.timezone);

  const [guideSet, setGuideSet] = useState<MockBackupSet | null>(null);
  const [drillNotes, setDrillNotes] = useState("");

  function handleManualRun(type: "full" | "diff") {
    setRunningType(type);
    window.setTimeout(() => {
      triggerManualBackup(server, type);
      setRunningType(null);
    }, 320);
  }

  function handleSaveConfig(e: FormEvent) {
    e.preventDefault();
    updateBackupRepo(server, {
      kind: repoKind,
      pathOrBucket: pathOrBucket.trim(),
      region: repoKind === "s3" ? region.trim() : undefined,
      prefix: repoKind === "s3" ? prefix.trim() : undefined,
      retentionFull: Math.max(1, Number(retentionFull) || 2),
      scheduleEnabled,
      localTime,
      timezone,
    });
    setConfigOpen(false);
  }

  function handleSaveDrill(e: FormEvent) {
    e.preventDefault();
    if (!guideSet || !drillNotes.trim()) return;
    recordRestoreDrill(server, guideSet.id, drillNotes.trim());
    setDrillNotes("");
    setGuideSet(null);
  }

  const pgMajor = server.probe?.pgVersion?.match(/\d+/)?.[0] ?? "17";

  return (
    <section className="w-full min-w-0" aria-labelledby="backups-heading">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 id="backups-heading" className="text-3xl font-bold tracking-tight">
            pgBackRest physical backups
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            Cluster-level physical backups &amp; WAL archive verification for <strong>{server.name}</strong> (stanza{" "}
            <code className="font-mono text-xs">{repo.stanza}</code>).
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" variant="outline" className="min-h-10" onClick={() => setConfigOpen(true)}>
            Repository &amp; schedule
          </Button>
          <Button
            type="button"
            variant="outline"
            className="min-h-10"
            disabled={runningType !== null}
            onClick={() => handleManualRun("diff")}
          >
            {runningType === "diff" ? "Running Diff…" : "Run Differential"}
          </Button>
          <Button
            type="button"
            className="min-h-10"
            disabled={runningType !== null}
            onClick={() => handleManualRun("full")}
          >
            {runningType === "full" ? "Running Full…" : "Run Full backup"}
          </Button>
        </div>
      </div>

      {/* 3 Distinct Readiness Postures per PRD 8.3 */}
      <div className="mb-6 grid gap-3 sm:grid-cols-3">
        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold text-muted-foreground">1. Repository &amp; WAL check</span>
            <Badge variant="ok">Repository readable</Badge>
          </div>
          <p className="mt-2 font-mono text-xs">
            {repo.kind === "s3" ? `s3://${repo.pathOrBucket}${repo.prefix ?? ""}` : repo.pathOrBucket}
          </p>
          <p className="mt-1 text-xs text-muted-foreground">
            Retention: {repo.retentionFull} full chains · WAL archive stream healthy
          </p>
        </div>

        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold text-muted-foreground">2. Schedule</span>
            <Badge variant={repo.scheduleEnabled ? "ok" : "neutral"}>
              {repo.scheduleEnabled ? "Active" : "Paused"}
            </Badge>
          </div>
          <p className="mt-2 font-mono text-xs">
            Full: {repo.fullDay} · Diff: {repo.diffDays} @ {repo.localTime}
          </p>
          <p className="mt-1 text-xs text-muted-foreground">Timezone: {repo.timezone} · Serial per server</p>
        </div>

        <div className="rounded-lg border border-border bg-card p-4">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold text-muted-foreground">3. Isolated restore drill</span>
            {ws.backupSets.some((s) => s.verifiedDrillAt) ? (
              <Badge variant="ok">Restore verified</Badge>
            ) : (
              <Badge variant="warn">Unverified</Badge>
            )}
          </div>
          <p className="mt-2 text-xs text-foreground">
            {ws.backupSets.find((s) => s.verifiedDrillAt)?.verifiedDrillNotes ??
              "Open any backup set to view isolated restore guide and record drill outcome."}
          </p>
        </div>
      </div>

      <div className="grid gap-6 lg:grid-cols-[1.35fr_1fr]">
        {/* Backup Sets (What exists in the repository now) */}
        <section className="rounded-lg border border-border bg-card" aria-labelledby="sets-heading">
          <div className="flex items-center justify-between border-b border-border px-5 py-3.5">
            <div>
              <h2 id="sets-heading" className="font-semibold">
                Available backup sets ({ws.backupSets.length})
              </h2>
              <p className="text-xs text-muted-foreground">
                Observed from structured <code className="font-mono">pgbackrest info --output=json</code>
              </p>
            </div>
          </div>

          <ul className="divide-y divide-border">
            {ws.backupSets.map((set) => (
              <li key={set.id} className="px-5 py-4">
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-xs font-bold">{set.label}</span>
                      <Badge variant={set.type === "full" ? "default" : "mono"}>{set.type.toUpperCase()}</Badge>
                      <Badge variant="ok">Backup generated</Badge>
                      {set.verifiedDrillAt && <Badge variant="ok">Restore verified</Badge>}
                    </div>
                    <p className="mt-1.5 text-xs text-muted-foreground">
                      Size: <span className="font-mono text-foreground">{set.sizeLabel}</span> · WAL:{" "}
                      <span className="font-mono">{set.walStart.slice(-8)}…{set.walStop.slice(-8)}</span>
                      {set.parentLabel ? ` · Base: ${set.parentLabel}` : ""}
                    </p>
                    {set.verifiedDrillNotes && (
                      <p className="mt-1 text-xs text-[#1b6539]">Drill note: {set.verifiedDrillNotes}</p>
                    )}
                  </div>
                  <Button type="button" variant="outline" size="xs" onClick={() => setGuideSet(set)}>
                    Restore guide &amp; drill
                  </Button>
                </div>
              </li>
            ))}
          </ul>
        </section>

        {/* Backup Run Tasks (What happened during each execution) */}
        <section className="rounded-lg border border-border bg-card" aria-labelledby="runs-heading">
          <div className="border-b border-border px-5 py-3.5">
            <h2 id="runs-heading" className="font-semibold">
              Execution history ({ws.backupRuns.length})
            </h2>
            <p className="text-xs text-muted-foreground">Manual and scheduled job runs</p>
          </div>
          <ul className="divide-y divide-border text-xs">
            {ws.backupRuns.map((run) => (
              <li key={run.id} className="px-5 py-3.5">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <Badge variant="ok">{run.status}</Badge>
                    <span className="font-mono font-semibold">{run.actualType.toUpperCase()}</span>
                    <span className="text-muted-foreground">({run.source})</span>
                  </div>
                  <span className="font-mono text-muted-foreground">{run.durationSec}s</span>
                </div>
                <p className="mt-1 text-muted-foreground">{run.summary}</p>
                <p className="mt-0.5 font-mono text-[11px] text-muted-foreground">
                  {new Date(run.startedAt).toLocaleString()}
                </p>
              </li>
            ))}
          </ul>
        </section>
      </div>

      {/* Repository & Schedule Dialog */}
      <Dialog open={configOpen} onOpenChange={setConfigOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>pgBackRest repository &amp; schedule</DialogTitle>
            <DialogDescription className="mt-1">
              Configure persistent disk or S3 storage and weekly/daily retention schedule for stanza{" "}
              <code className="font-mono">{repo.stanza}</code>.
            </DialogDescription>
          </div>
          <form onSubmit={handleSaveConfig} className="grid gap-4">
            <div className="field">
              <Label htmlFor="repo-kind">Storage backend</Label>
              <Select
                value={repoKind}
                onValueChange={(v) => {
                  if (v === "disk") {
                    setRepoKind("disk");
                    setPathOrBucket("/var/lib/pgbackrest");
                  } else if (v === "s3") {
                    setRepoKind("s3");
                    setPathOrBucket("pgone-backups-prod");
                  }
                }}
              >
                <SelectTrigger id="repo-kind">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="s3">Amazon S3 / S3-compatible bucket</SelectItem>
                  <SelectItem value="disk">Persistent local / mounted disk</SelectItem>
                </SelectContent>
              </Select>
            </div>

            {repoKind === "disk" ? (
              <div className="field">
                <Label htmlFor="repo-path">Mounted repository directory</Label>
                <Input
                  id="repo-path"
                  value={pathOrBucket}
                  onChange={(e) => setPathOrBucket(e.target.value)}
                  className="font-mono"
                  required
                />
              </div>
            ) : (
              <div className="grid gap-3 sm:grid-cols-2">
                <div className="field">
                  <Label htmlFor="repo-bucket">S3 bucket</Label>
                  <Input
                    id="repo-bucket"
                    value={pathOrBucket}
                    onChange={(e) => setPathOrBucket(e.target.value)}
                    className="font-mono"
                    required
                  />
                </div>
                <div className="field">
                  <Label htmlFor="repo-region">Region</Label>
                  <Input
                    id="repo-region"
                    value={region}
                    onChange={(e) => setRegion(e.target.value)}
                    className="font-mono"
                    required
                  />
                </div>
                <div className="field sm:col-span-2">
                  <Label htmlFor="repo-prefix">Repository path prefix</Label>
                  <Input
                    id="repo-prefix"
                    value={prefix}
                    onChange={(e) => setPrefix(e.target.value)}
                    className="font-mono"
                    required
                  />
                </div>
              </div>
            )}

            <div className="grid gap-3 sm:grid-cols-3">
              <div className="field">
                <Label htmlFor="repo-ret">Retain full backups</Label>
                <Input
                  id="repo-ret"
                  type="number"
                  min={1}
                  max={14}
                  value={retentionFull}
                  onChange={(e) => setRetentionFull(e.target.value)}
                  className="font-mono"
                />
              </div>
              <div className="field">
                <Label htmlFor="repo-time">Daily run time</Label>
                <Input
                  id="repo-time"
                  value={localTime}
                  onChange={(e) => setLocalTime(e.target.value)}
                  className="font-mono"
                />
              </div>
              <div className="field">
                <Label htmlFor="repo-tz">IANA timezone</Label>
                <Input
                  id="repo-tz"
                  value={timezone}
                  onChange={(e) => setTimezone(e.target.value)}
                  className="font-mono"
                />
              </div>
            </div>

            <Label htmlFor="sched-enabled" className="cursor-pointer text-xs">
              <Checkbox
                id="sched-enabled"
                checked={scheduleEnabled}
                onCheckedChange={(c) => setScheduleEnabled(Boolean(c))}
              />
              Enable automatic schedule (Sunday Full · Mon–Sat Differential)
            </Label>

            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
              <Button type="submit">Verify &amp; save configuration</Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* Isolated Restore Guide & Drill Recording Dialog */}
      <Dialog open={guideSet !== null} onOpenChange={(open) => !open && setGuideSet(null)}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>Isolated restore guide · {guideSet?.label}</DialogTitle>
            <DialogDescription className="mt-1">
              In-place web overwrite is intentionally disabled in P0. Follow these steps on an isolated PostgreSQL{" "}
              {pgMajor}.x host to verify recovery safely.
            </DialogDescription>
          </div>

          {guideSet && (
            <div className="grid gap-4 text-xs">
              <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono leading-relaxed">
{`# 1. Prepare clean data directory on isolated PostgreSQL ${pgMajor} instance
systemctl stop postgresql
rm -rf /var/lib/postgresql/${pgMajor}/drill/*

# 2. Restore backup set ${guideSet.label} from stanza "${repo.stanza}"
sudo -u postgres pgbackrest \\
  --stanza=${repo.stanza} \\
  --set=${guideSet.label} \\
  --pg1-path=/var/lib/postgresql/${pgMajor}/drill \\
  --type=immediate \\
  --target-action=promote \\
  restore

# 3. Start isolated instance and verify sample rows
pg_ctl -D /var/lib/postgresql/${pgMajor}/drill -o "-p 5433" start
psql -p 5433 -d commerce -c "SELECT count(*) FROM public.customers;"`}
              </pre>

              <form onSubmit={handleSaveDrill} className="grid gap-3 border-t border-border pt-3">
                <div className="field">
                  <Label htmlFor="drill-notes">Record manual restore drill result</Label>
                  <Input
                    id="drill-notes"
                    value={drillNotes}
                    onChange={(e) => setDrillNotes(e.target.value)}
                    placeholder="e.g. Restored on staging-drill:5433, verified 12,840 customer rows"
                    required
                  />
                </div>
                <div className="flex justify-end gap-2">
                  <DialogClose render={<Button type="button" variant="ghost" />}>Close</DialogClose>
                  <Button type="submit">Mark restore verified</Button>
                </div>
              </form>
            </div>
          )}
        </DialogContent>
      </Dialog>
    </section>
  );
}
