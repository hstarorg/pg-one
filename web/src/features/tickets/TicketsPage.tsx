import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "react-router";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/shared/ui/tabs";
import { Textarea } from "@/shared/ui/textarea";
import { listDatabaseRelations, listServerDatabases, type CatalogRelationSummary } from "../catalog/api";
import { TicketStatusBadge } from "../servers/ServerHomePage";
import { serverPath, type ManagedServer } from "../servers/api";
import { useMockWorkspace } from "../workspace/mockWorkspace";
import {
  cancelServerJob,
  createServerTicket,
  executeServerTicket,
  getServerTicket,
  listServerTickets,
  reconcileServerJob,
  updateServerTicketDraft,
  type SqlReviewFinding,
  type TicketExecutionTiming,
  type TicketItem,
  type TicketTransactionMode,
} from "./api";

function makeIdempotencyKey(prefix = "tkt_req") {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return `${prefix}_${crypto.randomUUID()}`;
  }
  const arr = new Uint32Array(4);
  if (typeof crypto !== "undefined" && typeof crypto.getRandomValues === "function") {
    crypto.getRandomValues(arr);
    return `${prefix}_${Array.from(arr, (n) => n.toString(16).padStart(8, "0")).join("")}`;
  }
  return `${prefix}_${Date.now()}_${Math.random().toString(36).slice(2, 10)}`;
}

// Client-side instant SQL policy preview matching backend internal/infra/sqlguard/ticket.go
function runClientSqlReview(
  sqlText: string,
  kind: "DDL" | "DML",
  txMode: TicketTransactionMode,
  knownRelations: CatalogRelationSummary[],
): SqlReviewFinding[] {
  const findings: SqlReviewFinding[] = [];
  const cleaned = sqlText
    .replace(/--.*$/gm, "")
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .trim();
  if (!cleaned) return findings;

  const statements = cleaned
    .split(";")
    .map((s) => s.trim())
    .filter(Boolean);

  if (/\bPASSWORD\s+'[^']*'/i.test(sqlText)) {
    findings.push({
      ruleId: "pg.security.credential-in-sql",
      level: "error",
      title: "Credential-bearing SQL is blocked in tickets",
      detail:
        "Use Roles & Grants to create roles or rotate passwords via SCRAM-SHA-256 so plaintext secrets never enter ticket history.",
    });
  }

  if (/^(?:[\s;]*)(BEGIN|COMMIT|ROLLBACK|SAVEPOINT|RELEASE|START\s+TRANSACTION)\b/im.test(cleaned) || /\b(BEGIN|COMMIT|ROLLBACK|SAVEPOINT)\s*;/i.test(cleaned + ";")) {
    findings.push({
      ruleId: "pg.statement.no-explicit-tx",
      level: "error",
      title: "Explicit transaction control is prohibited",
      detail:
        "PGOne manages transaction boundaries automatically based on the selected Transaction Mode. Remove BEGIN / COMMIT / ROLLBACK.",
    });
  }

  if (/\b(CREATE|DROP|ALTER)\s+DATABASE\b/i.test(cleaned)) {
    findings.push({
      ruleId: "pg.cluster.no-database-ddl",
      level: "error",
      title: "Cluster database lifecycle statement blocked",
      detail: "Use Databases -> Create database for cluster-level operations.",
    });
  }

  if (/^\s*VACUUM\b/im.test(cleaned)) {
    findings.push({
      ruleId: "pg.statement.non-transactional",
      level: "error",
      title: "VACUUM is not supported in change tickets",
      detail: "Tickets are scoped to DDL schema migrations and DML data changes.",
    });
  }

  if (/\bCONCURRENTLY\b/i.test(cleaned) && txMode === "single_tx") {
    findings.push({
      ruleId: "pg.ddl.concurrently-requires-autocommit",
      level: "error",
      title: "CONCURRENTLY cannot run inside a transaction block",
      detail:
        'PostgreSQL rejects CREATE/DROP/REINDEX CONCURRENTLY inside BEGIN…COMMIT. Switch Transaction Mode on the right panel to "Autocommit per statement".',
    });
  }

  statements.forEach((stmt, idx) => {
    const stmtNo = idx + 1;

    const isDdlStmt = /^(CREATE|ALTER|DROP|TRUNCATE|COMMENT|REINDEX)\b/i.test(stmt);
    const isDmlStmt = /^(INSERT|UPDATE|DELETE|MERGE)\b/i.test(stmt);
    if (kind === "DML" && isDdlStmt) {
      findings.push({
        ruleId: "pg.ticket.kind-mismatch",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo} looks like DDL inside a DML ticket`,
        detail: "Consider switching Change workflow to Schema Migration (DDL) so schema & index rules apply.",
      });
    } else if (kind === "DDL" && isDmlStmt) {
      findings.push({
        ruleId: "pg.ticket.kind-mismatch",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo} modifies row data inside a DDL ticket`,
        detail:
          "Mixing DDL and DML in one migration holds table locks longer; split into a separate DML ticket if possible.",
      });
    }

    if (/^(UPDATE|DELETE)\b/i.test(stmt) && !/\bWHERE\b/i.test(stmt)) {
      findings.push({
        ruleId: "pg.dml.require-where",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: UPDATE/DELETE without WHERE clause`,
        detail: "Will modify or delete every row in the target table. Explicit risk confirmation is required.",
      });
    }

    if (/\b(DROP\s+(TABLE|SCHEMA|COLUMN|INDEX|VIEW|SEQUENCE)|TRUNCATE)\b/i.test(stmt)) {
      findings.push({
        ruleId: "pg.ddl.destructive-operation",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: Destructive DROP / TRUNCATE detected`,
        detail: "Irreversible metadata or table data removal. Ensure Rollback SQL or a verified pgBackRest backup exists.",
      });
    }

    if (/^CREATE\s+(?:UNIQUE\s+)?INDEX\b/i.test(stmt) && !/\bCONCURRENTLY\b/i.test(stmt)) {
      findings.push({
        ruleId: "pg.ddl.prefer-index-concurrently",
        level: "info",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: Standard CREATE INDEX blocks writes (SHARE lock)`,
        detail: "On busy production tables, consider CREATE INDEX CONCURRENTLY with Autocommit transaction mode.",
      });
    }

    if (
      /\bALTER\s+TABLE\b[\s\S]*\bADD\s+(?:COLUMN\s+)?[a-z0-9_"]+\s+[a-z0-9_()]+\s+NOT\s+NULL\b/i.test(stmt) &&
      !/\bDEFAULT\b/i.test(stmt)
    ) {
      findings.push({
        ruleId: "pg.ddl.not-null-without-default",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: ADD COLUMN NOT NULL without DEFAULT`,
        detail: "Fails immediately if the target table already contains rows.",
      });
    }
  });

  const tableRefMatch = cleaned.match(/\b(?:UPDATE|INTO|FROM|TABLE)\s+([a-z0-9_]+)\.([a-z0-9_]+)/i);
  if (tableRefMatch && knownRelations.length > 0 && !/CREATE\s+TABLE/i.test(cleaned)) {
    const [, sch, rel] = tableRefMatch;
    const exists = knownRelations.some(
      (r) => r.schema.toLowerCase() === sch!.toLowerCase() && r.name.toLowerCase() === rel!.toLowerCase(),
    );
    if (!exists) {
      findings.push({
        ruleId: "pg.catalog.relation-not-found",
        level: "info",
        title: `Relation "${sch}.${rel}" not found in cached object list`,
        detail: "Verify schema and table spelling (or ensure an earlier statement in this ticket creates it).",
      });
    }
  }

  return findings;
}

function suggestRollbackSql(sqlText: string): string {
  const cleaned = sqlText.replace(/--.*$/gm, "").trim();
  const createIdx = cleaned.match(
    /CREATE\s+(?:UNIQUE\s+)?INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?([a-z0-9_."]+)/i,
  );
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
  return "";
}

export function TicketsPage({ server, createMode = false }: { server: ManagedServer; createMode?: boolean }) {
  const { ticketId } = useParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { ticketSeed, setTicketSeed } = useMockWorkspace();
  const base = serverPath(server.id);

  // 1. Live Databases for Target Picker & List Filtering
  const dbsQuery = useQuery({
    queryKey: ["catalog", server.id, "databases"] as const,
    queryFn: ({ signal }) => listServerDatabases(server.id, signal),
    staleTime: 10_000,
  });
  const userDbs = useMemo(
    () => (dbsQuery.data?.databases ?? []).filter((d) => !d.isTemplate && d.connectable),
    [dbsQuery.data?.databases],
  );

  // List filters
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [kindFilter, setKindFilter] = useState<string>("all");
  const [dbFilter, setDbFilter] = useState<string>("all");
  const [searchQuery, setSearchQuery] = useState<string>("");

  // 2. Ticket List Query (polls automatically if any ticket is queued or running)
  const ticketsListQuery = useQuery({
    queryKey: ["tickets", server.id, "list", { statusFilter, kindFilter, dbFilter, searchQuery }] as const,
    queryFn: ({ signal }) =>
      listServerTickets(
        server.id,
        { status: statusFilter, kind: kindFilter, databaseId: dbFilter, q: searchQuery },
        signal,
      ),
    enabled: !createMode && !ticketId,
    refetchInterval: (query) => {
      const list = query.state.data ?? [];
      return list.some((t) => t.status === "queued" || t.status === "running") ? 1000 : false;
    },
  });

  // 3. Selected Ticket Detail Query (polls automatically while queued or running, stops at terminal state)
  const ticketDetailQuery = useQuery({
    queryKey: ["tickets", server.id, "detail", ticketId] as const,
    queryFn: ({ signal }) => getServerTicket(server.id, ticketId!, signal),
    enabled: Boolean(ticketId && !createMode),
    refetchInterval: (query) => {
      const st = query.state.data?.status;
      return st === "queued" || st === "running" ? 800 : false;
    },
  });

  // Creation / Draft Editing Form State
  const [editingDraftId, setEditingDraftId] = useState<string | null>(null);
  const [editingDraftRevision, setEditingDraftRevision] = useState<number>(1);
  const [targetDbId, setTargetDbId] = useState("");
  const [kind, setKind] = useState<"DDL" | "DML">("DML");
  const [title, setTitle] = useState("");
  const [reason, setReason] = useState("");
  const [sqlText, setSqlText] = useState("");
  const [rollbackSql, setRollbackSql] = useState("");
  const [sqlTab, setSqlTab] = useState("forward");
  const [parentTicketNumber, setParentTicketNumber] = useState<number | undefined>(undefined);

  // Execution & Safety Configuration
  const [timing, setTiming] = useState<TicketExecutionTiming>("immediate");
  const [scheduledAt, setScheduledAt] = useState("");
  const [transactionMode, setTransactionMode] = useState<TicketTransactionMode>("single_tx");
  const [statementTimeoutSec, setStatementTimeoutSec] = useState("300");
  const [lockTimeoutSec, setLockTimeoutSec] = useState("5");

  const [reviewChecked, setReviewChecked] = useState(false);
  const [riskConfirmed, setRiskConfirmed] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [formError, setFormError] = useState("");

  // Stable Idempotency-Key per form state (regenerated whenever target/SQL/title changes so intentional edits submit fresh, while double-clicks reuse the exact same key)
  const idempotencyKeyRef = useRef<string>(makeIdempotencyKey("tkt"));
  useEffect(() => {
    idempotencyKeyRef.current = makeIdempotencyKey("tkt");
  }, [targetDbId, kind, title, reason, sqlText, timing, scheduledAt, transactionMode]);

  // Action states on Ticket Detail view
  const [actionBusy, setActionBusy] = useState(false);
  const [actionError, setActionError] = useState("");
  const [reconcileOutcome, setReconcileOutcome] = useState<"succeeded" | "failed">("succeeded");
  const [reconcileNote, setReconcileNote] = useState("");

  // Default targetDbId when live databases finish loading
  useEffect(() => {
    if (!targetDbId && userDbs.length > 0) {
      const maint = userDbs.find((d) => d.name === server.maintenanceDatabase) ?? userDbs[0]!;
      setTargetDbId(maint.id);
    }
  }, [server.maintenanceDatabase, targetDbId, userDbs]);

  // Consume incoming seed from SQL Workbench ("Carry into new Ticket") or "Clone into draft" / "1-click rollback"
  useEffect(() => {
    if (ticketSeed) {
      setEditingDraftId(null);
      if (ticketSeed.databaseId) setTargetDbId(ticketSeed.databaseId);
      if (ticketSeed.kind) setKind(ticketSeed.kind);
      if (ticketSeed.title) setTitle(ticketSeed.title);
      if (ticketSeed.reason) setReason(ticketSeed.reason);
      if (ticketSeed.sqlText) {
        setSqlText(ticketSeed.sqlText);
        setRollbackSql(ticketSeed.rollbackSql ?? suggestRollbackSql(ticketSeed.sqlText));
      }
      if (ticketSeed.parentTicketNumber) setParentTicketNumber(ticketSeed.parentTicketNumber);
      if (ticketSeed.config?.transactionMode) setTransactionMode(ticketSeed.config.transactionMode);
      if (ticketSeed.config?.timing) setTiming(ticketSeed.config.timing);
      if (ticketSeed.config?.statementTimeoutSec) setStatementTimeoutSec(String(ticketSeed.config.statementTimeoutSec));
      if (ticketSeed.config?.lockTimeoutSec) setLockTimeoutSec(String(ticketSeed.config.lockTimeoutSec));
      setTicketSeed(null);
    }
  }, [ticketSeed, setTicketSeed]);

  const targetDb = userDbs.find((d) => d.id === targetDbId) ?? userDbs[0];

  const relationsQuery = useQuery({
    queryKey: ["catalog", server.id, "db", targetDb?.id, "relations"] as const,
    queryFn: ({ signal }) => listDatabaseRelations(server.id, targetDb!.id, signal),
    enabled: Boolean((createMode || editingDraftId) && targetDb?.id),
    staleTime: 15_000,
  });

  const findings = useMemo(
    () => runClientSqlReview(sqlText, kind, transactionMode, relationsQuery.data ?? []),
    [sqlText, kind, transactionMode, relationsQuery.data],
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
    [sqlText],
  );

  // Refresh catalog & audit caches once a viewed ticket reaches succeeded
  const selectedTicket = ticketDetailQuery.data;
  useEffect(() => {
    if (selectedTicket?.status === "succeeded") {
      void queryClient.invalidateQueries({ queryKey: ["catalog", server.id] });
      void queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] });
      void queryClient.invalidateQueries({ queryKey: ["tickets", server.id, "recent"] });
    }
  }, [queryClient, selectedTicket?.status, server.id]);

  async function refreshAllTickets(detailId?: string) {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ["tickets", server.id] }),
      queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] }),
      queryClient.invalidateQueries({ queryKey: ["catalog", server.id] }),
    ]);
    if (detailId) {
      await queryClient.invalidateQueries({ queryKey: ["tickets", server.id, "detail", detailId] });
    }
  }

  function loadDraftIntoEditor(draft: TicketItem) {
    setEditingDraftId(draft.id);
    setEditingDraftRevision(draft.revision);
    setTargetDbId(draft.databaseId);
    setKind(draft.kind);
    setTitle(draft.title);
    setReason(draft.reason);
    setSqlText(draft.sqlText);
    setRollbackSql(draft.rollbackSql ?? "");
    setTiming(draft.config.timing);
    setScheduledAt(draft.config.scheduledAt ?? "");
    setTransactionMode(draft.config.transactionMode);
    setStatementTimeoutSec(String(draft.config.statementTimeoutSec || 300));
    setLockTimeoutSec(String(draft.config.lockTimeoutSec || 5));
    setRiskConfirmed(Boolean(draft.config.skipSqlReviewWarnings));
    setFormError("");
  }

  async function handleSubmit(e: FormEvent, asDraft = false) {
    e.preventDefault();
    if (submitting) return;
    setFormError("");
    setReviewChecked(true);

    if (!targetDb) {
      setFormError("Select a target PostgreSQL database.");
      return;
    }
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
        `SQL Review blocked submission (${blockingErrors.length} error): ${blockingErrors[0]!.title}. Fix the policy error before creating rollout.`,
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

    const configPayload = {
      timing,
      scheduledAt: timing === "scheduled" ? scheduledAt : undefined,
      transactionMode,
      statementTimeoutSec: Math.max(5, Number(statementTimeoutSec) || 300),
      lockTimeoutSec: Math.max(1, Number(lockTimeoutSec) || 5),
      skipSqlReviewWarnings: warnings.length > 0 && riskConfirmed,
    };

    setSubmitting(true);
    try {
      let targetTicket: TicketItem;
      if (editingDraftId) {
        const updatedDraft = await updateServerTicketDraft(server.id, editingDraftId, {
          databaseId: targetDb.id,
          kind,
          title: title.trim(),
          reason: reason.trim(),
          sqlText: sqlText.trim(),
          rollbackSql: rollbackSql.trim() || undefined,
          config: configPayload,
          revision: editingDraftRevision,
        });
        if (asDraft) {
          targetTicket = updatedDraft;
        } else {
          targetTicket = await executeServerTicket(
            server.id,
            updatedDraft.id,
            { revision: updatedDraft.revision, confirmWarnings: warnings.length > 0 && riskConfirmed },
            idempotencyKeyRef.current,
          );
        }
        setEditingDraftId(null);
      } else {
        targetTicket = await createServerTicket(
          server.id,
          {
            databaseId: targetDb.id,
            kind,
            title: title.trim(),
            reason: reason.trim(),
            sqlText: sqlText.trim(),
            rollbackSql: rollbackSql.trim() || undefined,
            parentTicketNumber,
            config: configPayload,
            asDraft,
            confirmWarnings: warnings.length > 0 && riskConfirmed,
          },
          asDraft ? undefined : idempotencyKeyRef.current,
        );
      }

      setRiskConfirmed(false);
      setParentTicketNumber(undefined);
      await refreshAllTickets(targetTicket.id);
      navigate(`${base}/tickets/${targetTicket.id}`);
    } catch (cause) {
      setFormError(errorMessage(cause));
    } finally {
      setSubmitting(false);
    }
  }

  async function handleTriggerQueuedOrDraft(ticket: TicketItem) {
    setActionError("");
    setActionBusy(true);
    try {
      await executeServerTicket(
        server.id,
        ticket.id,
        { revision: ticket.revision, confirmWarnings: true },
        makeIdempotencyKey("exec"),
      );
      await refreshAllTickets(ticket.id);
    } catch (cause) {
      setActionError(errorMessage(cause));
    } finally {
      setActionBusy(false);
    }
  }

  async function handleCancelTicketJob(ticket: TicketItem) {
    if (!ticket.jobId) return;
    setActionError("");
    setActionBusy(true);
    try {
      await cancelServerJob(server.id, ticket.jobId);
      await refreshAllTickets(ticket.id);
    } catch (cause) {
      setActionError(errorMessage(cause));
    } finally {
      setActionBusy(false);
    }
  }

  async function handleReconcile(e: FormEvent, ticket: TicketItem) {
    e.preventDefault();
    if (!ticket.jobId || !reconcileNote.trim()) return;
    setActionError("");
    setActionBusy(true);
    try {
      await reconcileServerJob(server.id, ticket.jobId, {
        outcome: reconcileOutcome,
        note: reconcileNote.trim(),
      });
      setReconcileNote("");
      await refreshAllTickets(ticket.id);
    } catch (cause) {
      setActionError(errorMessage(cause));
    } finally {
      setActionBusy(false);
    }
  }

  // ============================================================================
  // VIEW A: Ticket Creation & Draft Editing Screen
  // ============================================================================
  if (createMode || editingDraftId) {
    const primaryCtaLabel = submitting
      ? "Submitting…"
      : timing === "immediate"
        ? "Create & rollout now"
        : timing === "scheduled"
          ? "Create & schedule rollout"
          : "Create & stage manual rollout";

    return (
      <section className="w-full min-w-0" aria-labelledby="new-ticket-heading">
        <div className="mb-5 flex flex-wrap items-end justify-between gap-4">
          <div>
            <div className="mb-1.5 flex items-center gap-2 text-sm text-muted-foreground">
              <Link
                to={editingDraftId ? `${base}/tickets/${editingDraftId}` : `${base}/tickets`}
                onClick={() => setEditingDraftId(null)}
                className="text-link"
              >
                Tickets
              </Link>
              <span>/</span>
              <span>{editingDraftId ? "Edit draft ticket" : "Create change ticket"}</span>
              {parentTicketNumber && <Badge variant="warn">Rollback for #{parentTicketNumber}</Badge>}
            </div>
            <h1 id="new-ticket-heading" className="text-3xl font-bold tracking-tight">
              {editingDraftId ? "Edit database change draft" : "Create database change ticket"}
            </h1>
            <p className="mt-1 text-sm text-muted-foreground">
              Configure target database, transactional DDL/DML statements, automated SQL policy review, and rollout
              strategy.
            </p>
          </div>
        </div>

        <form
          onSubmit={(e) => void handleSubmit(e, false)}
          className="grid items-start gap-6 lg:grid-cols-[1.45fr_1fr]"
        >
          {/* LEFT MAIN PANE: Change Type, Metadata, SQL + Rollback Editor, Live SQL Review Report */}
          <div className="grid gap-5 rounded-lg border border-border border-t-[3px] border-t-primary bg-card p-6">
            {/* Step 1: Change Type Cards */}
            <div className="grid gap-2">
              <span className="text-sm font-semibold">Change workflow</span>
              <div className="grid gap-3 sm:grid-cols-2">
                <button
                  type="button"
                  onClick={() => setKind("DML")}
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
                    Modify business rows inside an audited transaction with affected-row tracking and rollback SQL.
                  </p>
                </button>

                <button
                  type="button"
                  onClick={() => setKind("DDL")}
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
                      : "Settle wire payment on order #90043"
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

            {/* Step 4: Automated SQL Review Panel */}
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
                <Button type="button" variant="outline" size="xs" onClick={() => setReviewChecked(true)}>
                  {reviewChecked ? "Re-run SQL Review" : "Run SQL Review"}
                </Button>
              </div>

              {findings.length === 0 ? (
                <p className="mt-2 text-xs text-muted-foreground">
                  Checked PostgreSQL transaction safety, lock impact, unscoped DML, destructive DDL, and NOT NULL
                  defaults. No policy violations detected.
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
                <Label
                  htmlFor="confirm-sql-warnings"
                  className="mt-3 cursor-pointer text-xs font-semibold text-[#6e5314]"
                >
                  <Checkbox
                    id="confirm-sql-warnings"
                    checked={riskConfirmed}
                    onCheckedChange={(c) => setRiskConfirmed(Boolean(c))}
                  />
                  Override {warnings.length} SQL Review warning(s) and confirm target {server.name} /{" "}
                  {targetDb?.name ?? "database"}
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
                <Button
                  type="submit"
                  className="min-h-10 px-5"
                  disabled={submitting || blockingErrors.length > 0 || !targetDb}
                >
                  {primaryCtaLabel}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  className="min-h-10"
                  disabled={submitting || !targetDb}
                  onClick={(e) => void handleSubmit(e as unknown as FormEvent, true)}
                >
                  Save draft
                </Button>
              </div>
              {editingDraftId ? (
                <Button
                  type="button"
                  variant="ghost"
                  className="min-h-10"
                  onClick={() => setEditingDraftId(null)}
                >
                  Cancel
                </Button>
              ) : (
                <Button render={<Link to={`${base}/tickets`} />} variant="ghost" className="min-h-10">
                  Cancel
                </Button>
              )}
            </div>
          </div>

          {/* RIGHT CONFIGURATION SIDEBAR: Rollout & Execution Options */}
          <aside className="grid gap-4 rounded-lg border border-border bg-card p-5 lg:sticky lg:top-[116px]">
            <div className="border-b border-border pb-3">
              <h2 className="font-semibold">Rollout &amp; execution config</h2>
              <p className="mt-0.5 text-xs text-muted-foreground">
                Single-admin direct workflow (no approval gate) · Target and SQL lock on submission.
              </p>
            </div>

            {/* 1. Target Database */}
            <div className="field">
              <Label htmlFor="cfg-db">Target database</Label>
              <Select
                value={targetDb?.id ?? ""}
                onValueChange={(v) => {
                  if (v) setTargetDbId(v);
                }}
              >
                <SelectTrigger id="cfg-db">
                  <SelectValue>
                    {() => (targetDb ? `${server.name} / ${targetDb.name}` : "Loading databases…")}
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {userDbs.map((d) => (
                    <SelectItem key={d.id} value={d.id}>
                      <span className="font-mono font-semibold">{d.name}</span>
                      <span className="ml-2 text-xs text-muted-foreground">{d.sizeLabel}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <small>
                Executes via admin pool role <code className="font-mono">{server.adminUsername}</code>.
              </small>
            </div>

            <hr className="border-0 border-t border-border" />

            {/* 2. Rollout Timing */}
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
          </aside>
        </form>
      </section>
    );
  }

  // ============================================================================
  // VIEW B: Ticket Detail, Pipeline Stages, Cancellation & Reconciliation
  // ============================================================================
  if (ticketId) {
    if (ticketDetailQuery.isLoading) {
      return (
        <section className="mx-auto w-full max-w-6xl py-6 text-sm text-muted-foreground">
          Loading change ticket…
        </section>
      );
    }

    if (ticketDetailQuery.isError || !selectedTicket) {
      return (
        <section className="mx-auto w-full max-w-4xl rounded-lg border border-border bg-card p-6">
          <h1 className="text-lg font-bold">Ticket not found</h1>
          <p className="mt-1 text-xs text-muted-foreground">{errorMessage(ticketDetailQuery.error)}</p>
          <div className="mt-4">
            <Button render={<Link to={`${base}/tickets`} />} variant="outline" size="sm">
              Back to Tickets
            </Button>
          </div>
        </section>
      );
    }

    const cfg = selectedTicket.config;
    const isRunningOrQueued = selectedTicket.status === "queued" || selectedTicket.status === "running";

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
            {selectedTicket.status === "draft" && (
              <>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => loadDraftIntoEditor(selectedTicket)}
                >
                  Edit draft
                </Button>
                <Button
                  type="button"
                  size="sm"
                  disabled={actionBusy}
                  onClick={() => void handleTriggerQueuedOrDraft(selectedTicket)}
                >
                  {actionBusy ? "Submitting…" : "Execute draft now"}
                </Button>
              </>
            )}

            {selectedTicket.status === "queued" && (
              <>
                <Button
                  type="button"
                  size="sm"
                  disabled={actionBusy}
                  onClick={() => void handleTriggerQueuedOrDraft(selectedTicket)}
                >
                  Rollout now
                </Button>
                <Button
                  type="button"
                  variant="destructive"
                  size="sm"
                  disabled={actionBusy}
                  onClick={() => void handleCancelTicketJob(selectedTicket)}
                >
                  Cancel rollout
                </Button>
              </>
            )}

            {selectedTicket.status === "running" && (
              <Button
                type="button"
                variant="destructive"
                size="sm"
                disabled={actionBusy}
                onClick={() => void handleCancelTicketJob(selectedTicket)}
              >
                {actionBusy ? "Cancelling…" : "Cancel running job"}
              </Button>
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
                    config: {
                      timing: "immediate",
                      transactionMode: selectedTicket.config.transactionMode,
                      statementTimeoutSec: selectedTicket.config.statementTimeoutSec,
                      lockTimeoutSec: selectedTicket.config.lockTimeoutSec,
                      enablePriorBackup: false,
                    },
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
                  config: {
                    timing: selectedTicket.config.timing,
                    transactionMode: selectedTicket.config.transactionMode,
                    statementTimeoutSec: selectedTicket.config.statementTimeoutSec,
                    lockTimeoutSec: selectedTicket.config.lockTimeoutSec,
                    enablePriorBackup: false,
                  },
                });
                navigate(`${base}/tickets/new`);
              }}
            >
              Clone into draft
            </Button>
          </div>
        </div>

        {actionError && (
          <div
            className="mb-5 rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-4 py-3 text-xs text-[#812231]"
            role="alert"
          >
            {actionError}
          </div>
        )}

        {/* Pipeline Stage Strip */}
        <div className="mb-5 grid gap-2.5 sm:grid-cols-3">
          <PipelineStep
            step="1. SQL Policy Review"
            state="done"
            detail={
              selectedTicket.reviewFindings?.length
                ? `${selectedTicket.reviewFindings.length} finding(s) checked`
                : "Policy checks passed"
            }
          />
          <PipelineStep
            step="2. Rollout Execution"
            state={
              selectedTicket.status === "succeeded"
                ? "done"
                : selectedTicket.status === "failed" || selectedTicket.status === "needs_reconciliation"
                  ? "failed"
                  : isRunningOrQueued
                    ? "active"
                    : "skipped"
            }
            detail={
              selectedTicket.status === "running"
                ? "Executing against PostgreSQL…"
                : selectedTicket.status === "queued"
                  ? cfg?.scheduledAt
                    ? `Scheduled ${cfg.scheduledAt}`
                    : cfg?.timing === "manual"
                      ? "Awaiting manual trigger"
                      : "Queued for worker"
                  : `${cfg?.transactionMode === "autocommit" ? "Autocommit" : "Single TX"}`
            }
          />
          <PipelineStep
            step="3. Rollback Readiness"
            state={selectedTicket.rollbackSql ? "done" : "skipped"}
            detail={selectedTicket.rollbackSql ? "Rollback SQL attached" : "Compensate via new ticket"}
          />
        </div>

        <div className="grid gap-5">
          {/* Manual Reconciliation Box when outcome is uncertain (PRD 7.2 / Spec 4.2) */}
          {selectedTicket.status === "needs_reconciliation" && (
            <section className="rounded-lg border border-[#d9c99e] bg-[#fdf9ec] p-5 text-xs text-[#6e5314]">
              <h2 className="text-sm font-bold">Manual database outcome verification required</h2>
              <p className="mt-1 leading-relaxed">
                Execution was interrupted or the PostgreSQL <code className="font-mono">COMMIT</code> acknowledgement was
                lost. PGOne <strong>never automatically replays</strong> uncertain write operations. Inspect{" "}
                <code className="font-mono">{selectedTicket.databaseName}</code> in the SQL Workbench or Catalog first,
                then record your verification conclusion below.
              </p>
              {selectedTicket.errorMessage && (
                <p className="mt-2 rounded border border-[#e6d9b8] bg-card px-3 py-2 font-mono text-[11px]">
                  {selectedTicket.errorMessage}
                </p>
              )}

              <form onSubmit={(e) => void handleReconcile(e, selectedTicket)} className="mt-4 grid gap-3 sm:grid-cols-[220px_1fr_auto]">
                <Select
                  value={reconcileOutcome}
                  onValueChange={(v) => {
                    if (v) setReconcileOutcome(v as "succeeded" | "failed");
                  }}
                >
                  <SelectTrigger className="bg-card text-foreground" aria-label="Verified outcome">
                    <SelectValue>
                      {(v: string | null) =>
                        v === "failed" ? "Confirmed NOT committed" : "Confirmed committed"
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="succeeded">Confirmed committed in DB</SelectItem>
                    <SelectItem value="failed">Confirmed rolled back / not applied</SelectItem>
                  </SelectContent>
                </Select>

                <Input
                  value={reconcileNote}
                  onChange={(e) => setReconcileNote(e.target.value)}
                  placeholder="Verification note (e.g. Checked orders row #90043 in SQL workbench — status is paid)"
                  className="bg-card text-foreground"
                  aria-label="Reconciliation verification note"
                  required
                />

                <Button type="submit" disabled={actionBusy || !reconcileNote.trim()}>
                  {actionBusy ? "Saving…" : "Record verification"}
                </Button>
              </form>
            </section>
          )}

          {/* Target Snapshot & Execution Configuration */}
          <section className="rounded-lg border border-border bg-card p-5">
            <h2 className="mb-3 text-sm font-semibold">Immutable target snapshot &amp; execution policy</h2>
            <dl className="grid gap-3.5 text-xs sm:grid-cols-4">
              <div>
                <dt className="text-muted-foreground">Target</dt>
                <dd className="mt-0.5 font-mono font-semibold">
                  {selectedTicket.targetSnapshot?.serverName ?? server.name} / {selectedTicket.databaseName}
                  {selectedTicket.targetSnapshot?.databaseOid
                    ? ` (OID ${selectedTicket.targetSnapshot.databaseOid})`
                    : ""}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Execution role</dt>
                <dd className="mt-0.5 font-mono">
                  {selectedTicket.executionRole} · by {selectedTicket.createdBy}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Transaction &amp; timeouts</dt>
                <dd className="mt-0.5 font-mono">
                  {cfg?.transactionMode === "autocommit" ? "autocommit" : "single_tx"} · stmt{" "}
                  {cfg?.statementTimeoutSec ?? 300}s / lock {cfg?.lockTimeoutSec ?? 5}s
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Duration &amp; Job</dt>
                <dd className="mt-0.5 font-mono">
                  {selectedTicket.durationMs !== undefined ? `${selectedTicket.durationMs} ms` : "Pending rollout"}
                  {selectedTicket.jobId ? ` · ${selectedTicket.jobId}` : ""}
                </dd>
              </div>
              {selectedTicket.reconciliationNote && (
                <div className="sm:col-span-4 rounded-md border border-border bg-[#fbfbf9] px-3 py-2">
                  <span className="font-semibold">Manual reconciliation ({selectedTicket.reconciledBy}): </span>
                  <span>{selectedTicket.reconciliationNote}</span>
                </div>
              )}
              <div className="sm:col-span-4 border-t border-border pt-3">
                <dt className="text-muted-foreground">Reason</dt>
                <dd className="mt-1 text-sm text-foreground">{selectedTicket.reason}</dd>
              </div>
            </dl>
          </section>

          {selectedTicket.status === "failed" && selectedTicket.errorMessage && (
            <div className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] p-4 text-xs text-[#812231]">
              <p className="font-semibold">
                Execution failed{selectedTicket.failedStage ? ` (stage: ${selectedTicket.failedStage})` : ""}
                {selectedTicket.errorCode ? ` · ${selectedTicket.errorCode}` : ""}
              </p>
              <p className="mt-1 font-mono">{selectedTicket.errorMessage}</p>
            </div>
          )}

          {selectedTicket.status === "cancelled" && selectedTicket.errorMessage && (
            <div className="rounded-md border border-border bg-[#fbfbf9] p-4 text-xs text-muted-foreground">
              <p className="font-semibold text-foreground">Rollout cancelled</p>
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
                  <li key={st.index} className="px-3.5 py-2.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono">
                        Statement #{st.index} · <strong>{st.tag}</strong>
                      </span>
                      <div className="flex items-center gap-2">
                        {st.affectedRows !== undefined && (
                          <span className="font-mono text-muted-foreground">{st.affectedRows} row(s)</span>
                        )}
                        {selectedTicket.status === "needs_reconciliation" ? (
                          <Badge variant="warn">Outcome uncertain</Badge>
                        ) : st.uncommitted ? (
                          <Badge variant="warn">Uncommitted (rolled back)</Badge>
                        ) : st.tag.startsWith("FAILED") ? (
                          <Badge variant="error">Aborted</Badge>
                        ) : (
                          <Badge variant="ok">Committed</Badge>
                        )}
                      </div>
                    </div>
                    {st.errorMessage && (
                      <p className="mt-1 font-mono text-[11px] text-destructive">{st.errorMessage}</p>
                    )}
                  </li>
                ))}
              </ul>
            </section>
          )}

          {/* Persisted Status & Audit Timeline */}
          {selectedTicket.timeline && selectedTicket.timeline.length > 0 && (
            <section className="rounded-lg border border-border bg-card p-5">
              <h2 className="mb-2.5 text-sm font-semibold">Status &amp; audit timeline</h2>
              <ul className="divide-y divide-border rounded-md border border-border text-xs">
                {selectedTicket.timeline.map((evt) => (
                  <li key={evt.id} className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5">
                    <div className="min-w-0">
                      <span className="font-mono font-semibold">{evt.action}</span>
                      <span className="ml-2 text-muted-foreground">by {evt.actor}</span>
                      <p className="mt-0.5 text-muted-foreground">{evt.detail}</p>
                    </div>
                    <span className="font-mono text-[11px] text-muted-foreground">
                      {new Date(evt.createdAt).toLocaleString()}
                    </span>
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
  const tickets = ticketsListQuery.data ?? [];

  return (
    <section className="w-full min-w-0" aria-labelledby="tickets-heading">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 id="tickets-heading" className="text-3xl font-bold tracking-tight">
            Change tickets
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            Audited DDL migrations &amp; DML data changes with SQL policy review and transactional rollout tracking on{" "}
            <strong>{server.name}</strong>.
          </p>
        </div>
        <Button render={<Link to={`${base}/tickets/new`} />} className="min-h-10 px-4">
          Create ticket
        </Button>
      </div>

      {/* Filters: Database / Status / Workflow / Number or Title Search */}
      <div className="mb-4 flex flex-wrap items-center gap-3 text-xs">
        <Select
          value={dbFilter}
          onValueChange={(v) => {
            if (v) setDbFilter(v);
          }}
        >
          <SelectTrigger className="h-8 w-44 bg-card" aria-label="Filter by database">
            <SelectValue>
              {(v: string | null) => {
                if (!v || v === "all") return "All databases";
                const match = userDbs.find((d) => d.id === v);
                return match ? `DB: ${match.name}` : "Database";
              }}
            </SelectValue>
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">All databases</SelectItem>
            {userDbs.map((d) => (
              <SelectItem key={d.id} value={d.id}>
                <span className="font-mono">{d.name}</span>
              </SelectItem>
            ))}
          </SelectContent>
        </Select>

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
            <SelectItem value="running">Running</SelectItem>
            <SelectItem value="queued">Queued / Scheduled</SelectItem>
            <SelectItem value="failed">Failed</SelectItem>
            <SelectItem value="needs_reconciliation">Needs check</SelectItem>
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

        <Input
          value={searchQuery}
          onChange={(e) => setSearchQuery(e.target.value)}
          placeholder="Search #number, title, or reason…"
          aria-label="Search tickets"
          className="h-8 w-60 bg-card text-xs"
        />
      </div>

      <div className="overflow-hidden rounded-lg border border-border bg-card">
        {ticketsListQuery.isLoading ? (
          <p className="px-5 py-6 text-xs text-muted-foreground">Loading change tickets…</p>
        ) : tickets.length === 0 ? (
          <div className="px-5 py-8 text-center text-xs text-muted-foreground">
            <p className="font-semibold text-foreground">No matching change tickets</p>
            <p className="mt-1">
              Create a new DDL or DML ticket, or carry a write statement from the SQL Workbench to execute and audit it
              here.
            </p>
          </div>
        ) : (
          <ul className="divide-y divide-border">
            {tickets.map((t) => (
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
                      {t.config?.transactionMode === "autocommit" && <Badge variant="neutral">Autocommit</Badge>}
                    </div>
                    <p className="mt-1 text-xs text-muted-foreground">
                      Database: <span className="font-mono">{t.databaseName}</span> · Role:{" "}
                      <span className="font-mono">{t.executionRole}</span> · Reason: {t.reason} ·{" "}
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
        )}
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
    active: <Badge variant="default">Active</Badge>,
    pending: <Badge variant="warn">Pending</Badge>,
    failed: <Badge variant="error">Attention</Badge>,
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
