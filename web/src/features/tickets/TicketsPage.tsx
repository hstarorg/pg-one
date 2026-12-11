import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "react-router";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { Textarea } from "@/shared/ui/textarea";
import {
  listDatabaseRelations,
  listDatabaseSchemas,
  listServerDatabases,
  type CatalogRelationSummary,
} from "../catalog/api";
import { listServerRoles } from "../roles/api";
import { TicketStatusBadge } from "../servers/ServerHomePage";
import { serverPath, type ManagedServer } from "../servers/api";
import { useWorkspaceDrafts } from "../workspace/draftContext";
import {
  cancelServerJob,
  createServerTicket,
  executeServerTicket,
  getServerTicket,
  listServerTicketsPage,
  reconcileServerJob,
  updateServerTicketDraft,
  type SqlReviewFinding,
  type TicketExecutionTiming,
  type TicketItem,
  type TicketTransactionMode,
} from "./api";

const DB_DEFAULT_SCHEMA_VALUE = "__database_default__";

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

  if (
    /^(?:[\s;]*)(BEGIN|COMMIT|ROLLBACK|SAVEPOINT|RELEASE|START\s+TRANSACTION)\b/im.test(cleaned) ||
    /\b(BEGIN|COMMIT|ROLLBACK|SAVEPOINT)\s*;/i.test(cleaned + ";")
  ) {
    findings.push({
      ruleId: "pg.statement.no-explicit-tx",
      level: "error",
      title: "Explicit transaction control is prohibited",
      detail:
        "PGOne manages transaction boundaries automatically when executing the ticket. Remove BEGIN / COMMIT / ROLLBACK.",
    });
  }

  if (
    /\b(?:SET\s+(?:LOCAL\s+|SESSION\s+)?(?:ROLE|AUTHORIZATION)|RESET\s+(?:ROLE|ALL|SESSION\s+AUTHORIZATION)|DISCARD\s+ALL)\b/i.test(
      cleaned,
    )
  ) {
    findings.push({
      ruleId: "pg.security.no-inline-set-role",
      level: "error",
      title: "Inline SET/RESET ROLE or SET SESSION AUTHORIZATION is prohibited",
      detail:
        "Select the desired PostgreSQL Execution role in the Target & Identity panel so PGOne enforces and audits the exact execution identity.",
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
      title: "CONCURRENTLY cannot run inside a single transaction block",
      detail:
        'PostgreSQL rejects CREATE/DROP/REINDEX CONCURRENTLY inside BEGIN…COMMIT. Switch Transaction Mode to "Autocommit per statement".',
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
        detail: "Will modify or delete every row in the target table. Explicit risk confirmation will be required at execution.",
      });
    }

    if (/\b(DROP\s+(TABLE|SCHEMA|COLUMN|INDEX|VIEW|SEQUENCE)|TRUNCATE)\b/i.test(stmt)) {
      findings.push({
        ruleId: "pg.ddl.destructive-operation",
        level: "warning",
        statementIndex: stmtNo,
        title: `Statement #${stmtNo}: Destructive DROP / TRUNCATE detected`,
        detail: "Irreversible metadata or table data removal. Explicit risk confirmation will be required at execution.",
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

function countSqlStatements(sqlText: string): number {
  return sqlText
    .replace(/--.*$/gm, "")
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .split(";")
    .map((s) => s.trim())
    .filter(Boolean).length;
}

export function TicketsPage({ server, createMode = false }: { server: ManagedServer; createMode?: boolean }) {
  const { ticketId } = useParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { ticketSeed, setTicketSeed } = useWorkspaceDrafts();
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

  // List filters & keyset cursor pagination stack (cursorStack[0] is always "" for Page 1)
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [kindFilter, setKindFilter] = useState<string>("all");
  const [sourceFilter, setSourceFilter] = useState<string>("all");
  const [dbFilter, setDbFilter] = useState<string>("all");
  const [searchQuery, setSearchQuery] = useState<string>("");
  const [pageSize, setPageSize] = useState<number>(20);
  const [cursorStack, setCursorStack] = useState<string[]>([""]);

  const currentCursor = cursorStack[cursorStack.length - 1] ?? "";
  const currentPageNumber = cursorStack.length;

  function resetToFirstPage() {
    setCursorStack([""]);
  }

  // 2. Ticket List Query (keyset paginated; polls automatically if any ticket on current page is queued or running)
  const ticketsListQuery = useQuery({
    queryKey: [
      "tickets",
      server.id,
      "list",
      { statusFilter, kindFilter, sourceFilter, dbFilter, searchQuery, currentCursor, pageSize },
    ] as const,
    queryFn: ({ signal }) =>
      listServerTicketsPage(
        server.id,
        {
          status: statusFilter,
          kind: kindFilter,
          source: sourceFilter,
          databaseId: dbFilter,
          q: searchQuery,
          cursor: currentCursor || undefined,
          limit: pageSize,
        },
        signal,
      ),
    enabled: !createMode && !ticketId,
    refetchInterval: (query) => {
      const list = query.state.data?.tickets ?? [];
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

  // Step 1: Ticket Creation / Draft Editing State (focused strictly on WHAT & WHO, never executes directly!)
  const [editingDraftId, setEditingDraftId] = useState<string | null>(null);
  const [editingDraftRevision, setEditingDraftRevision] = useState<number>(1);
  const [targetDbId, setTargetDbId] = useState("");
  const [defaultSchema, setDefaultSchema] = useState<string>("public");
  const [executionRole, setExecutionRole] = useState<string>(server.adminUsername);
  const [kind, setKind] = useState<"DDL" | "DML">("DML");
  const [title, setTitle] = useState("");
  const [reason, setReason] = useState("");
  const [sqlText, setSqlText] = useState("");
  const [reviewChecked, setReviewChecked] = useState(false);
  const [savingDraft, setSavingDraft] = useState(false);
  const [formError, setFormError] = useState("");

  // Step 2: Execute Confirmation Modal State on Ticket Detail View (focused on HOW & WHEN to run)
  const [executeOpen, setExecuteOpen] = useState(false);
  const [execTiming, setExecTiming] = useState<TicketExecutionTiming>("immediate");
  const [execScheduledAt, setExecScheduledAt] = useState("");
  const [execTxMode, setExecTxMode] = useState<TicketTransactionMode>("single_tx");
  const [execStmtTimeoutSec, setExecStmtTimeoutSec] = useState("300");
  const [execLockTimeoutSec, setExecLockTimeoutSec] = useState("5");
  const [showAdvancedTimeouts, setShowAdvancedTimeouts] = useState(false);
  const [execRiskConfirmed, setExecRiskConfirmed] = useState(false);
  const [execError, setExecError] = useState("");
  const execIdempotencyKeyRef = useRef<string>(makeIdempotencyKey("exec"));

  // Other Detail Action States (Cancel / Reconcile / Promote Scheduled)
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

  // Consume incoming seed from SQL Workbench ("Carry into new Ticket") or "Clone into new ticket"
  useEffect(() => {
    if (ticketSeed) {
      setEditingDraftId(null);
      if (ticketSeed.databaseId) setTargetDbId(ticketSeed.databaseId);
      if (ticketSeed.defaultSchema !== undefined) {
        setDefaultSchema(ticketSeed.defaultSchema || DB_DEFAULT_SCHEMA_VALUE);
      }
      if (ticketSeed.executionRole) setExecutionRole(ticketSeed.executionRole);
      if (ticketSeed.kind) setKind(ticketSeed.kind);
      if (ticketSeed.title) setTitle(ticketSeed.title);
      if (ticketSeed.reason) setReason(ticketSeed.reason);
      if (ticketSeed.sqlText) {
        setSqlText(ticketSeed.sqlText);
        // Auto-detect schema prefix from incoming SQL (e.g. `UPDATE blog.posts ...` -> select `blog`)
        if (!ticketSeed.defaultSchema) {
          const m = ticketSeed.sqlText.match(
            /\b(?:UPDATE|INTO|FROM|TABLE)\s+(?:IF\s+(?:NOT\s+)?EXISTS\s+)?(?:"?([a-z0-9_]+)"?)\.(?:"?[a-z0-9_]+"?)/i,
          );
          if (m?.[1]) setDefaultSchema(m[1]);
        }
      }
      setTicketSeed(null);
    }
  }, [ticketSeed, setTicketSeed]);

  const targetDb = userDbs.find((d) => d.id === targetDbId) ?? userDbs[0];

  // Live cluster roles & target DB schemas for Execution Role picker and schema-owner smart recommendation
  const rolesQuery = useQuery({
    queryKey: ["roles", server.id, "list"] as const,
    queryFn: ({ signal }) => listServerRoles(server.id, signal),
    enabled: Boolean(createMode || editingDraftId),
    staleTime: 15_000,
  });

  const schemasQuery = useQuery({
    queryKey: ["catalog", server.id, "db", targetDb?.id, "schemas"] as const,
    queryFn: ({ signal }) => listDatabaseSchemas(server.id, targetDb!.id, signal),
    enabled: Boolean((createMode || editingDraftId) && targetDb?.id),
    staleTime: 15_000,
  });

  const userSchemas = useMemo(() => {
    const list = (schemasQuery.data ?? []).filter((s) => !s.isSystem);
    return list.length > 0 ? list : [{ oid: 2200, name: "public", owner: server.adminUsername }];
  }, [schemasQuery.data, server.adminUsername]);

  // Keep defaultSchema valid when switching target database
  useEffect(() => {
    if (defaultSchema === DB_DEFAULT_SCHEMA_VALUE) return;
    if (schemasQuery.data && !userSchemas.some((s) => s.name === defaultSchema)) {
      const first = userSchemas[0];
      setDefaultSchema(first ? first.name : DB_DEFAULT_SCHEMA_VALUE);
    }
  }, [defaultSchema, schemasQuery.data, userSchemas]);

  function handleSelectDefaultSchema(nextSchema: string) {
    setDefaultSchema(nextSchema);
    if (nextSchema !== DB_DEFAULT_SCHEMA_VALUE) {
      const matched = userSchemas.find((s) => s.name === nextSchema);
      if (matched?.owner && matched.owner !== "postgres") {
        setExecutionRole(matched.owner);
      }
    }
  }

  const selectableRoles = useMemo(() => {
    const raw = rolesQuery.data ?? [];
    const seen = new Set<string>([server.adminUsername]);
    const list: { name: string; label: string }[] = [{ name: server.adminUsername, label: "Server Admin" }];

    const schemaOwners = new Map<string, string[]>();
    for (const sch of schemasQuery.data ?? []) {
      if (!sch.isSystem && sch.owner && sch.owner !== server.adminUsername) {
        const prev = schemaOwners.get(sch.owner) ?? [];
        prev.push(sch.name);
        schemaOwners.set(sch.owner, prev);
      }
    }

    for (const r of raw) {
      if (seen.has(r.name)) continue;
      if (r.name.startsWith("pg_")) continue;
      if (r.isSuperuser) continue;
      if (server.queryConnectionEnabled && r.name === server.queryUsername) continue;
      seen.add(r.name);

      const ownedSchemas = schemaOwners.get(r.name);
      const isDbOwner = targetDb?.owner === r.name;
      const tags: string[] = [];
      if (isDbOwner) tags.push(`${targetDb.name} DB owner`);
      if (ownedSchemas?.length) tags.push(`owns schema ${ownedSchemas.join(", ")}`);
      list.push({
        name: r.name,
        label: tags.join(" · ") || (r.canLogin ? "login role" : "nologin role"),
      });
    }

    if (executionRole && !seen.has(executionRole)) {
      list.push({ name: executionRole, label: "selected role" });
    }
    return list;
  }, [
    executionRole,
    rolesQuery.data,
    schemasQuery.data,
    server.adminUsername,
    server.queryConnectionEnabled,
    server.queryUsername,
    targetDb,
  ]);

  const suggestedOwnerRole = useMemo(() => {
    if (executionRole !== server.adminUsername) return null;
    const schemas = (schemasQuery.data ?? []).filter((s) => !s.isSystem);
    if (schemas.length === 0) return null;

    const cleaned = sqlText.replace(/--.*$/gm, "").replace(/\/\*[\s\S]*?\*\//g, "");
    const match = cleaned.match(
      /\b(?:CREATE\s+(?:UNLOGGED\s+)?(?:TABLE|VIEW|SEQUENCE|TYPE|FUNCTION)|CREATE\s+(?:UNIQUE\s+)?INDEX(?:\s+CONCURRENTLY)?(?:\s+IF\s+NOT\s+EXISTS)?\s+[a-z0-9_"]+\s+ON|ALTER\s+(?:TABLE|VIEW|SEQUENCE)|DROP\s+(?:TABLE|VIEW|SEQUENCE)|TRUNCATE(?:\s+TABLE)?|INSERT\s+INTO|UPDATE|DELETE\s+FROM)\s+(?:IF\s+(?:NOT\s+)?EXISTS\s+)?(?:"?([a-z0-9_]+)"?)\.(?:"?[a-z0-9_]+"?)/i,
    );
    const schemaName = match?.[1];
    if (!schemaName) {
      if (targetDb?.owner && targetDb.owner !== server.adminUsername && kind === "DDL") {
        return { role: targetDb.owner, reason: `database "${targetDb.name}" owner` };
      }
      return null;
    }
    const matchedSchema = schemas.find((s) => s.name.toLowerCase() === schemaName.toLowerCase());
    if (matchedSchema?.owner && matchedSchema.owner !== server.adminUsername) {
      return {
        role: matchedSchema.owner,
        reason: `owner of schema "${matchedSchema.name}"`,
      };
    }
    return null;
  }, [executionRole, kind, schemasQuery.data, server.adminUsername, sqlText, targetDb]);

  const relationsQuery = useQuery({
    queryKey: ["catalog", server.id, "db", targetDb?.id, "relations"] as const,
    queryFn: ({ signal }) => listDatabaseRelations(server.id, targetDb!.id, signal),
    enabled: Boolean((createMode || editingDraftId) && targetDb?.id),
    staleTime: 15_000,
  });

  // During creation, auto-infer default txMode (`autocommit` if SQL contains CONCURRENTLY, else `single_tx`)
  const inferredDraftTxMode: TicketTransactionMode = /\bCONCURRENTLY\b/i.test(sqlText) ? "autocommit" : "single_tx";

  const findings = useMemo(
    () => runClientSqlReview(sqlText, kind, inferredDraftTxMode, relationsQuery.data ?? []),
    [sqlText, kind, inferredDraftTxMode, relationsQuery.data],
  );
  const blockingErrors = findings.filter((f) => f.level === "error");
  const warnings = findings.filter((f) => f.level === "warning");
  const infos = findings.filter((f) => f.level === "info");
  const statementCount = useMemo(() => countSqlStatements(sqlText), [sqlText]);

  const selectedTicket = ticketDetailQuery.data;

  // Refresh catalog & audit caches once a viewed ticket reaches succeeded
  useEffect(() => {
    if (selectedTicket?.status === "succeeded") {
      void queryClient.invalidateQueries({ queryKey: ["catalog", server.id] });
      void queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] });
      void queryClient.invalidateQueries({ queryKey: ["tickets", server.id, "recent"] });
    }
  }, [queryClient, selectedTicket?.status, server.id]);

  // Live review inside Execute Modal when user switches between single_tx and autocommit
  const execModalFindings = useMemo(() => {
    if (!selectedTicket) return [];
    return runClientSqlReview(selectedTicket.sqlText, selectedTicket.kind, execTxMode, []);
  }, [execTxMode, selectedTicket]);
  const execModalErrors = execModalFindings.filter((f) => f.level === "error");
  const execModalWarnings = execModalFindings.filter((f) => f.level === "warning");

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
    setDefaultSchema(draft.config.defaultSchema || DB_DEFAULT_SCHEMA_VALUE);
    setExecutionRole(draft.executionRole || server.adminUsername);
    setKind(draft.kind);
    setTitle(draft.title);
    setReason(draft.reason);
    setSqlText(draft.sqlText);
    setFormError("");
  }

  function openExecuteDialog(ticket: TicketItem) {
    const defaultTxMode: TicketTransactionMode = /\bCONCURRENTLY\b/i.test(ticket.sqlText)
      ? "autocommit"
      : ticket.config.transactionMode || "single_tx";
    setExecTiming(ticket.config.timing === "scheduled" ? "scheduled" : "immediate");
    setExecScheduledAt(ticket.config.scheduledAt ?? "");
    setExecTxMode(defaultTxMode);
    setExecStmtTimeoutSec(String(ticket.config.statementTimeoutSec || 300));
    setExecLockTimeoutSec(String(ticket.config.lockTimeoutSec || 5));
    setShowAdvancedTimeouts(false);
    setExecRiskConfirmed(false);
    setExecError("");
    execIdempotencyKeyRef.current = makeIdempotencyKey("exec");
    setExecuteOpen(true);
  }

  // Step 1 Handler: Save ticket (creates a safe staged draft and navigates to detail view for review before execution!)
  async function handleSaveTicket(e: FormEvent) {
    e.preventDefault();
    if (savingDraft) return;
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
      setFormError("Enter at least one SQL statement.");
      return;
    }
    if (blockingErrors.length > 0) {
      setFormError(
        `SQL Review blocked saving (${blockingErrors.length} policy error): ${blockingErrors[0]!.title}. Fix the SQL error first.`,
      );
      return;
    }

    const defaultConfig = {
      defaultSchema: defaultSchema !== DB_DEFAULT_SCHEMA_VALUE ? defaultSchema : undefined,
      timing: "immediate" as const,
      transactionMode: inferredDraftTxMode,
      statementTimeoutSec: 300,
      lockTimeoutSec: 5,
    };

    setSavingDraft(true);
    try {
      let saved: TicketItem;
      if (editingDraftId) {
        saved = await updateServerTicketDraft(server.id, editingDraftId, {
          databaseId: targetDb.id,
          executionRole,
          kind,
          title: title.trim(),
          reason: reason.trim(),
          sqlText: sqlText.trim(),
          config: defaultConfig,
          revision: editingDraftRevision,
        });
        setEditingDraftId(null);
      } else {
        saved = await createServerTicket(server.id, {
          databaseId: targetDb.id,
          executionRole,
          kind,
          title: title.trim(),
          reason: reason.trim(),
          sqlText: sqlText.trim(),
          config: defaultConfig,
          asDraft: true,
        });
      }

      await refreshAllTickets(saved.id);
      navigate(`${base}/tickets/${saved.id}`);
    } catch (cause) {
      setFormError(errorMessage(cause));
    } finally {
      setSavingDraft(false);
    }
  }

  // Step 2 Handler: Confirm & run (or schedule) from the Execute Dialog on Ticket Detail View
  async function handleConfirmExecute(e: FormEvent, ticket: TicketItem) {
    e.preventDefault();
    if (actionBusy) return;
    setExecError("");

    if (execModalErrors.length > 0) {
      setExecError(execModalErrors[0]!.title + ": " + execModalErrors[0]!.detail);
      return;
    }
    if (execTiming === "scheduled" && !execScheduledAt.trim()) {
      setExecError("Choose a scheduled execution date and time.");
      return;
    }
    if (execModalWarnings.length > 0 && !execRiskConfirmed) {
      setExecError("Please acknowledge the SQL Review warning(s) before executing.");
      return;
    }

    setActionBusy(true);
    try {
      await executeServerTicket(
        server.id,
        ticket.id,
        {
          revision: ticket.revision,
          confirmWarnings: execModalWarnings.length > 0 && execRiskConfirmed,
          config: {
            defaultSchema: ticket.config.defaultSchema,
            timing: execTiming,
            scheduledAt: execTiming === "scheduled" ? execScheduledAt : undefined,
            transactionMode: execTxMode,
            statementTimeoutSec: Math.max(5, Number(execStmtTimeoutSec) || 300),
            lockTimeoutSec: Math.max(1, Number(execLockTimeoutSec) || 5),
            skipSqlReviewWarnings: execModalWarnings.length > 0 && execRiskConfirmed,
          },
        },
        execIdempotencyKeyRef.current,
      );
      setExecuteOpen(false);
      await refreshAllTickets(ticket.id);
    } catch (cause) {
      setExecError(errorMessage(cause));
    } finally {
      setActionBusy(false);
    }
  }

  async function handlePromoteScheduledNow(ticket: TicketItem) {
    setActionError("");
    setActionBusy(true);
    try {
      await executeServerTicket(server.id, ticket.id, { confirmWarnings: true }, makeIdempotencyKey("promote"));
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
  // VIEW A: Step 1 — Clean Ticket Creation & Editing (Never executes directly!)
  // ============================================================================
  if (createMode || editingDraftId) {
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
              <span>{editingDraftId ? "Edit ticket" : "Create change ticket"}</span>
            </div>
            <h1 id="new-ticket-heading" className="text-3xl font-bold tracking-tight">
              {editingDraftId ? "Edit database change ticket" : "Create database change ticket"}
            </h1>
            <p className="mt-1 text-sm text-muted-foreground">
              Draft and verify your SQL against target database &amp; execution role first. Nothing executes until you
              confirm on the ticket page.
            </p>
          </div>
        </div>

        <form onSubmit={(e) => void handleSaveTicket(e)} className="grid items-start gap-6 lg:grid-cols-[1.5fr_1fr]">
          {/* LEFT MAIN PANE: Change Type, Title & Reason, Change SQL, Live SQL Review */}
          <div className="grid gap-5 rounded-lg border border-border border-t-[3px] border-t-primary bg-card p-6">
            {/* 1. Change Type Cards */}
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
                    Insert, update, or delete business rows with affected-row tracking and audit traceability.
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
                    Create or evolve tables, columns, constraints, and indexes with lock-safety linting.
                  </p>
                </button>
              </div>
            </div>

            {/* 2. Title & Reason */}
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
                      : "Upgrade customer plan to pro"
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

            {/* 3. Single Clean Change SQL Editor */}
            <div className="field">
              <div className="flex items-center justify-between gap-2">
                <Label htmlFor="tkt-sql">Change SQL</Label>
                <span className="font-mono text-xs text-muted-foreground">
                  {statementCount} {statementCount === 1 ? "statement" : "statements"}
                </span>
              </div>
              <Textarea
                id="tkt-sql"
                rows={9}
                value={sqlText}
                onChange={(e) => setSqlText(e.target.value)}
                className="font-mono text-xs leading-relaxed"
                aria-label="Change SQL statements"
                placeholder={
                  defaultSchema && defaultSchema !== DB_DEFAULT_SCHEMA_VALUE
                    ? `Enter DDL or DML statements (default search_path = "${defaultSchema}", pg_catalog)…`
                    : "Enter schema-qualified DDL or DML statements separated by semicolons…"
                }
                required
              />
            </div>

            {/* 4. Automated SQL Review Panel */}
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
              <div className="flex items-center gap-3">
                <Button
                  type="submit"
                  className="min-h-10 px-5"
                  disabled={savingDraft || blockingErrors.length > 0 || !targetDb}
                >
                  {savingDraft ? "Saving…" : editingDraftId ? "Save changes" : "Create ticket"}
                </Button>
                <span className="text-xs text-muted-foreground">
                  Next step: review target snapshot and choose when to execute.
                </span>
              </div>
              {editingDraftId ? (
                <Button type="button" variant="ghost" className="min-h-10" onClick={() => setEditingDraftId(null)}>
                  Cancel
                </Button>
              ) : (
                <Button render={<Link to={`${base}/tickets`} />} variant="ghost" className="min-h-10">
                  Cancel
                </Button>
              )}
            </div>
          </div>

          {/* RIGHT SIDEBAR: Strictly Target Database & Execution Identity */}
          <aside className="grid gap-4 rounded-lg border border-border bg-card p-5 lg:sticky lg:top-[116px]">
            <div className="border-b border-border pb-3">
              <h2 className="font-semibold">Target &amp; execution identity</h2>
              <p className="mt-0.5 text-xs text-muted-foreground">
                Choose which database and PostgreSQL role will own or run these statements.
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
            </div>

            {/* 2. Default Schema (search_path) */}
            <div className="field">
              <Label htmlFor="cfg-schema">Default schema (search_path)</Label>
              <Select
                value={defaultSchema}
                onValueChange={(v) => {
                  if (v) handleSelectDefaultSchema(v);
                }}
              >
                <SelectTrigger id="cfg-schema">
                  <SelectValue>
                    {(v: string | null) =>
                      !v || v === DB_DEFAULT_SCHEMA_VALUE ? "Database default (require schema prefix)" : v
                    }
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {userSchemas.map((s) => (
                    <SelectItem key={s.name} value={s.name}>
                      <span className="font-mono font-semibold">{s.name}</span>
                      <span className="ml-2 text-xs text-muted-foreground">owner: {s.owner}</span>
                    </SelectItem>
                  ))}
                  <SelectItem value={DB_DEFAULT_SCHEMA_VALUE}>
                    <span className="text-muted-foreground">Database default (multi-schema SQL)</span>
                  </SelectItem>
                </SelectContent>
              </Select>
              <small>
                {defaultSchema !== DB_DEFAULT_SCHEMA_VALUE ? (
                  <>
                    Sets <code className="font-mono">search_path = &quot;{defaultSchema}&quot;, pg_catalog</code> so
                    unqualified SQL resolves inside <code className="font-mono">{defaultSchema}</code>.
                  </>
                ) : (
                  "Uses PostgreSQL default search_path; qualify table names as schema.table."
                )}
              </small>
            </div>

            {/* 3. Execution Role (PostgreSQL identity / SET ROLE) */}
            <div className="field">
              <Label htmlFor="cfg-exec-role">Execution role (PostgreSQL)</Label>
              <Select
                value={executionRole}
                onValueChange={(v) => {
                  if (v) setExecutionRole(v);
                }}
              >
                <SelectTrigger id="cfg-exec-role">
                  <SelectValue>
                    {(v: string | null) =>
                      !v || v === server.adminUsername ? `${server.adminUsername} (Server Admin)` : v
                    }
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {selectableRoles.map((r) => (
                    <SelectItem key={r.name} value={r.name}>
                      <span className="font-mono font-semibold">{r.name}</span>
                      <span className="ml-2 text-xs text-muted-foreground">{r.label}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              <small>
                {executionRole === server.adminUsername ? (
                  <>
                    Runs directly as server admin <code className="font-mono">{server.adminUsername}</code>.
                  </>
                ) : (
                  <>
                    Switches session identity via <code className="font-mono">SET ROLE &quot;{executionRole}&quot;</code>{" "}
                    so new tables &amp; default privileges bind to <code className="font-mono">{executionRole}</code>.
                  </>
                )}
              </small>

              {suggestedOwnerRole && (
                <div className="mt-1.5 flex flex-wrap items-center justify-between gap-2 rounded-md border border-[#d9c99e] bg-[#fdf9ec] px-2.5 py-2 text-[11px] text-[#6e5314]">
                  <span>
                    Tip: <code className="font-mono font-semibold">{suggestedOwnerRole.role}</code> is{" "}
                    {suggestedOwnerRole.reason}.
                  </span>
                  <button
                    type="button"
                    onClick={() => setExecutionRole(suggestedOwnerRole.role)}
                    className="font-semibold underline hover:opacity-80"
                  >
                    Use {suggestedOwnerRole.role}
                  </button>
                </div>
              )}
            </div>

            <div className="rounded-md border border-border bg-[#fbfbf9] p-3 text-xs text-muted-foreground leading-relaxed">
              <strong className="text-foreground">Two-step safety:</strong> Saving this ticket will <strong>not</strong>{" "}
              modify PostgreSQL yet. You will review the ticket summary and choose <em>Execute now</em> or{" "}
              <em>Schedule</em> on the next screen.
            </div>
          </aside>
        </form>
      </section>
    );
  }

  // ============================================================================
  // VIEW B: Step 2 — Ticket Review & Execution Control Page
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
    const isDraft = selectedTicket.status === "draft";
    const detailStmtCount = countSqlStatements(selectedTicket.sqlText);
    const detailWarnings = (selectedTicket.reviewFindings ?? []).filter((f) => f.level === "warning");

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
            </div>
            <div className="flex flex-wrap items-center gap-2.5">
              <h1 id="ticket-detail-heading" className="text-2xl font-bold tracking-tight">
                {selectedTicket.title}
              </h1>
              <Badge variant="mono">{selectedTicket.kind}</Badge>
              <TicketSourceBadge source={selectedTicket.source} />
              <TicketStatusBadge status={selectedTicket.status} />
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            {isDraft && (
              <>
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  onClick={() => loadDraftIntoEditor(selectedTicket)}
                >
                  Edit ticket
                </Button>
                <Button type="button" size="sm" onClick={() => openExecuteDialog(selectedTicket)}>
                  Execute ticket…
                </Button>
              </>
            )}

            {selectedTicket.status === "queued" && (
              <>
                {cfg?.timing === "scheduled" && (
                  <Button
                    type="button"
                    size="sm"
                    disabled={actionBusy}
                    onClick={() => void handlePromoteScheduledNow(selectedTicket)}
                  >
                    Run now instead
                  </Button>
                )}
                <Button
                  type="button"
                  variant="destructive"
                  size="sm"
                  disabled={actionBusy}
                  onClick={() => void handleCancelTicketJob(selectedTicket)}
                >
                  Cancel queued run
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

            {!isDraft && !selectedTicket.sqlText.includes("PASSWORD '********'") && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => {
                  setTicketSeed({
                    databaseId: selectedTicket.databaseId,
                    defaultSchema: selectedTicket.config.defaultSchema,
                    executionRole: selectedTicket.executionRole,
                    kind: selectedTicket.kind,
                    title: `${selectedTicket.title} (copy)`,
                    reason: selectedTicket.reason,
                    sqlText: selectedTicket.sqlText,
                  });
                  navigate(`${base}/tickets/new`);
                }}
              >
                Clone into new ticket
              </Button>
            )}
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

        {/* Prominent Ready-to-Execute Banner when ticket is in draft state */}
        {isDraft && (
          <div className="mb-5 flex flex-wrap items-center justify-between gap-4 rounded-lg border border-primary/30 bg-accent/55 px-5 py-4">
            <div className="min-w-0">
              <p className="text-sm font-bold text-foreground">
                Ticket #{selectedTicket.number} is saved and ready for execution
              </p>
              <p className="mt-0.5 text-xs text-muted-foreground">
                Verify the target database (<code className="font-mono font-semibold">{selectedTicket.databaseName}</code>
                ), execution role (<code className="font-mono font-semibold">{selectedTicket.executionRole}</code>), and{" "}
                {detailStmtCount} SQL {detailStmtCount === 1 ? "statement" : "statements"} below, then click{" "}
                <strong>Execute ticket…</strong> to run now or schedule.
              </p>
            </div>
            <Button type="button" onClick={() => openExecuteDialog(selectedTicket)}>
              Execute ticket…
            </Button>
          </div>
        )}

        <div className="grid gap-5">
          {/* Manual Reconciliation Box when outcome is uncertain */}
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

              <form
                onSubmit={(e) => void handleReconcile(e, selectedTicket)}
                className="mt-4 grid gap-3 sm:grid-cols-[220px_1fr_auto]"
              >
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
                  placeholder="Verification note (e.g. Checked customer row in SQL workbench — plan is pro)"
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

          {/* Target Snapshot & Execution Metadata */}
          <section className="rounded-lg border border-border bg-card p-5">
            <h2 className="mb-3 text-sm font-semibold">
              {isDraft ? "Target & execution identity" : "Immutable target snapshot & execution policy"}
            </h2>
            <dl className="grid gap-3.5 text-xs sm:grid-cols-4">
              <div>
                <dt className="text-muted-foreground">Target &amp; schema</dt>
                <dd className="mt-0.5 font-mono font-semibold">
                  {selectedTicket.targetSnapshot?.serverName ?? server.name} / {selectedTicket.databaseName}
                  {(selectedTicket.targetSnapshot?.defaultSchema || cfg?.defaultSchema) && (
                    <span className="text-primary">
                      .{selectedTicket.targetSnapshot?.defaultSchema ?? cfg?.defaultSchema}
                    </span>
                  )}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Execution role</dt>
                <dd className="mt-0.5 font-mono">
                  <span className="font-semibold">{selectedTicket.executionRole}</span>
                  {selectedTicket.executionRole !== server.adminUsername ? " (SET ROLE)" : " (Admin)"} · by{" "}
                  {selectedTicket.createdBy}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Transaction mode</dt>
                <dd className="mt-0.5 font-mono">
                  {isDraft
                    ? "Selected on execute"
                    : `${cfg?.transactionMode === "autocommit" ? "autocommit" : "single_tx"} · stmt ${
                        cfg?.statementTimeoutSec ?? 300
                      }s / lock ${cfg?.lockTimeoutSec ?? 5}s`}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Execution status</dt>
                <dd className="mt-0.5 font-mono">
                  {selectedTicket.durationMs !== undefined
                    ? `${selectedTicket.durationMs} ms`
                    : selectedTicket.status === "queued" && cfg?.scheduledAt
                      ? `Scheduled ${cfg.scheduledAt}`
                      : isDraft
                        ? "Not executed yet"
                        : selectedTicket.status}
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
              <p className="font-semibold text-foreground">Execution cancelled</p>
              <p className="mt-1 font-mono">{selectedTicket.errorMessage}</p>
            </div>
          )}

          {/* SQL Review Findings on Detail Page (if warnings/advisories exist) */}
          {selectedTicket.reviewFindings && selectedTicket.reviewFindings.length > 0 && (
            <section className="rounded-lg border border-border bg-card p-5">
              <div className="mb-2.5 flex items-center gap-2">
                <h2 className="text-sm font-semibold">SQL Policy Review</h2>
                {detailWarnings.length > 0 ? (
                  <Badge variant="warn">{detailWarnings.length} warning</Badge>
                ) : (
                  <Badge variant="neutral">{selectedTicket.reviewFindings.length} advisory</Badge>
                )}
              </div>
              <ul className="grid gap-2 text-xs">
                {selectedTicket.reviewFindings.map((f, idx) => (
                  <li
                    key={`${f.ruleId}-${idx}`}
                    className={`rounded-md border px-3 py-2 ${
                      f.level === "warning"
                        ? "border-[#d9c99e] bg-[#fdf9ec] text-[#6e5314]"
                        : "border-border bg-[#fbfbf9] text-foreground"
                    }`}
                  >
                    <span className="font-semibold">{f.title}</span> — {f.detail}
                  </li>
                ))}
              </ul>
            </section>
          )}

          {/* Change SQL */}
          <section className="rounded-lg border border-border bg-card p-5">
            <div className="mb-2.5 flex items-center justify-between gap-2">
              <h2 className="text-sm font-semibold">Change SQL</h2>
              <span className="font-mono text-xs text-muted-foreground">
                {detailStmtCount} {detailStmtCount === 1 ? "statement" : "statements"}
              </span>
            </div>
            <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-xs leading-relaxed">
              {selectedTicket.sqlText}
            </pre>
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

        {/* Step 2 Modal: Confirm & Choose How to Execute Ticket */}
        <Dialog open={executeOpen} onOpenChange={setExecuteOpen}>
          <DialogContent size="lg">
            <div>
              <DialogTitle>
                Execute ticket <span className="font-mono">#{selectedTicket.number}</span>
              </DialogTitle>
              <DialogDescription className="mt-1">
                Confirm the target database, execution role, and choose when and how PostgreSQL should run this change.
              </DialogDescription>
            </div>

            <form onSubmit={(e) => void handleConfirmExecute(e, selectedTicket)} className="grid gap-4">
              {/* Target, Schema & Role Summary Box */}
              <div className="grid gap-2 rounded-md border border-border bg-[#fbfbf9] p-3.5 text-xs sm:grid-cols-3">
                <div>
                  <span className="text-muted-foreground">Target &amp; default schema</span>
                  <p className="mt-0.5 font-mono font-bold text-foreground">
                    {server.name} / {selectedTicket.databaseName}
                    {cfg?.defaultSchema ? `.${cfg.defaultSchema}` : ""}
                  </p>
                </div>
                <div>
                  <span className="text-muted-foreground">Execution role</span>
                  <p className="mt-0.5 font-mono font-bold text-foreground">
                    {selectedTicket.executionRole}
                    <span className="ml-1 font-normal text-muted-foreground">
                      {selectedTicket.executionRole !== server.adminUsername ? "(SET ROLE)" : "(Admin)"}
                    </span>
                  </p>
                </div>
                <div>
                  <span className="text-muted-foreground">Statements</span>
                  <p className="mt-0.5 font-mono font-bold text-foreground">
                    {detailStmtCount} {selectedTicket.kind} {detailStmtCount === 1 ? "statement" : "statements"}
                  </p>
                </div>
              </div>

              {/* 1. When to execute: Execute now vs Schedule */}
              <div className="grid gap-2">
                <span className="text-xs font-semibold text-muted-foreground">1. When to run</span>
                <div className="grid gap-2.5 sm:grid-cols-2">
                  <button
                    type="button"
                    onClick={() => setExecTiming("immediate")}
                    className={`rounded-lg border p-3 text-left transition-colors ${
                      execTiming === "immediate"
                        ? "border-primary bg-accent/65"
                        : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                    }`}
                  >
                    <div className="flex items-center justify-between">
                      <span className="text-xs font-bold">Execute now</span>
                      <Badge variant={execTiming === "immediate" ? "default" : "mono"}>Immediate</Badge>
                    </div>
                    <p className="mt-1 text-[11px] text-muted-foreground">
                      Enqueue and start execution immediately in the background worker.
                    </p>
                  </button>

                  <button
                    type="button"
                    onClick={() => setExecTiming("scheduled")}
                    className={`rounded-lg border p-3 text-left transition-colors ${
                      execTiming === "scheduled"
                        ? "border-primary bg-accent/65"
                        : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                    }`}
                  >
                    <div className="flex items-center justify-between">
                      <span className="text-xs font-bold">Schedule maintenance window</span>
                      <Badge variant={execTiming === "scheduled" ? "default" : "mono"}>Scheduled</Badge>
                    </div>
                    <p className="mt-1 text-[11px] text-muted-foreground">
                      Lock the ticket now and run automatically at the specified time.
                    </p>
                  </button>
                </div>

                {execTiming === "scheduled" && (
                  <div className="field mt-1">
                    <Label htmlFor="exec-schedule-time">Scheduled execution time (local)</Label>
                    <Input
                      id="exec-schedule-time"
                      type="datetime-local"
                      value={execScheduledAt}
                      onChange={(e) => setExecScheduledAt(e.target.value)}
                      className="font-mono text-xs"
                      required
                    />
                  </div>
                )}
              </div>

              {/* 2. Transaction Mode */}
              <div className="field">
                <Label htmlFor="exec-tx-mode">2. Transaction mode</Label>
                <Select
                  value={execTxMode}
                  onValueChange={(v) => {
                    if (v) setExecTxMode(v as TicketTransactionMode);
                  }}
                >
                  <SelectTrigger id="exec-tx-mode">
                    <SelectValue>
                      {(v: TicketTransactionMode | null) =>
                        v === "autocommit"
                          ? "Autocommit per statement (required for CONCURRENTLY)"
                          : "Single atomic transaction (BEGIN … COMMIT)"
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="single_tx">Single atomic transaction (all succeed or full rollback)</SelectItem>
                    <SelectItem value="autocommit">Autocommit per statement (for CREATE INDEX CONCURRENTLY)</SelectItem>
                  </SelectContent>
                </Select>
              </div>

              {/* Optional Advanced Timeouts Toggle */}
              <div>
                <button
                  type="button"
                  onClick={() => setShowAdvancedTimeouts((prev) => !prev)}
                  className="text-xs font-semibold text-primary hover:underline"
                >
                  {showAdvancedTimeouts ? "▾ Hide timeout settings" : "▸ Timeout settings"} (statement{" "}
                  {execStmtTimeoutSec}s, lock {execLockTimeoutSec}s)
                </button>

                {showAdvancedTimeouts && (
                  <div className="mt-2.5 grid grid-cols-2 gap-3">
                    <div className="field">
                      <Label htmlFor="exec-stmt-timeout">Statement timeout (s)</Label>
                      <Input
                        id="exec-stmt-timeout"
                        type="number"
                        min={5}
                        max={3600}
                        value={execStmtTimeoutSec}
                        onChange={(e) => setExecStmtTimeoutSec(e.target.value)}
                        className="font-mono"
                      />
                    </div>
                    <div className="field">
                      <Label htmlFor="exec-lock-timeout">Lock wait timeout (s)</Label>
                      <Input
                        id="exec-lock-timeout"
                        type="number"
                        min={1}
                        max={300}
                        value={execLockTimeoutSec}
                        onChange={(e) => setExecLockTimeoutSec(e.target.value)}
                        className="font-mono"
                      />
                    </div>
                  </div>
                )}
              </div>

              {/* Blocking error if user switched CONCURRENTLY ticket back to single_tx */}
              {execModalErrors.length > 0 && (
                <div className="rounded-md border border-[#e3b2b9] bg-[#fcf0f1] p-3 text-xs text-[#812231]">
                  <p className="font-semibold">{execModalErrors[0]!.title}</p>
                  <p className="mt-0.5">{execModalErrors[0]!.detail}</p>
                </div>
              )}

              {/* Explicit Warning Confirmation Gate */}
              {execModalWarnings.length > 0 && execModalErrors.length === 0 && (
                <div className="rounded-md border border-[#d9c99e] bg-[#fdf9ec] p-3.5 text-xs text-[#6e5314]">
                  <p className="font-semibold">
                    {execModalWarnings.length} SQL Review {execModalWarnings.length === 1 ? "warning" : "warnings"}{" "}
                    require confirmation:
                  </p>
                  <ul className="mt-1.5 list-disc space-y-1 pl-4">
                    {execModalWarnings.map((w, i) => (
                      <li key={i}>{w.title}</li>
                    ))}
                  </ul>
                  <Label htmlFor="exec-confirm-warnings" className="mt-3 cursor-pointer font-semibold text-[#6e5314]">
                    <Checkbox
                      id="exec-confirm-warnings"
                      checked={execRiskConfirmed}
                      onCheckedChange={(c) => setExecRiskConfirmed(Boolean(c))}
                    />
                    I have reviewed the warning(s) and confirm execution on {server.name} /{" "}
                    {selectedTicket.databaseName}
                  </Label>
                </div>
              )}

              {execError && (
                <p
                  className="rounded-r border-l-[3px] border-destructive bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]"
                  role="alert"
                >
                  {execError}
                </p>
              )}

              <div className="flex justify-end gap-2 pt-2">
                <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
                <Button type="submit" disabled={actionBusy || execModalErrors.length > 0}>
                  {actionBusy
                    ? "Starting…"
                    : execTiming === "scheduled"
                      ? "Confirm & schedule"
                      : "Confirm & execute now"}
                </Button>
              </div>
            </form>
          </DialogContent>
        </Dialog>
      </section>
    );
  }

  // ============================================================================
  // VIEW C: Ticket List (with Keyset Cursor Pagination)
  // ============================================================================
  const ticketPage = ticketsListQuery.data;
  const tickets = ticketPage?.tickets ?? [];
  const totalCount = ticketPage?.totalCount ?? 0;
  const hasMore = Boolean(ticketPage?.hasMore && ticketPage.nextCursor);
  const rangeStart = tickets.length === 0 ? 0 : (currentPageNumber - 1) * pageSize + 1;
  const rangeEnd = tickets.length === 0 ? 0 : rangeStart + tickets.length - 1;

  return (
    <section className="w-full min-w-0" aria-labelledby="tickets-heading">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 id="tickets-heading" className="text-3xl font-bold tracking-tight">
            Change tickets
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            Audited DDL migrations &amp; DML data changes with SQL policy review and two-step execution control on{" "}
            <strong>{server.name}</strong>.
          </p>
        </div>
        <Button render={<Link to={`${base}/tickets/new`} />} className="min-h-10 px-4">
          Create ticket
        </Button>
      </div>

      {/* Filters: Database / Status / Workflow / Number or Title Search */}
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3 text-xs">
        <div className="flex flex-wrap items-center gap-3">
          <Select
            value={dbFilter}
            onValueChange={(v) => {
              if (v) {
                setDbFilter(v);
                resetToFirstPage();
              }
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
              if (v) {
                setStatusFilter(v);
                resetToFirstPage();
              }
            }}
          >
            <SelectTrigger className="h-8 w-44 bg-card" aria-label="Filter by status">
              <SelectValue>
                {(v: string | null) =>
                  !v || v === "all" ? "All statuses" : v === "draft" ? "Status: Ready to execute" : `Status: ${v}`
                }
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">All statuses</SelectItem>
              <SelectItem value="draft">Ready to execute</SelectItem>
              <SelectItem value="succeeded">Succeeded</SelectItem>
              <SelectItem value="running">Running</SelectItem>
              <SelectItem value="queued">Queued / Scheduled</SelectItem>
              <SelectItem value="failed">Failed</SelectItem>
              <SelectItem value="needs_reconciliation">Needs check</SelectItem>
              <SelectItem value="cancelled">Cancelled</SelectItem>
            </SelectContent>
          </Select>

          <Select
            value={kindFilter}
            onValueChange={(v) => {
              if (v) {
                setKindFilter(v);
                resetToFirstPage();
              }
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

          <Select
            value={sourceFilter}
            onValueChange={(v) => {
              if (v) {
                setSourceFilter(v);
                resetToFirstPage();
              }
            }}
          >
            <SelectTrigger className="h-8 w-44 bg-card" aria-label="Filter by origin">
              <SelectValue>
                {(v: string | null) => {
                  if (!v || v === "all") return "All origins";
                  if (v === "manual") return "Origin: SQL Ticket";
                  if (v === "ui_role") return "Origin: Role & Grant";
                  if (v === "ui_catalog") return "Origin: Catalog UI";
                  return v;
                }}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">All origins</SelectItem>
              <SelectItem value="manual">SQL Ticket (Manual)</SelectItem>
              <SelectItem value="ui_role">Role &amp; Grant UI</SelectItem>
              <SelectItem value="ui_catalog">Catalog UI</SelectItem>
            </SelectContent>
          </Select>

          <Input
            value={searchQuery}
            onChange={(e) => {
              setSearchQuery(e.target.value);
              resetToFirstPage();
            }}
            placeholder="Search #number, title, or reason…"
            aria-label="Search tickets"
            className="h-8 w-60 bg-card text-xs"
          />
        </div>

        <div className="flex items-center gap-2 text-muted-foreground">
          <span>Rows per page:</span>
          <Select
            value={String(pageSize)}
            onValueChange={(v) => {
              if (v) {
                setPageSize(Number(v));
                resetToFirstPage();
              }
            }}
          >
            <SelectTrigger className="h-8 w-20 bg-card font-mono" aria-label="Tickets per page">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="20">20</SelectItem>
              <SelectItem value="50">50</SelectItem>
            </SelectContent>
          </Select>
        </div>
      </div>

      <div className="overflow-hidden rounded-lg border border-border bg-card">
        {ticketsListQuery.isLoading ? (
          <p className="px-5 py-6 text-xs text-muted-foreground">Loading change tickets…</p>
        ) : tickets.length === 0 ? (
          <div className="px-5 py-8 text-center text-xs text-muted-foreground">
            <p className="font-semibold text-foreground">No matching change tickets</p>
            <p className="mt-1">
              Create a new DDL or DML ticket, or carry a write statement from the SQL Workbench to review and execute it
              here.
            </p>
          </div>
        ) : (
          <>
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
                        <TicketSourceBadge source={t.source} />
                        <span className="font-semibold text-sm">{t.title}</span>
                        {t.status !== "draft" && t.config?.transactionMode === "autocommit" && (
                          <Badge variant="neutral">Autocommit</Badge>
                        )}
                      </div>
                      <p className="mt-1 text-xs text-muted-foreground">
                        Database:{" "}
                        <span className="font-mono">
                          {t.databaseName}
                          {t.config?.defaultSchema ? `.${t.config.defaultSchema}` : ""}
                        </span>{" "}
                        · Role: <span className="font-mono">{t.executionRole}</span> · Reason: {t.reason} ·{" "}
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

            {/* Footer Pagination Bar */}
            <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border bg-[#fbfbf9] px-5 py-3 text-xs">
              <span className="text-muted-foreground">
                Showing <strong className="font-mono text-foreground">{rangeStart}</strong>–
                <strong className="font-mono text-foreground">{rangeEnd}</strong> of{" "}
                <strong className="font-mono text-foreground">{totalCount}</strong>{" "}
                {totalCount === 1 ? "ticket" : "tickets"} · Page{" "}
                <span className="font-mono text-foreground">{currentPageNumber}</span>
              </span>

              <div className="flex items-center gap-2">
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  disabled={cursorStack.length <= 1 || ticketsListQuery.isFetching}
                  onClick={() => setCursorStack((prev) => (prev.length > 1 ? prev.slice(0, -1) : prev))}
                >
                  ← Previous
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  disabled={!hasMore || ticketsListQuery.isFetching}
                  onClick={() => {
                    const next = ticketPage?.nextCursor;
                    if (next) {
                      setCursorStack((prev) => [...prev, next]);
                    }
                  }}
                >
                  Next →
                </Button>
              </div>
            </div>
          </>
        )}
      </div>
    </section>
  );
}

function TicketSourceBadge({ source }: { source?: string }) {
  switch (source) {
    case "ui_role":
      return <Badge variant="neutral">Role &amp; Grant</Badge>;
    case "ui_catalog":
      return <Badge variant="neutral">Catalog UI</Badge>;
    default:
      return null;
  }
}
