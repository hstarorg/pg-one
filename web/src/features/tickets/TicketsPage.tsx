import { useEffect, useMemo, useState, type FormEvent } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/shared/ui/tabs";
import { Textarea } from "@/shared/ui/textarea";
import { TicketStatusBadge } from "../servers/ServerHomePage";
import { serverPath, type MockServer } from "../servers/mockServers";
import {
  useMockWorkspace,
  type MockRelation,
  type SqlReviewFinding,
  type TicketExecutionTiming,
  type TicketTransactionMode,
} from "../workspace/mockWorkspace";

function runSqlReviewEngine(
  sqlText: string,
  kind: "DDL" | "DML",
  txMode: TicketTransactionMode,
  knownRelations: MockRelation[]
): SqlReviewFinding[] {
  const findings: SqlReviewFinding[] = [];
  const cleaned = sqlText.replace(/--.*$/gm, "").trim();
  if (!cleaned) return findings;

  const statements = cleaned
    .split(";")
    .map((s) => s.trim())
    .filter(Boolean);

  // Rule 1: Explicit transaction control forbidden
  if (/\b(BEGIN|COMMIT|ROLLBACK|START\s+TRANSACTION)\b/i.test(cleaned)) {
    findings.push({
      ruleId: "pg.statement.no-explicit-tx",
      level: "error",
      title: "Explicit transaction control is prohibited",
      detail:
        "PGOne manages transaction boundaries automatically based on the selected Transaction Mode. Remove BEGIN / COMMIT / ROLLBACK.",
    });
  }

  // Rule 2: Cluster-level CREATE/DROP DATABASE belongs to admin actions
  if (/\b(CREATE|DROP)\s+DATABASE\b/i.test(cleaned)) {
    findings.push({
      ruleId: "pg.cluster.no-database-ddl",
      level: "error",
      title: "Cluster database lifecycle statement blocked",
      detail: "Use Databases → Create database for cluster-level operations.",
    });
  }

  // Rule 3: CONCURRENTLY inside Single Transaction mode fails in PostgreSQL
  if (/\bCONCURRENTLY\b/i.test(cleaned) && txMode === "single_tx") {
    findings.push({
      ruleId: "pg.ddl.concurrently-requires-autocommit",
      level: "error",
      title: "CONCURRENTLY cannot run inside a transaction block",
      detail:
        'PostgreSQL rejects CREATE/DROP INDEX CONCURRENTLY inside BEGIN…COMMIT. Switch Transaction Mode on the right panel to "Autocommit per statement".',
    });
  }

  statements.forEach((stmt, idx) => {
    const stmtNo = idx + 1;

    // Rule 4: Category mismatch advisory
    const isDdlStmt = /^(CREATE|ALTER|DROP|TRUNCATE|COMMENT|RENAME)\b/i.test(stmt);
    const isDmlStmt = /^(INSERT|UPDATE|DELETE|MERGE)\b/i.test(stmt);
    if (kind === "DML" && isDdlStmt) {
      findings.push({
        ruleId: "pg.ticket.kind-mismatch",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo} looks like DDL inside a DML ticket`,
        detail: "Consider switching Change Type to Schema Migration (DDL) so schema diff & index rules apply.",
      });
    } else if (kind === "DDL" && isDmlStmt) {
      findings.push({
        ruleId: "pg.ticket.kind-mismatch",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo} modifies row data inside a DDL ticket`,
        detail: "Mixing DDL and DML in one migration holds table locks longer; split into a separate DML ticket if possible.",
      });
    }

    // Rule 5: Unscoped UPDATE / DELETE without WHERE
    if (/^(UPDATE|DELETE)\b/i.test(stmt) && !/\bWHERE\b/i.test(stmt)) {
      findings.push({
        ruleId: "pg.dml.require-where",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: UPDATE/DELETE without WHERE clause`,
        detail: "Will modify or delete every row in the target table. Explicit risk confirmation is required.",
      });
    }

    // Rule 6: Destructive DROP / TRUNCATE
    if (/\b(DROP\s+(TABLE|SCHEMA|COLUMN|INDEX|VIEW)|TRUNCATE)\b/i.test(stmt)) {
      findings.push({
        ruleId: "pg.ddl.destructive-operation",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: Destructive DROP / TRUNCATE detected`,
        detail: "Irreversible metadata or table data removal. Ensure Rollback SQL or a verified pgBackRest backup exists.",
      });
    }

    // Rule 7: Non-concurrent CREATE INDEX on existing table advisory
    if (/^CREATE\s+(?:UNIQUE\s+)?INDEX\b/i.test(stmt) && !/\bCONCURRENTLY\b/i.test(stmt)) {
      findings.push({
        ruleId: "pg.ddl.prefer-index-concurrently",
        level: "info",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: Standard CREATE INDEX blocks writes (SHARE lock)`,
        detail: "On busy production tables, consider CREATE INDEX CONCURRENTLY with Autocommit transaction mode.",
      });
    }

    // Rule 8: ADD COLUMN NOT NULL without DEFAULT check
    if (/\bALTER\s+TABLE\b[\s\S]*\bADD\s+(?:COLUMN\s+)?[a-z0-9_"]+\s+[a-z0-9_()]+\s+NOT\s+NULL\b/i.test(stmt) && !/\bDEFAULT\b/i.test(stmt)) {
      findings.push({
        ruleId: "pg.ddl.not-null-without-default",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: ADD COLUMN NOT NULL without DEFAULT`,
        detail: "Fails immediately if the target table already contains rows.",
      });
    }
  });

  // Rule 9: Check referenced table existence against catalog when recognizable
  const tableRefMatch = cleaned.match(/\b(?:UPDATE|INTO|FROM|TABLE)\s+([a-z0-9_]+)\.([a-z0-9_]+)/i);
  if (tableRefMatch && knownRelations.length > 0 && !/CREATE\s+TABLE/i.test(cleaned)) {
    const [, sch, rel] = tableRefMatch;
    const exists = knownRelations.some(
      (r) => r.schema.toLowerCase() === sch.toLowerCase() && r.name.toLowerCase() === rel.toLowerCase()
    );
    if (!exists) {
      findings.push({
        ruleId: "pg.catalog.relation-not-found",
        level: "warning",
        title: `Relation "${sch}.${rel}" not found in current catalog cache`,
        detail: "Execution may fail with SQLSTATE 42P01 unless created by an earlier statement in this ticket.",
      });
    }
  }

  return findings;
}

function suggestRollbackSql(sqlText: string): string {
  const cleaned = sqlText.replace(/--.*$/gm, "").trim();
  const createIdx = cleaned.match(/CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?([a-z0-9_."]+)/i);
  if (createIdx) {
    return `DROP INDEX IF EXISTS ${createIdx[1]};`;
  }
  const addCol = cleaned.match(/ALTER\s+TABLE\s+([a-z0-9_."]+)\s+ADD\s+(?:COLUMN\s+)?([a-z0-9_"]+)/i);
  if (addCol) {
    return `ALTER TABLE ${addCol[1]} DROP COLUMN IF EXISTS ${addCol[2]};`;
  }
  const createTbl = cleaned.match(/CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z0-9_."]+)/i);
  if (createTbl) {
    return `DROP TABLE IF EXISTS ${createTbl[1]};`;
  }
  const updateMatch = cleaned.match(/UPDATE\s+([a-z0-9_."]+)\s+SET\s+([\s\S]+?)(?:\s+WHERE\s+([\s\S]+?))?;?$/i);
  if (updateMatch) {
    const [, tbl, , wherePart] = updateMatch;
    return `-- Restore previous column values on ${tbl}\nUPDATE ${tbl}\n   SET /* column = previous_value */\n${wherePart ? ` WHERE ${wherePart.replace(/;$/, "")};` : ";"}`;
  }
  return "-- Enter compensating DDL/DML to revert this change if needed";
}

export function TicketsPage({ server, createMode = false }: { server: MockServer; createMode?: boolean }) {
  const { ticketId } = useParams();
  const navigate = useNavigate();
  const {
    getWorkspace,
    submitTicket,
    executeQueuedTicket,
    cancelQueuedTicket,
    ticketSeed,
    setTicketSeed,
  } = useMockWorkspace();
  const ws = getWorkspace(server);
  const base = serverPath(server.id);
  const userDbs = ws.databases.filter((d) => !d.isTemplate);

  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [kindFilter, setKindFilter] = useState<string>("all");

  // Bytebase-style Ticket Creation State
  const [targetDbId, setTargetDbId] = useState(userDbs[0]?.id ?? "");
  const [kind, setKind] = useState<"DDL" | "DML">("DML");
  const [title, setTitle] = useState("");
  const [reason, setReason] = useState("");
  const [sqlText, setSqlText] = useState("UPDATE public.customers\n   SET plan = 'pro'\n WHERE id = 1004;");
  const [rollbackSql, setRollbackSql] = useState(
    "UPDATE public.customers\n   SET plan = 'starter'\n WHERE id = 1004;"
  );
  const [sqlTab, setSqlTab] = useState("forward");
  const [parentTicketNumber, setParentTicketNumber] = useState<number | undefined>(undefined);

  // Bytebase Rollout & Safety Configuration
  const [timing, setTiming] = useState<TicketExecutionTiming>("immediate");
  const [scheduledAt, setScheduledAt] = useState("2026-12-10T02:30");
  const [transactionMode, setTransactionMode] = useState<TicketTransactionMode>("single_tx");
  const [statementTimeoutSec, setStatementTimeoutSec] = useState("300");
  const [lockTimeoutSec, setLockTimeoutSec] = useState("5");
  const [enablePriorBackup, setEnablePriorBackup] = useState(true);

  const [reviewChecked, setReviewChecked] = useState(false);
  const [riskConfirmed, setRiskConfirmed] = useState(false);
  const [formError, setFormError] = useState("");

  useEffect(() => {
    if (ticketSeed) {
      if (ticketSeed.databaseId) setTargetDbId(ticketSeed.databaseId);
      if (ticketSeed.kind) {
        setKind(ticketSeed.kind);
        setEnablePriorBackup(ticketSeed.kind === "DML");
      }
      if (ticketSeed.title) setTitle(ticketSeed.title);
      if (ticketSeed.reason) setReason(ticketSeed.reason);
      if (ticketSeed.sqlText) {
        setSqlText(ticketSeed.sqlText);
        setRollbackSql(ticketSeed.rollbackSql ?? suggestRollbackSql(ticketSeed.sqlText));
      }
      if (ticketSeed.parentTicketNumber) setParentTicketNumber(ticketSeed.parentTicketNumber);
      if (ticketSeed.config?.transactionMode) setTransactionMode(ticketSeed.config.transactionMode);
      if (ticketSeed.config?.timing) setTiming(ticketSeed.config.timing);
      setTicketSeed(null);
    }
  }, [ticketSeed, setTicketSeed]);

  const targetDb = userDbs.find((d) => d.id === targetDbId) ?? userDbs[0];
  const dbRelations = useMemo(
    () => ws.relations.filter((r) => r.databaseId === targetDb?.id),
    [ws.relations, targetDb?.id]
  );

  const findings = useMemo(
    () => runSqlReviewEngine(sqlText, kind, transactionMode, dbRelations),
    [sqlText, kind, transactionMode, dbRelations]
  );
  const blockingErrors = findings.filter((f) => f.level === "error");
  const warnings = findings.filter((f) => f.level === "warning");
  const infos = findings.filter((f) => f.level === "info");

  const statementCount = useMemo(
    () =>
      sqlText
        .replace(/--.*$/gm, "")
        .split(";")
        .map((s) => s.trim())
        .filter(Boolean).length,
    [sqlText]
  );

  const selectedTicket = ticketId ? ws.tickets.find((t) => t.id === ticketId) : undefined;

  function applyKindPreset(nextKind: "DDL" | "DML") {
    setKind(nextKind);
    setEnablePriorBackup(nextKind === "DML");
  }

  function handleSubmit(e: FormEvent, asDraft = false) {
    e.preventDefault();
    setFormError("");
    setReviewChecked(true);

    if (!title.trim()) {
      setFormError("Enter a concise ticket title.");
      return;
    }
    if (!reason.trim()) {
      setFormError("Enter the business or incident reason for audit traceability.");
      return;
    }
    if (!sqlText.trim()) {
      setFormError("Enter at least one SQL statement to execute.");
      return;
    }
    if (!asDraft && blockingErrors.length > 0) {
      setFormError(
        `SQL Review blocked submission (${blockingErrors.length} error): ${blockingErrors[0].title}. Fix the policy error before creating rollout.`
      );
      return;
    }
    if (!asDraft && timing === "scheduled" && !scheduledAt.trim()) {
      setFormError("Specify a scheduled execution window.");
      return;
    }
    if (!asDraft && warnings.length > 0 && !riskConfirmed) {
      setFormError("Acknowledge the SQL Review warnings before submitting this rollout.");
      return;
    }

    const created = submitTicket(server, {
      databaseId: targetDb.id,
      kind,
      title: title.trim(),
      reason: reason.trim(),
      sqlText: sqlText.trim(),
      rollbackSql,
      reviewFindings: findings,
      parentTicketNumber,
      config: {
        timing,
        scheduledAt: timing === "scheduled" ? scheduledAt : undefined,
        transactionMode,
        statementTimeoutSec: Math.max(5, Number(statementTimeoutSec) || 300),
        lockTimeoutSec: Math.max(1, Number(lockTimeoutSec) || 5),
        enablePriorBackup: kind === "DML" ? enablePriorBackup : false,
        skipSqlReviewWarnings: warnings.length > 0 && riskConfirmed,
      },
      asDraft,
    });
    setRiskConfirmed(false);
    setParentTicketNumber(undefined);
    navigate(`${base}/tickets/${created.id}`);
  }

  // ============================================================================
  // VIEW A: Bytebase-inspired Ticket Creation & Configuration Screen
  // ============================================================================
  if (createMode) {
    const primaryCtaLabel =
      timing === "immediate"
        ? "Create & rollout now"
        : timing === "scheduled"
          ? "Create & schedule rollout"
          : "Create & stage manual rollout";

    return (
      <section className="w-full min-w-0" aria-labelledby="new-ticket-heading">
        <div className="mb-5 flex flex-wrap items-end justify-between gap-4">
          <div>
            <div className="mb-1.5 flex items-center gap-2 text-sm text-muted-foreground">
              <Link to={`${base}/tickets`} className="text-link">
                Tickets
              </Link>
              <span>/</span>
              <span>Create change ticket</span>
              {parentTicketNumber && <Badge variant="warn">Rollback for #{parentTicketNumber}</Badge>}
            </div>
            <h1 id="new-ticket-heading" className="text-3xl font-bold tracking-tight">
              Create database change ticket
            </h1>
            <p className="mt-1 text-sm text-muted-foreground">
              Configure target database, SQL statements, automated SQL Review checks, prior data backup, and rollout
              strategy.
            </p>
          </div>
        </div>

        <form onSubmit={(e) => handleSubmit(e, false)} className="grid items-start gap-6 lg:grid-cols-[1.45fr_1fr]">
          {/* LEFT MAIN PANE: Change Type, Metadata, SQL + Rollback Editor, Live SQL Review Report */}
          <div className="grid gap-5 rounded-lg border border-border border-t-[3px] border-t-primary bg-card p-6">
            {/* Step 1: Change Type Cards (Bytebase Change Workflow selector) */}
            <div className="grid gap-2">
              <span className="text-sm font-semibold">Change workflow</span>
              <div className="grid gap-3 sm:grid-cols-2">
                <button
                  type="button"
                  onClick={() => applyKindPreset("DML")}
                  className={`rounded-lg border p-3.5 text-left transition-colors ${
                    kind === "DML"
                      ? "border-primary bg-accent/65"
                      : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                  }`}
                >
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-bold">Data Change (DML)</span>
                    <Badge variant={kind === "DML" ? "default" : "mono"}>INSERT / UPDATE / DELETE</Badge>
                  </div>
                  <p className="mt-1 text-xs text-muted-foreground">
                    Modify business rows with optional pre-change row snapshot (Prior Backup) and 1-click rollback.
                  </p>
                </button>

                <button
                  type="button"
                  onClick={() => applyKindPreset("DDL")}
                  className={`rounded-lg border p-3.5 text-left transition-colors ${
                    kind === "DDL"
                      ? "border-primary bg-accent/65"
                      : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                  }`}
                >
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-bold">Schema Migration (DDL)</span>
                    <Badge variant={kind === "DDL" ? "default" : "mono"}>CREATE / ALTER / INDEX</Badge>
                  </div>
                  <p className="mt-1 text-xs text-muted-foreground">
                    Evolve tables, columns, constraints, and indexes with lock-safety linting and down-migration SQL.
                  </p>
                </button>
              </div>
            </div>

            {/* Step 2: Title & Reason */}
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="field">
                <Label htmlFor="tkt-title">Ticket title</Label>
                <Input
                  id="tkt-title"
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                  placeholder={
                    kind === "DDL"
                      ? "Add index on public.orders(customer_id)"
                      : "Upgrade customer #1004 to pro plan"
                  }
                  required
                />
              </div>
              <div className="field">
                <Label htmlFor="tkt-reason">Change reason / issue reference</Label>
                <Input
                  id="tkt-reason"
                  value={reason}
                  onChange={(e) => setReason(e.target.value)}
                  placeholder="INC-2041 / billing reconciliation"
                  required
                />
              </div>
            </div>

            {/* Step 3: Forward SQL & Rollback SQL Tabs */}
            <div>
              <Tabs value={sqlTab} onValueChange={(v) => setSqlTab(String(v))}>
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <TabsList>
                    <TabsTrigger value="forward">
                      Change SQL ({statementCount} {statementCount === 1 ? "stmt" : "stmts"})
                    </TabsTrigger>
                    <TabsTrigger value="rollback">
                      Rollback SQL {rollbackSql.trim() ? "· Ready" : "· Optional"}
                    </TabsTrigger>
                  </TabsList>

                  {sqlTab === "rollback" && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      onClick={() => setRollbackSql(suggestRollbackSql(sqlText))}
                    >
                      Auto-suggest inverse SQL
                    </Button>
                  )}
                </div>

                <TabsContent value="forward" className="mt-2.5">
                  <Textarea
                    id="tkt-sql"
                    rows={8}
                    value={sqlText}
                    onChange={(e) => {
                      setSqlText(e.target.value);
                      setRiskConfirmed(false);
                    }}
                    className="font-mono text-xs leading-relaxed"
                    aria-label="Change SQL statements"
                    placeholder="Enter DDL or DML statements separated by semicolons…"
                    required
                  />
                </TabsContent>

                <TabsContent value="rollback" className="mt-2.5">
                  <Textarea
                    id="tkt-rollback-sql"
                    rows={8}
                    value={rollbackSql}
                    onChange={(e) => setRollbackSql(e.target.value)}
                    className="font-mono text-xs leading-relaxed"
                    aria-label="Rollback SQL statements"
                    placeholder="-- Optional compensating DDL/DML used for 1-click Rollback Ticket creation"
                  />
                  <p className="mt-1.5 text-xs text-muted-foreground">
                    Stored alongside the ticket snapshot so you can spawn a pre-filled revert ticket in one click after
                    deployment.
                  </p>
                </TabsContent>
              </Tabs>
            </div>

            {/* Step 4: Automated SQL Review Panel (Bytebase SQL Review) */}
            <section
              className="rounded-lg border border-border bg-[#fbfbf9] p-4"
              aria-labelledby="sql-review-heading"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <h2 id="sql-review-heading" className="text-sm font-semibold">
                    Automated SQL Review
                  </h2>
                  {blockingErrors.length > 0 ? (
                    <Badge variant="error">{blockingErrors.length} blocking error</Badge>
                  ) : warnings.length > 0 ? (
                    <Badge variant="warn">{warnings.length} warning</Badge>
                  ) : (
                    <Badge variant="ok">All policy checks passed</Badge>
                  )}
                  {infos.length > 0 && <Badge variant="neutral">{infos.length} advisory</Badge>}
                </div>
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  onClick={() => setReviewChecked(true)}
                >
                  {reviewChecked ? "Re-run SQL Review" : "Run SQL Review"}
                </Button>
              </div>

              {findings.length === 0 ? (
                <p className="mt-2 text-xs text-muted-foreground">
                  Checked 9 PostgreSQL rules (transaction safety, lock impact, unscoped DML, catalog existence, NOT NULL
                  defaults). No issues detected.
                </p>
              ) : (
                <ul className="mt-3 grid gap-2 text-xs">
                  {findings.map((f, idx) => (
                    <li
                      key={`${f.ruleId}-${idx}`}
                      className={`rounded-md border px-3 py-2.5 ${
                        f.level === "error"
                          ? "border-[#e3b2b9] bg-[#fcf0f1] text-[#812231]"
                          : f.level === "warning"
                            ? "border-[#d9c99e] bg-[#fdf9ec] text-[#6e5314]"
                            : "border-border bg-card text-foreground"
                      }`}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="font-semibold">{f.title}</span>
                        <span className="font-mono text-[10px] opacity-80">{f.ruleId}</span>
                      </div>
                      <p className="mt-1 leading-relaxed opacity-90">{f.detail}</p>
                    </li>
                  ))}
                </ul>
              )}

              {warnings.length > 0 && blockingErrors.length === 0 && (
                <Label htmlFor="confirm-sql-warnings" className="mt-3 cursor-pointer text-xs font-semibold text-[#6e5314]">
                  <Checkbox
                    id="confirm-sql-warnings"
                    checked={riskConfirmed}
                    onCheckedChange={(c) => setRiskConfirmed(Boolean(c))}
                  />
                  Override {warnings.length} SQL Review warning(s) and confirm target {server.name} / {targetDb.name}
                </Label>
              )}
            </section>

            {formError && (
              <p
                className="rounded-r border-l-[3px] border-destructive bg-[#fcf0f1] px-3.5 py-2.5 text-xs text-[#812231]"
                role="alert"
              >
                {formError}
              </p>
            )}

            <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border pt-4">
              <div className="flex flex-wrap gap-2.5">
                <Button type="submit" className="min-h-10 px-5" disabled={blockingErrors.length > 0}>
                  {primaryCtaLabel}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  className="min-h-10"
                  onClick={(e) => handleSubmit(e as unknown as FormEvent, true)}
                >
                  Save draft
                </Button>
              </div>
              <Button render={<Link to={`${base}/tickets`} />} variant="ghost" className="min-h-10">
                Cancel
              </Button>
            </div>
          </div>

          {/* RIGHT CONFIGURATION SIDEBAR: Bytebase Rollout & Execution Options */}
          <aside className="grid gap-4 rounded-lg border border-border bg-card p-5 lg:sticky lg:top-[116px]">
            <div className="border-b border-border pb-3">
              <h2 className="font-semibold">Rollout &amp; execution config</h2>
              <p className="mt-0.5 text-xs text-muted-foreground">
                Single-admin direct workflow (no approval gate) · Target and parameters lock on creation.
              </p>
            </div>

            {/* 1. Target Database */}
            <div className="field">
              <Label htmlFor="cfg-db">Target database</Label>
              <Select
                value={targetDb.id}
                onValueChange={(v) => {
                  if (v) setTargetDbId(v);
                }}
              >
                <SelectTrigger id="cfg-db">
                  <SelectValue>{() => `${server.name} / ${targetDb.name}`}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {userDbs.map((d) => (
                    <SelectItem key={d.id} value={d.id}>
                      <span className="font-mono font-semibold">{d.name}</span>
                      <span className="text-xs text-muted-foreground">{d.sizeLabel}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <small>
                Executes via admin pool role <code className="font-mono">{server.adminUsername}</code>.
              </small>
            </div>

            <hr className="border-0 border-t border-border" />

            {/* 2. Rollout Timing (Immediate / Scheduled / Manual stage) */}
            <div className="field">
              <Label htmlFor="cfg-timing">Rollout timing</Label>
              <Select
                value={timing}
                onValueChange={(v) => {
                  if (v) setTiming(v as TicketExecutionTiming);
                }}
              >
                <SelectTrigger id="cfg-timing">
                  <SelectValue>
                    {(v: TicketExecutionTiming | null) =>
                      v === "scheduled"
                        ? "Scheduled window"
                        : v === "manual"
                          ? "Stage now · trigger manually"
                          : "Immediate rollout"
                    }
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="immediate">Immediate rollout (run on submit)</SelectItem>
                  <SelectItem value="scheduled">Scheduled maintenance window</SelectItem>
                  <SelectItem value="manual">Stage queued · manual trigger</SelectItem>
                </SelectContent>
              </Select>
            </div>

            {timing === "scheduled" && (
              <div className="field">
                <Label htmlFor="cfg-schedule-time">Scheduled time (local)</Label>
                <Input
                  id="cfg-schedule-time"
                  type="datetime-local"
                  value={scheduledAt}
                  onChange={(e) => setScheduledAt(e.target.value)}
                  className="font-mono text-xs"
                  required
                />
              </div>
            )}

            <hr className="border-0 border-t border-border" />

            {/* 3. Transaction Wrapping Mode */}
            <div className="field">
              <Label htmlFor="cfg-tx-mode">Transaction mode</Label>
              <Select
                value={transactionMode}
                onValueChange={(v) => {
                  if (v) setTransactionMode(v as TicketTransactionMode);
                }}
              >
                <SelectTrigger id="cfg-tx-mode">
                  <SelectValue>
                    {(v: TicketTransactionMode | null) =>
                      v === "autocommit"
                        ? "Autocommit per statement (CONCURRENTLY)"
                        : "Single atomic transaction (BEGIN…COMMIT)"
                    }
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="single_tx">Single atomic transaction (recommended)</SelectItem>
                  <SelectItem value="autocommit">Autocommit per statement (for CONCURRENTLY)</SelectItem>
                </SelectContent>
              </Select>
              <small>
                {transactionMode === "single_tx"
                  ? "All statements commit together or roll back cleanly on any failure."
                  : "Required for CREATE/DROP INDEX CONCURRENTLY; earlier statements stay committed if a later one fails."}
              </small>
            </div>

            {/* 4. Timeouts & Lock Safety */}
            <div className="grid grid-cols-2 gap-3">
              <div className="field">
                <Label htmlFor="cfg-stmt-timeout">Statement timeout (s)</Label>
                <Input
                  id="cfg-stmt-timeout"
                  type="number"
                  min={5}
                  max={3600}
                  value={statementTimeoutSec}
                  onChange={(e) => setStatementTimeoutSec(e.target.value)}
                  className="font-mono"
                />
              </div>
              <div className="field">
                <Label htmlFor="cfg-lock-timeout">Lock wait timeout (s)</Label>
                <Input
                  id="cfg-lock-timeout"
                  type="number"
                  min={1}
                  max={300}
                  value={lockTimeoutSec}
                  onChange={(e) => setLockTimeoutSec(e.target.value)}
                  className="font-mono"
                />
              </div>
            </div>

            <hr className="border-0 border-t border-border" />

            {/* 5. Bytebase Prior Backup for DML */}
            <div className="rounded-md border border-border bg-[#fbfbf9] p-3.5 text-xs">
              <div className="flex items-start justify-between gap-2">
                <div>
                  <p className="font-semibold text-foreground">Prior data backup</p>
                  <p className="mt-0.5 text-muted-foreground">
                    {kind === "DML"
                      ? "Snapshot affected rows into _pgone_backup schema before executing UPDATE / DELETE."
                      : "Pre-row backup applies to DML data changes. Use Rollback SQL for DDL migrations."}
                  </p>
                </div>
                <Checkbox
                  id="cfg-prior-backup"
                  disabled={kind !== "DML"}
                  checked={kind === "DML" && enablePriorBackup}
                  onCheckedChange={(c) => setEnablePriorBackup(Boolean(c))}
                  aria-label="Enable prior data backup"
                />
              </div>
            </div>
          </aside>
        </form>
      </section>
    );
  }

  // ============================================================================
  // VIEW B: Ticket Rollout Detail, Pipeline Stages & 1-Click Rollback
  // ============================================================================
  if (selectedTicket) {
    const cfg = selectedTicket.config;
    return (
      <section className="mx-auto w-full max-w-6xl" aria-labelledby="ticket-detail-heading">
        <div className="mb-5 flex flex-wrap items-start justify-between gap-4">
          <div>
            <div className="mb-2 flex items-center gap-2 text-sm text-muted-foreground">
              <Link to={`${base}/tickets`} className="text-link">
                Tickets
              </Link>
              <span>/</span>
              <span className="font-mono">#{selectedTicket.number}</span>
              {selectedTicket.parentTicketNumber && (
                <Badge variant="warn">Revert of #{selectedTicket.parentTicketNumber}</Badge>
              )}
            </div>
            <div className="flex flex-wrap items-center gap-2.5">
              <h1 id="ticket-detail-heading" className="text-2xl font-bold tracking-tight">
                {selectedTicket.title}
              </h1>
              <Badge variant="mono">{selectedTicket.kind}</Badge>
              <TicketStatusBadge status={selectedTicket.status} />
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {selectedTicket.status === "queued" && (
              <>
                <Button
                  type="button"
                  size="sm"
                  onClick={() => executeQueuedTicket(server, selectedTicket.id)}
                >
                  Rollout now
                </Button>
                <Button
                  type="button"
                  variant="destructive"
                  size="sm"
                  onClick={() => cancelQueuedTicket(server, selectedTicket.id)}
                >
                  Cancel rollout
                </Button>
              </>
            )}

            {selectedTicket.status === "succeeded" && selectedTicket.rollbackSql && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => {
                  setTicketSeed({
                    databaseId: selectedTicket.databaseId,
                    kind: selectedTicket.kind,
                    title: `Rollback #${selectedTicket.number}: ${selectedTicket.title}`,
                    reason: `Revert change from ticket #${selectedTicket.number}`,
                    sqlText: selectedTicket.rollbackSql,
                    parentTicketNumber: selectedTicket.number,
                    config: selectedTicket.config,
                  });
                  navigate(`${base}/tickets/new`);
                }}
              >
                Create 1-click rollback ticket
              </Button>
            )}

            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => {
                setTicketSeed({
                  databaseId: selectedTicket.databaseId,
                  kind: selectedTicket.kind,
                  title: `${selectedTicket.title} (copy)`,
                  reason: selectedTicket.reason,
                  sqlText: selectedTicket.sqlText,
                  rollbackSql: selectedTicket.rollbackSql,
                  config: selectedTicket.config,
                });
                navigate(`${base}/tickets/new`);
              }}
            >
              Clone into draft
            </Button>
          </div>
        </div>

        {/* Bytebase-style Pipeline Stage Strip */}
        <div className="mb-5 grid gap-2.5 sm:grid-cols-4">
          <PipelineStep
            step="1. SQL Review"
            state="done"
            detail={
              selectedTicket.reviewFindings?.length
                ? `${selectedTicket.reviewFindings.length} finding(s) checked`
                : "Policy checks passed"
            }
          />
          <PipelineStep
            step="2. Prior Backup"
            state={cfg?.enablePriorBackup ? (selectedTicket.priorBackupArtifact ? "done" : "pending") : "skipped"}
            detail={
              selectedTicket.priorBackupArtifact
                ? "Snapshot saved"
                : cfg?.enablePriorBackup
                  ? "Runs before DML"
                  : "Not enabled"
            }
          />
          <PipelineStep
            step="3. Rollout Execution"
            state={
              selectedTicket.status === "succeeded"
                ? "done"
                : selectedTicket.status === "failed"
                  ? "failed"
                  : selectedTicket.status === "queued"
                    ? "active"
                    : "skipped"
            }
            detail={
              selectedTicket.status === "queued"
                ? cfg?.scheduledAt
                  ? `Scheduled ${cfg.scheduledAt}`
                  : "Awaiting manual trigger"
                : `${cfg?.transactionMode === "autocommit" ? "Autocommit" : "Single TX"}`
            }
          />
          <PipelineStep
            step="4. Rollback Readiness"
            state={selectedTicket.rollbackSql || selectedTicket.priorBackupArtifact ? "done" : "skipped"}
            detail={
              selectedTicket.rollbackSql
                ? "Rollback SQL attached"
                : selectedTicket.priorBackupArtifact
                  ? "Prior snapshot available"
                  : "Manual compensation"
            }
          />
        </div>

        <div className="grid gap-5">
          {/* Target Snapshot & Execution Configuration */}
          <section className="rounded-lg border border-border bg-card p-5">
            <h2 className="mb-3 text-sm font-semibold">Immutable target snapshot &amp; execution policy</h2>
            <dl className="grid gap-3.5 text-xs sm:grid-cols-4">
              <div>
                <dt className="text-muted-foreground">Target</dt>
                <dd className="mt-0.5 font-mono font-semibold">
                  {server.name} / {selectedTicket.databaseName}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Execution role</dt>
                <dd className="mt-0.5 font-mono">{selectedTicket.executionRole}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Transaction &amp; timeouts</dt>
                <dd className="mt-0.5 font-mono">
                  {cfg?.transactionMode === "autocommit" ? "autocommit" : "single_tx"} · stmt{" "}
                  {cfg?.statementTimeoutSec ?? 300}s / lock {cfg?.lockTimeoutSec ?? 5}s
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Duration</dt>
                <dd className="mt-0.5 font-mono">
                  {selectedTicket.durationMs !== undefined ? `${selectedTicket.durationMs} ms` : "Pending rollout"}
                </dd>
              </div>
              {selectedTicket.priorBackupArtifact && (
                <div className="sm:col-span-4 rounded-md border border-[#a9d5ba] bg-[#edf8f1] px-3 py-2 text-[#1b6539]">
                  <span className="font-semibold">Prior Backup snapshot: </span>
                  <span className="font-mono">{selectedTicket.priorBackupArtifact}</span>
                </div>
              )}
              <div className="sm:col-span-4 border-t border-border pt-3">
                <dt className="text-muted-foreground">Reason</dt>
                <dd className="mt-1 text-sm text-foreground">{selectedTicket.reason}</dd>
              </div>
            </dl>
          </section>

          {selectedTicket.errorMessage && (
            <div className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] p-4 text-xs text-[#812231]">
              <p className="font-semibold">Execution failed</p>
              <p className="mt-1 font-mono">{selectedTicket.errorMessage}</p>
            </div>
          )}

          {/* Forward & Rollback SQL */}
          <section className="rounded-lg border border-border bg-card p-5">
            <h2 className="mb-2.5 text-sm font-semibold">Change SQL</h2>
            <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-xs leading-relaxed">
              {selectedTicket.sqlText}
            </pre>

            {selectedTicket.rollbackSql && (
              <div className="mt-4">
                <h3 className="mb-2 text-xs font-semibold text-muted-foreground">Attached Rollback SQL</h3>
                <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-xs leading-relaxed">
                  {selectedTicket.rollbackSql}
                </pre>
              </div>
            )}
          </section>

          {/* Per-statement Execution & Affected Rows */}
          {selectedTicket.statements && selectedTicket.statements.length > 0 && (
            <section className="rounded-lg border border-border bg-card p-5">
              <h2 className="mb-2.5 text-sm font-semibold">Statement execution log</h2>
              <ul className="divide-y divide-border rounded-md border border-border text-xs">
                {selectedTicket.statements.map((st) => (
                  <li key={st.index} className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5">
                    <span className="font-mono">
                      Statement #{st.index} · <strong>{st.tag}</strong>
                    </span>
                    <div className="flex items-center gap-2">
                      {st.affectedRows !== undefined && (
                        <span className="font-mono text-muted-foreground">{st.affectedRows} row(s)</span>
                      )}
                      {st.uncommitted ? (
                        <Badge variant="warn">Uncommitted (rolled back)</Badge>
                      ) : st.tag.startsWith("FAILED") ? (
                        <Badge variant="error">Aborted</Badge>
                      ) : (
                        <Badge variant="ok">Committed</Badge>
                      )}
                    </div>
                  </li>
                ))}
              </ul>
            </section>
          )}
        </div>
      </section>
    );
  }

  // ============================================================================
  // VIEW C: Ticket List
  // ============================================================================
  const filteredTickets = ws.tickets.filter((t) => {
    if (statusFilter !== "all" && t.status !== statusFilter) return false;
    if (kindFilter !== "all" && t.kind !== kindFilter) return false;
    return true;
  });

  return (
    <section className="w-full min-w-0" aria-labelledby="tickets-heading">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 id="tickets-heading" className="text-3xl font-bold tracking-tight">
            Change tickets
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            Audited DDL migrations &amp; DML data changes with SQL Review, prior backup snapshots, and rollout policies
            on <strong>{server.name}</strong>.
          </p>
        </div>
        <Button render={<Link to={`${base}/tickets/new`} />} className="min-h-10 px-4">
          Create ticket
        </Button>
      </div>

      {/* Filters */}
      <div className="mb-4 flex flex-wrap items-center gap-3 text-xs">
        <Select
          value={statusFilter}
          onValueChange={(v) => {
            if (v) setStatusFilter(v);
          }}
        >
          <SelectTrigger className="h-8 w-44 bg-card" aria-label="Filter by status">
            <SelectValue>{(v: string | null) => (!v || v === "all" ? "All statuses" : `Status: ${v}`)}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All statuses</SelectItem>
            <SelectItem value="succeeded">Succeeded</SelectItem>
            <SelectItem value="queued">Queued / Scheduled</SelectItem>
            <SelectItem value="failed">Failed</SelectItem>
            <SelectItem value="cancelled">Cancelled</SelectItem>
            <SelectItem value="draft">Draft</SelectItem>
          </SelectContent>
        </Select>

        <Select
          value={kindFilter}
          onValueChange={(v) => {
            if (v) setKindFilter(v);
          }}
        >
          <SelectTrigger className="h-8 w-40 bg-card" aria-label="Filter by kind">
            <SelectValue>{(v: string | null) => (!v || v === "all" ? "All workflows" : v)}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All workflows</SelectItem>
            <SelectItem value="DML">DML (Data Change)</SelectItem>
            <SelectItem value="DDL">DDL (Schema Migration)</SelectItem>
          </SelectContent>
        </Select>
      </div>

      <div className="overflow-hidden rounded-lg border border-border bg-card">
        <ul className="divide-y divide-border">
          {filteredTickets.map((t) => (
            <li key={t.id}>
              <Link
                to={`${base}/tickets/${t.id}`}
                className="flex flex-wrap items-center justify-between gap-4 px-5 py-4 hover:bg-accent/50"
              >
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-mono text-xs text-muted-foreground">#{t.number}</span>
                    <Badge variant="mono">{t.kind}</Badge>
                    <span className="font-semibold text-sm">{t.title}</span>
                    {t.priorBackupArtifact && <Badge variant="ok">Prior backup</Badge>}
                    {t.config?.transactionMode === "autocommit" && <Badge variant="neutral">Autocommit</Badge>}
                  </div>
                  <p className="mt-1 text-xs text-muted-foreground">
                    Database: <span className="font-mono">{t.databaseName}</span> · Reason: {t.reason} ·{" "}
                    {new Date(t.createdAt).toLocaleString()}
                  </p>
                </div>
                <div className="flex items-center gap-3">
                  {t.durationMs !== undefined && (
                    <span className="font-mono text-xs text-muted-foreground">{t.durationMs} ms</span>
                  )}
                  <TicketStatusBadge status={t.status} />
                </div>
              </Link>
            </li>
          ))}
        </ul>
      </div>
    </section>
  );
}

function PipelineStep({
  step,
  state,
  detail,
}: {
  step: string;
  state: "done" | "active" | "pending" | "failed" | "skipped";
  detail: string;
}) {
  const badgeMap = {
    done: <Badge variant="ok">Done</Badge>,
    active: <Badge variant="default">Queued</Badge>,
    pending: <Badge variant="warn">Pending</Badge>,
    failed: <Badge variant="error">Failed</Badge>,
    skipped: <Badge variant="neutral">Skipped</Badge>,
  }[state];

  return (
    <div className="rounded-lg border border-border bg-card px-3.5 py-3 text-xs">
      <div className="flex items-center justify-between gap-1.5">
        <span className="font-semibold">{step}</span>
        {badgeMap}
      </div>
      <p className="mt-1.5 text-[11px] text-muted-foreground truncate">{detail}</p>
    </div>
  );
}
