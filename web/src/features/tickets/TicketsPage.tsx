import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Link, useNavigate, useParams } from "react-router";
import { formatDateTime } from "@/i18n";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { Textarea } from "@/shared/ui/textarea";
import { listDatabaseSchemas, listServerDatabases } from "../catalog/api";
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
  reviewTicketSql,
  updateServerTicketDraft,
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

export function TicketsPage({ server, createMode = false }: { server: ManagedServer; createMode?: boolean }) {
  const { t, i18n } = useTranslation();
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
  const [debouncedSqlText, setDebouncedSqlText] = useState("");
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
        setDebouncedSqlText(ticketSeed.sqlText);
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

  const targetDb = userDbs.find((d) => d.id === targetDbId);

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
    const list: { name: string; label: string }[] = [
      { name: server.adminUsername, label: t("tickets.editor.serverAdminLabel") },
    ];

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
      if (isDbOwner) tags.push(t("tickets.editor.dbOwnerTag", { db: targetDb.name }));
      if (ownedSchemas?.length) tags.push(t("tickets.editor.ownsSchemaTag", { schemas: ownedSchemas.join(", ") }));
      list.push({
        name: r.name,
        label: tags.join(" · ") || (r.canLogin ? t("roles.loginRole") : t("roles.nologinRole")),
      });
    }

    if (executionRole && !seen.has(executionRole)) {
      list.push({ name: executionRole, label: t("tickets.editor.selectedRoleTag") });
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
    t,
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
        return { role: targetDb.owner, reason: t("tickets.editor.suggestedDbOwner", { db: targetDb.name }) };
      }
      return null;
    }
    const matchedSchema = schemas.find((s) => s.name.toLowerCase() === schemaName.toLowerCase());
    if (matchedSchema?.owner && matchedSchema.owner !== server.adminUsername) {
      return {
        role: matchedSchema.owner,
        reason: t("tickets.editor.suggestedSchemaOwner", { schema: matchedSchema.name }),
      };
    }
    return null;
  }, [executionRole, kind, schemasQuery.data, server.adminUsername, sqlText, targetDb, t]);

  useEffect(() => {
    if (!sqlText.trim()) {
      setDebouncedSqlText("");
      return;
    }
    const timer = window.setTimeout(() => setDebouncedSqlText(sqlText), 150);
    return () => window.clearTimeout(timer);
  }, [sqlText]);

  // During creation, auto-infer default txMode (`autocommit` if SQL contains CONCURRENTLY, else `single_tx`)
  const inferredDraftTxMode: TicketTransactionMode = /\bCONCURRENTLY\b/i.test(sqlText) ? "autocommit" : "single_tx";

  const draftReviewQuery = useQuery({
    queryKey: ["tickets", server.id, "review-draft", targetDb?.id ?? "", kind, inferredDraftTxMode, debouncedSqlText] as const,
    queryFn: ({ signal }) =>
      reviewTicketSql(
        server.id,
        {
          databaseId: targetDb?.id,
          kind,
          transactionMode: inferredDraftTxMode,
          sqlText: debouncedSqlText,
        },
        signal,
      ),
    enabled: Boolean((createMode || editingDraftId) && debouncedSqlText.trim()),
    placeholderData: (prev) => prev,
  });

  const findings = debouncedSqlText.trim() ? (draftReviewQuery.data?.findings ?? []) : [];
  const blockingErrors = findings.filter((f) => f.level === "error");
  const warnings = findings.filter((f) => f.level === "warning");
  const infos = findings.filter((f) => f.level === "info");
  const statementCount = debouncedSqlText.trim() ? (draftReviewQuery.data?.statements?.length ?? 0) : 0;

  const selectedTicket = ticketDetailQuery.data;

  // Refresh catalog & audit caches once a viewed ticket reaches succeeded
  useEffect(() => {
    if (selectedTicket?.status === "succeeded") {
      void queryClient.invalidateQueries({ queryKey: ["catalog", server.id] });
      void queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] });
      void queryClient.invalidateQueries({ queryKey: ["tickets", server.id, "recent"] });
    }
  }, [queryClient, selectedTicket?.status, server.id]);

  // Backend review for Detail View & Execute Modal (re-evaluates when switching between single_tx and autocommit)
  const activeDetailTxMode: TicketTransactionMode = executeOpen
    ? execTxMode
    : selectedTicket?.config.transactionMode || "single_tx";
  const detailReviewQuery = useQuery({
    queryKey: [
      "tickets",
      server.id,
      "review-detail",
      selectedTicket?.id,
      selectedTicket?.revision,
      activeDetailTxMode,
    ] as const,
    queryFn: ({ signal }) =>
      reviewTicketSql(
        server.id,
        {
          databaseId: selectedTicket!.databaseId,
          kind: selectedTicket!.kind,
          transactionMode: activeDetailTxMode,
          sqlText: selectedTicket!.sqlText,
        },
        signal,
      ),
    enabled: Boolean(selectedTicket && !createMode && selectedTicket.status === "draft"),
    staleTime: 30_000,
    placeholderData: (prev) => prev,
  });
  const execModalFindings = detailReviewQuery.data?.findings ?? selectedTicket?.reviewFindings ?? [];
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
    setDebouncedSqlText(draft.sqlText);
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

    if (!targetDb) {
      setFormError(t("tickets.editor.validation.dbRequired"));
      return;
    }
    if (!title.trim()) {
      setFormError(t("tickets.editor.validation.titleRequired"));
      return;
    }
    if (!reason.trim()) {
      setFormError(t("tickets.editor.validation.reasonRequired"));
      return;
    }
    if (!sqlText.trim()) {
      setFormError(t("tickets.editor.validation.sqlRequired"));
      return;
    }
    if (blockingErrors.length > 0) {
      setFormError(
        t("tickets.editor.validation.blockedByReview", {
          count: blockingErrors.length,
          title: blockingErrors[0]!.title,
        }),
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
      setExecError(t("tickets.executeModal.scheduleTimeRequired"));
      return;
    }
    if (execModalWarnings.length > 0 && !execRiskConfirmed) {
      setExecError(t("tickets.executeModal.ackWarningsRequired"));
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
                {t("tickets.editor.breadcrumbTickets")}
              </Link>
              <span>/</span>
              <span>{editingDraftId ? t("tickets.editor.breadcrumbEdit") : t("tickets.editor.breadcrumbCreate")}</span>
            </div>
            <h1 id="new-ticket-heading" className="text-3xl font-bold tracking-tight">
              {editingDraftId ? t("tickets.editor.editTitle") : t("tickets.editor.createTitle")}
            </h1>
            <p className="mt-1 text-sm text-muted-foreground">
              {t("tickets.editor.subtitle")}
            </p>
          </div>
        </div>

        <form onSubmit={(e) => void handleSaveTicket(e)} className="grid items-start gap-6 lg:grid-cols-[1.5fr_1fr]">
          {/* LEFT MAIN PANE: Change Type, Title & Reason, Change SQL, Live SQL Review */}
          <div className="grid gap-5 rounded-lg border border-border border-t-[3px] border-t-primary bg-card p-6">
            {/* 1. Change Type Cards */}
            <div className="grid gap-2">
              <span className="text-sm font-semibold">{t("tickets.editor.changeWorkflow")}</span>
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
                    <span className="text-sm font-bold">{t("tickets.editor.dmlTitle")}</span>
                    <Badge variant={kind === "DML" ? "default" : "mono"}>INSERT / UPDATE / DELETE</Badge>
                  </div>
                  <p className="mt-1 text-xs text-muted-foreground">
                    {t("tickets.editor.dmlDesc")}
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
                    <span className="text-sm font-bold">{t("tickets.editor.ddlTitle")}</span>
                    <Badge variant={kind === "DDL" ? "default" : "mono"}>CREATE / ALTER / INDEX</Badge>
                  </div>
                  <p className="mt-1 text-xs text-muted-foreground">
                    {t("tickets.editor.ddlDesc")}
                  </p>
                </button>
              </div>
            </div>

            {/* 2. Title & Reason */}
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="field">
                <Label htmlFor="tkt-title">{t("tickets.editor.titleLabel")}</Label>
                <Input
                  id="tkt-title"
                  value={title}
                  onChange={(e) => setTitle(e.target.value)}
                  placeholder={
                    kind === "DDL"
                      ? t("tickets.editor.titlePlaceholderDdl")
                      : t("tickets.editor.titlePlaceholderDml")
                  }
                  required
                />
              </div>
              <div className="field">
                <Label htmlFor="tkt-reason">{t("tickets.editor.reasonLabel")}</Label>
                <Input
                  id="tkt-reason"
                  value={reason}
                  onChange={(e) => setReason(e.target.value)}
                  placeholder={t("tickets.editor.reasonPlaceholder")}
                  required
                />
              </div>
            </div>

            {/* 3. Single Clean Change SQL Editor */}
            <div className="field">
              <div className="flex items-center justify-between gap-2">
                <Label htmlFor="tkt-sql">{t("tickets.editor.changeSqlLabel")}</Label>
                <span className="font-mono text-xs text-muted-foreground">
                  {t("tickets.statementCount", { count: statementCount })}
                </span>
              </div>
              <Textarea
                id="tkt-sql"
                rows={9}
                value={sqlText}
                onChange={(e) => setSqlText(e.target.value)}
                className="font-mono text-xs leading-relaxed"
                aria-label={t("tickets.editor.changeSqlAria")}
                placeholder={
                  defaultSchema && defaultSchema !== DB_DEFAULT_SCHEMA_VALUE
                    ? t("tickets.editor.sqlPlaceholderWithSchema", { schema: defaultSchema })
                    : t("tickets.editor.sqlPlaceholderDefault")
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
                    {t("tickets.editor.reviewTitle")}
                  </h2>
                  {blockingErrors.length > 0 ? (
                    <Badge variant="error">{t("tickets.editor.blockingErrorCount", { count: blockingErrors.length })}</Badge>
                  ) : warnings.length > 0 ? (
                    <Badge variant="warn">{t("tickets.editor.warningCount", { count: warnings.length })}</Badge>
                  ) : (
                    <Badge variant="ok">{t("tickets.editor.allChecksPassed")}</Badge>
                  )}
                  {infos.length > 0 && (
                    <Badge variant="neutral">{t("tickets.editor.advisoryCount", { count: infos.length })}</Badge>
                  )}
                </div>
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  disabled={!sqlText.trim() || draftReviewQuery.isFetching}
                  onClick={() => {
                    setDebouncedSqlText(sqlText);
                    void draftReviewQuery.refetch();
                  }}
                >
                  {draftReviewQuery.isFetching ? t("tickets.editor.reviewing") : t("tickets.editor.runReview")}
                </Button>
              </div>

              {findings.length === 0 ? (
                <p className="mt-2 text-xs text-muted-foreground">
                  {t("tickets.editor.noFindings")}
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
                  {savingDraft
                    ? t("common.saving")
                    : editingDraftId
                      ? t("tickets.editor.saveChanges")
                      : t("tickets.editor.createTicket")}
                </Button>
                <span className="text-xs text-muted-foreground">
                  {t("tickets.editor.nextStepHint")}
                </span>
              </div>
              {editingDraftId ? (
                <Button type="button" variant="ghost" className="min-h-10" onClick={() => setEditingDraftId(null)}>
                  {t("common.cancel")}
                </Button>
              ) : (
                <Button render={<Link to={`${base}/tickets`} />} variant="ghost" className="min-h-10">
                  {t("common.cancel")}
                </Button>
              )}
            </div>
          </div>

          {/* RIGHT SIDEBAR: Strictly Target Database & Execution Identity */}
          <aside className="grid gap-4 rounded-lg border border-border bg-card p-5 lg:sticky lg:top-[116px]">
            <div className="border-b border-border pb-3">
              <h2 className="font-semibold">{t("tickets.editor.targetIdentityTitle")}</h2>
              <p className="mt-0.5 text-xs text-muted-foreground">
                {t("tickets.editor.targetIdentitySubtitle")}
              </p>
            </div>

            {/* 1. Target Database */}
            <div className="field">
              <Label htmlFor="cfg-db">{t("tickets.editor.targetDbLabel")}</Label>
              <Select
                value={targetDb?.id ?? ""}
                onValueChange={(v) => {
                  if (v) setTargetDbId(v);
                }}
              >
                <SelectTrigger id="cfg-db">
                  <SelectValue>
                    {() => (targetDb ? `${server.name} / ${targetDb.name}` : t("tickets.editor.loadingDbs"))}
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
              <Label htmlFor="cfg-schema">{t("tickets.editor.defaultSchemaLabel")}</Label>
              <Select
                value={defaultSchema}
                onValueChange={(v) => {
                  if (v) handleSelectDefaultSchema(v);
                }}
              >
                <SelectTrigger id="cfg-schema">
                  <SelectValue>
                    {(v: string | null) =>
                      !v || v === DB_DEFAULT_SCHEMA_VALUE ? t("tickets.editor.dbDefaultValue") : v
                    }
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {userSchemas.map((s) => (
                    <SelectItem key={s.name} value={s.name}>
                      <span className="font-mono font-semibold">{s.name}</span>
                      <span className="ml-2 text-xs text-muted-foreground">
                        {t("tickets.editor.schemaOwner", { owner: s.owner })}
                      </span>
                    </SelectItem>
                  ))}
                  <SelectItem value={DB_DEFAULT_SCHEMA_VALUE}>
                    <span className="text-muted-foreground">{t("tickets.editor.dbDefaultOption")}</span>
                  </SelectItem>
                </SelectContent>
              </Select>
              <small>
                {defaultSchema !== DB_DEFAULT_SCHEMA_VALUE ? (
                  <>
                    {t("tickets.editor.schemaHintSetPrefix")}
                    <code className="font-mono">search_path = &quot;{defaultSchema}&quot;, pg_catalog</code>
                    {t("tickets.editor.schemaHintSetMid")}
                    <code className="font-mono">{defaultSchema}</code>.
                  </>
                ) : (
                  t("tickets.editor.schemaHintDefault")
                )}
              </small>
            </div>

            {/* 3. Execution Role (PostgreSQL identity / SET ROLE) */}
            <div className="field">
              <Label htmlFor="cfg-exec-role">{t("tickets.editor.execRoleLabel")}</Label>
              <Select
                value={executionRole}
                onValueChange={(v) => {
                  if (v) setExecutionRole(v);
                }}
              >
                <SelectTrigger id="cfg-exec-role">
                  <SelectValue>
                    {(v: string | null) =>
                      !v || v === server.adminUsername
                        ? t("tickets.editor.serverAdminRoleValue", { name: server.adminUsername })
                        : v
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
                    {t("tickets.editor.execRoleAdminHint")}
                    <code className="font-mono">{server.adminUsername}</code>.
                  </>
                ) : (
                  <>
                    {t("tickets.editor.execRoleSetHint1")}
                    <code className="font-mono">SET ROLE &quot;{executionRole}&quot;</code>
                    {t("tickets.editor.execRoleSetHint2")}
                    <code className="font-mono">{executionRole}</code>.
                  </>
                )}
              </small>

              {suggestedOwnerRole && (
                <div className="mt-1.5 flex flex-wrap items-center justify-between gap-2 rounded-md border border-[#d9c99e] bg-[#fdf9ec] px-2.5 py-2 text-[11px] text-[#6e5314]">
                  <span>
                    {t("tickets.editor.tipPrefix")}
                    <code className="font-mono font-semibold">{suggestedOwnerRole.role}</code>
                    {t("tickets.editor.tipIs")}
                    {suggestedOwnerRole.reason}.
                  </span>
                  <button
                    type="button"
                    onClick={() => setExecutionRole(suggestedOwnerRole.role)}
                    className="font-semibold underline hover:opacity-80"
                  >
                    {t("tickets.editor.useRole", { role: suggestedOwnerRole.role })}
                  </button>
                </div>
              )}
            </div>

            <div className="rounded-md border border-border bg-[#fbfbf9] p-3 text-xs text-muted-foreground leading-relaxed">
              <strong className="text-foreground">{t("tickets.editor.twoStepTitle")}</strong>
              {t("tickets.editor.twoStep1")}
              <strong>{t("tickets.editor.twoStepNot")}</strong>
              {t("tickets.editor.twoStep2")}
              <em>{t("tickets.editor.twoStepNow")}</em>
              {t("tickets.editor.twoStepOr")}
              <em>{t("tickets.editor.twoStepSchedule")}</em>
              {t("tickets.editor.twoStep3")}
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
          {t("tickets.detail.loading")}
        </section>
      );
    }

    if (ticketDetailQuery.isError || !selectedTicket) {
      return (
        <section className="mx-auto w-full max-w-4xl rounded-lg border border-border bg-card p-6">
          <h1 className="text-lg font-bold">{t("tickets.detail.notFoundTitle")}</h1>
          <p className="mt-1 text-xs text-muted-foreground">{errorMessage(ticketDetailQuery.error)}</p>
          <div className="mt-4">
            <Button render={<Link to={`${base}/tickets`} />} variant="outline" size="sm">
              {t("tickets.detail.backToTickets")}
            </Button>
          </div>
        </section>
      );
    }

    const cfg = selectedTicket.config;
    const isDraft = selectedTicket.status === "draft";
    const detailStmtCount =
      detailReviewQuery.data?.statements?.length ??
      selectedTicket.statements?.length ??
      (selectedTicket.sqlText.trim() ? 1 : 0);
    const detailWarnings = (selectedTicket.reviewFindings ?? []).filter((f) => f.level === "warning");

    return (
      <section className="mx-auto w-full max-w-6xl" aria-labelledby="ticket-detail-heading">
        <div className="mb-5 flex flex-wrap items-start justify-between gap-4">
          <div>
            <div className="mb-2 flex items-center gap-2 text-sm text-muted-foreground">
              <Link to={`${base}/tickets`} className="text-link">
                {t("tickets.editor.breadcrumbTickets")}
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
                  {t("tickets.detail.editTicket")}
                </Button>
                <Button type="button" size="sm" onClick={() => openExecuteDialog(selectedTicket)}>
                  {t("tickets.detail.executeTicket")}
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
                    {t("tickets.detail.runNowInstead")}
                  </Button>
                )}
                <Button
                  type="button"
                  variant="destructive"
                  size="sm"
                  disabled={actionBusy}
                  onClick={() => void handleCancelTicketJob(selectedTicket)}
                >
                  {t("tickets.detail.cancelQueuedRun")}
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
                {actionBusy ? t("common.cancelling") : t("tickets.detail.cancelRunningJob")}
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
                    title: t("tickets.detail.copyTitle", { title: selectedTicket.title }),
                    reason: selectedTicket.reason,
                    sqlText: selectedTicket.sqlText,
                  });
                  navigate(`${base}/tickets/new`);
                }}
              >
                {t("tickets.detail.cloneTicket")}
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
                {t("tickets.detail.readyBannerTitle", { number: selectedTicket.number })}
              </p>
              <p className="mt-0.5 text-xs text-muted-foreground">
                {t("tickets.detail.readyBanner1")}
                <code className="font-mono font-semibold">{selectedTicket.databaseName}</code>
                {t("tickets.detail.readyBanner2")}
                <code className="font-mono font-semibold">{selectedTicket.executionRole}</code>
                {t("tickets.detail.readyBanner3", {
                  statements: t("tickets.statementCount", { count: detailStmtCount }),
                })}
                <strong>{t("tickets.detail.executeTicket")}</strong>
                {t("tickets.detail.readyBanner4")}
              </p>
            </div>
            <Button type="button" onClick={() => openExecuteDialog(selectedTicket)}>
              {t("tickets.detail.executeTicket")}
            </Button>
          </div>
        )}

        <div className="grid gap-5">
          {/* Manual Reconciliation Box when outcome is uncertain */}
          {selectedTicket.status === "needs_reconciliation" && (
            <section className="rounded-lg border border-[#d9c99e] bg-[#fdf9ec] p-5 text-xs text-[#6e5314]">
              <h2 className="text-sm font-bold">{t("tickets.detail.reconcile.title")}</h2>
              <p className="mt-1 leading-relaxed">
                {t("tickets.detail.reconcile.desc1")}
                <code className="font-mono">COMMIT</code>
                {t("tickets.detail.reconcile.desc2")}
                <strong>{t("tickets.detail.reconcile.descStrong")}</strong>
                {t("tickets.detail.reconcile.desc3")}
                <code className="font-mono">{selectedTicket.databaseName}</code>
                {t("tickets.detail.reconcile.desc4")}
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
                  <SelectTrigger className="bg-card text-foreground" aria-label={t("tickets.detail.reconcile.outcomeAria")}>
                    <SelectValue>
                      {(v: string | null) =>
                        v === "failed"
                          ? t("tickets.detail.reconcile.confirmedNotCommitted")
                          : t("tickets.detail.reconcile.confirmedCommitted")
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="succeeded">{t("tickets.detail.reconcile.optionCommitted")}</SelectItem>
                    <SelectItem value="failed">{t("tickets.detail.reconcile.optionRolledBack")}</SelectItem>
                  </SelectContent>
                </Select>

                <Input
                  value={reconcileNote}
                  onChange={(e) => setReconcileNote(e.target.value)}
                  placeholder={t("tickets.detail.reconcile.notePlaceholder")}
                  className="bg-card text-foreground"
                  aria-label={t("tickets.detail.reconcile.noteAria")}
                  required
                />

                <Button type="submit" disabled={actionBusy || !reconcileNote.trim()}>
                  {actionBusy ? t("common.saving") : t("tickets.detail.reconcile.recordVerification")}
                </Button>
              </form>
            </section>
          )}

          {/* Target Snapshot & Execution Metadata */}
          <section className="rounded-lg border border-border bg-card p-5">
            <h2 className="mb-3 text-sm font-semibold">
              {isDraft ? t("tickets.detail.snapshotTitleDraft") : t("tickets.detail.snapshotTitleImmutable")}
            </h2>
            <dl className="grid gap-3.5 text-xs sm:grid-cols-4">
              <div>
                <dt className="text-muted-foreground">{t("tickets.detail.targetAndSchema")}</dt>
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
                <dt className="text-muted-foreground">{t("tickets.detail.executionRole")}</dt>
                <dd className="mt-0.5 font-mono">
                  <span className="font-semibold">{selectedTicket.executionRole}</span>{" "}
                  {selectedTicket.executionRole !== server.adminUsername
                    ? t("tickets.detail.roleSetTag")
                    : t("tickets.detail.roleAdminTag")}{" "}
                  · {t("tickets.detail.byActor", { actor: selectedTicket.createdBy })}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">{t("tickets.detail.transactionMode")}</dt>
                <dd className="mt-0.5 font-mono">
                  {isDraft
                    ? t("tickets.detail.selectedOnExecute")
                    : t("tickets.detail.txModeSummary", {
                        mode: cfg?.transactionMode === "autocommit" ? "autocommit" : "single_tx",
                        stmt: cfg?.statementTimeoutSec ?? 300,
                        lock: cfg?.lockTimeoutSec ?? 5,
                      })}
                </dd>
              </div>
              <div>
                <dt className="text-muted-foreground">{t("tickets.detail.executionStatus")}</dt>
                <dd className="mt-0.5 font-mono">
                  {selectedTicket.durationMs !== undefined
                    ? `${selectedTicket.durationMs} ms`
                    : selectedTicket.status === "queued" && cfg?.scheduledAt
                      ? t("tickets.detail.scheduledAt", { at: cfg.scheduledAt })
                      : isDraft
                        ? t("tickets.detail.notExecutedYet")
                        : selectedTicket.status}
                  {selectedTicket.jobId ? ` · ${selectedTicket.jobId}` : ""}
                </dd>
              </div>
              {selectedTicket.reconciliationNote && (
                <div className="sm:col-span-4 rounded-md border border-border bg-[#fbfbf9] px-3 py-2">
                  <span className="font-semibold">
                    {t("tickets.detail.manualReconciliation", { actor: selectedTicket.reconciledBy ?? "" })}{" "}
                  </span>
                  <span>{selectedTicket.reconciliationNote}</span>
                </div>
              )}
              <div className="sm:col-span-4 border-t border-border pt-3">
                <dt className="text-muted-foreground">{t("tickets.detail.reason")}</dt>
                <dd className="mt-1 text-sm text-foreground">{selectedTicket.reason}</dd>
              </div>
            </dl>
          </section>

          {selectedTicket.status === "failed" && selectedTicket.errorMessage && (
            <div className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] p-4 text-xs text-[#812231]">
              <p className="font-semibold">
                {t("tickets.detail.executionFailed")}
                {selectedTicket.failedStage ? t("tickets.detail.failedStage", { stage: selectedTicket.failedStage }) : ""}
                {selectedTicket.errorCode ? ` · ${selectedTicket.errorCode}` : ""}
              </p>
              <p className="mt-1 font-mono">{selectedTicket.errorMessage}</p>
            </div>
          )}

          {selectedTicket.status === "cancelled" && selectedTicket.errorMessage && (
            <div className="rounded-md border border-border bg-[#fbfbf9] p-4 text-xs text-muted-foreground">
              <p className="font-semibold text-foreground">{t("tickets.detail.executionCancelled")}</p>
              <p className="mt-1 font-mono">{selectedTicket.errorMessage}</p>
            </div>
          )}

          {/* SQL Review Findings on Detail Page (if warnings/advisories exist) */}
          {selectedTicket.reviewFindings && selectedTicket.reviewFindings.length > 0 && (
            <section className="rounded-lg border border-border bg-card p-5">
              <div className="mb-2.5 flex items-center gap-2">
                <h2 className="text-sm font-semibold">{t("tickets.detail.policyReviewTitle")}</h2>
                {detailWarnings.length > 0 ? (
                  <Badge variant="warn">{t("tickets.editor.warningCount", { count: detailWarnings.length })}</Badge>
                ) : (
                  <Badge variant="neutral">
                    {t("tickets.editor.advisoryCount", { count: selectedTicket.reviewFindings.length })}
                  </Badge>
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
              <h2 className="text-sm font-semibold">{t("tickets.detail.changeSqlTitle")}</h2>
              <span className="font-mono text-xs text-muted-foreground">
                {t("tickets.statementCount", { count: detailStmtCount })}
              </span>
            </div>
            <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-xs leading-relaxed">
              {selectedTicket.sqlText}
            </pre>
          </section>

          {/* Per-statement Execution & Affected Rows */}
          {selectedTicket.statements && selectedTicket.statements.length > 0 && (
            <section className="rounded-lg border border-border bg-card p-5">
              <h2 className="mb-2.5 text-sm font-semibold">{t("tickets.detail.statementLogTitle")}</h2>
              <ul className="divide-y divide-border rounded-md border border-border text-xs">
                {selectedTicket.statements.map((st) => (
                  <li key={st.index} className="px-3.5 py-2.5">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono">
                        {t("tickets.detail.statementIndex", { index: st.index })} · <strong>{st.tag}</strong>
                      </span>
                      <div className="flex items-center gap-2">
                        {st.affectedRows !== undefined && (
                          <span className="font-mono text-muted-foreground">
                            {t("tickets.detail.affectedRows", { count: st.affectedRows })}
                          </span>
                        )}
                        {selectedTicket.status === "needs_reconciliation" ? (
                          <Badge variant="warn">{t("tickets.detail.outcomeUncertain")}</Badge>
                        ) : st.uncommitted ? (
                          <Badge variant="warn">{t("tickets.detail.uncommitted")}</Badge>
                        ) : st.tag.startsWith("FAILED") ? (
                          <Badge variant="error">{t("tickets.detail.aborted")}</Badge>
                        ) : (
                          <Badge variant="ok">{t("tickets.detail.committed")}</Badge>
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
              <h2 className="mb-2.5 text-sm font-semibold">{t("tickets.detail.timelineTitle")}</h2>
              <ul className="divide-y divide-border rounded-md border border-border text-xs">
                {selectedTicket.timeline.map((evt) => (
                  <li key={evt.id} className="flex flex-wrap items-center justify-between gap-2 px-3.5 py-2.5">
                    <div className="min-w-0">
                      <span className="font-mono font-semibold">{evt.action}</span>
                      <span className="ml-2 text-muted-foreground">
                        {t("tickets.detail.byActor", { actor: evt.actor })}
                      </span>
                      <p className="mt-0.5 text-muted-foreground">{evt.detail}</p>
                    </div>
                    <span className="font-mono text-[11px] text-muted-foreground">
                      {formatDateTime(evt.createdAt, i18n.language)}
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
                {t("tickets.executeModal.titlePrefix")}
                <span className="font-mono">#{selectedTicket.number}</span>
              </DialogTitle>
              <DialogDescription className="mt-1">
                {t("tickets.executeModal.description")}
              </DialogDescription>
            </div>

            <form onSubmit={(e) => void handleConfirmExecute(e, selectedTicket)} className="grid gap-4">
              {/* Target, Schema & Role Summary Box */}
              <div className="grid gap-2 rounded-md border border-border bg-[#fbfbf9] p-3.5 text-xs sm:grid-cols-3">
                <div>
                  <span className="text-muted-foreground">{t("tickets.executeModal.targetAndDefaultSchema")}</span>
                  <p className="mt-0.5 font-mono font-bold text-foreground">
                    {server.name} / {selectedTicket.databaseName}
                    {cfg?.defaultSchema ? `.${cfg.defaultSchema}` : ""}
                  </p>
                </div>
                <div>
                  <span className="text-muted-foreground">{t("tickets.executeModal.executionRole")}</span>
                  <p className="mt-0.5 font-mono font-bold text-foreground">
                    {selectedTicket.executionRole}
                    <span className="ml-1 font-normal text-muted-foreground">
                      {selectedTicket.executionRole !== server.adminUsername
                        ? t("tickets.detail.roleSetTag")
                        : t("tickets.detail.roleAdminTag")}
                    </span>
                  </p>
                </div>
                <div>
                  <span className="text-muted-foreground">{t("tickets.executeModal.statementsLabel")}</span>
                  <p className="mt-0.5 font-mono font-bold text-foreground">
                    {t("tickets.executeModal.statementsSummary", { count: detailStmtCount, kind: selectedTicket.kind })}
                  </p>
                </div>
              </div>

              {/* 1. When to execute: Execute now vs Schedule */}
              <div className="grid gap-2">
                <span className="text-xs font-semibold text-muted-foreground">{t("tickets.executeModal.step1When")}</span>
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
                      <span className="text-xs font-bold">{t("tickets.executeModal.executeNow")}</span>
                      <Badge variant={execTiming === "immediate" ? "default" : "mono"}>
                        {t("tickets.executeModal.immediateBadge")}
                      </Badge>
                    </div>
                    <p className="mt-1 text-[11px] text-muted-foreground">
                      {t("tickets.executeModal.executeNowDesc")}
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
                      <span className="text-xs font-bold">{t("tickets.executeModal.scheduleWindow")}</span>
                      <Badge variant={execTiming === "scheduled" ? "default" : "mono"}>
                        {t("tickets.executeModal.scheduledBadge")}
                      </Badge>
                    </div>
                    <p className="mt-1 text-[11px] text-muted-foreground">
                      {t("tickets.executeModal.scheduleWindowDesc")}
                    </p>
                  </button>
                </div>

                {execTiming === "scheduled" && (
                  <div className="field mt-1">
                    <Label htmlFor="exec-schedule-time">{t("tickets.executeModal.scheduledTimeLabel")}</Label>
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
                <Label htmlFor="exec-tx-mode">{t("tickets.executeModal.step2TxMode")}</Label>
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
                          ? t("tickets.executeModal.txAutocommitValue")
                          : t("tickets.executeModal.txSingleValue")
                      }
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="single_tx">{t("tickets.executeModal.txSingleOption")}</SelectItem>
                    <SelectItem value="autocommit">{t("tickets.executeModal.txAutocommitOption")}</SelectItem>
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
                  {showAdvancedTimeouts
                    ? t("tickets.executeModal.hideTimeouts")
                    : t("tickets.executeModal.showTimeouts")}{" "}
                  {t("tickets.executeModal.timeoutSummary", { stmt: execStmtTimeoutSec, lock: execLockTimeoutSec })}
                </button>

                {showAdvancedTimeouts && (
                  <div className="mt-2.5 grid grid-cols-2 gap-3">
                    <div className="field">
                      <Label htmlFor="exec-stmt-timeout">{t("tickets.executeModal.stmtTimeoutLabel")}</Label>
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
                      <Label htmlFor="exec-lock-timeout">{t("tickets.executeModal.lockTimeoutLabel")}</Label>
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
                    {t("tickets.executeModal.warningsRequireConfirm", { count: execModalWarnings.length })}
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
                    {t("tickets.executeModal.confirmWarningsLabel", {
                      server: server.name,
                      db: selectedTicket.databaseName,
                    })}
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
                <DialogClose render={<Button type="button" variant="ghost" />}>{t("common.cancel")}</DialogClose>
                <Button type="submit" disabled={actionBusy || execModalErrors.length > 0}>
                  {actionBusy
                    ? t("tickets.executeModal.starting")
                    : execTiming === "scheduled"
                      ? t("tickets.executeModal.confirmSchedule")
                      : t("tickets.executeModal.confirmExecute")}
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

  function statusLabel(status: string): string {
    switch (status) {
      case "draft":
        return t("common.status.draft");
      case "succeeded":
        return t("common.status.succeeded");
      case "running":
        return t("common.status.running");
      case "queued":
        return t("tickets.list.statusQueuedScheduled");
      case "failed":
        return t("common.status.failed");
      case "needs_reconciliation":
        return t("common.status.needsReconciliation");
      case "cancelled":
        return t("common.status.cancelled");
      default:
        return status;
    }
  }

  return (
    <section className="w-full min-w-0" aria-labelledby="tickets-heading">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 id="tickets-heading" className="text-3xl font-bold tracking-tight">
            {t("tickets.list.title")}
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            {t("tickets.list.subtitlePrefix")}
            <strong>{server.name}</strong>.
          </p>
        </div>
        <Button render={<Link to={`${base}/tickets/new`} />} className="min-h-10 px-4">
          {t("tickets.list.createTicket")}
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
            <SelectTrigger className="h-8 w-44 bg-card" aria-label={t("tickets.list.filterDbAria")}>
              <SelectValue>
                {(v: string | null) => {
                  if (!v || v === "all") return t("tickets.list.allDatabases");
                  const match = userDbs.find((d) => d.id === v);
                  return match ? t("tickets.list.dbValue", { name: match.name }) : t("tickets.list.dbFallback");
                }}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("tickets.list.allDatabases")}</SelectItem>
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
            <SelectTrigger className="h-8 w-44 bg-card" aria-label={t("tickets.list.filterStatusAria")}>
              <SelectValue>
                {(v: string | null) =>
                  !v || v === "all"
                    ? t("tickets.list.allStatuses")
                    : t("tickets.list.statusValue", { status: statusLabel(v) })
                }
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("tickets.list.allStatuses")}</SelectItem>
              <SelectItem value="draft">{t("common.status.draft")}</SelectItem>
              <SelectItem value="succeeded">{t("common.status.succeeded")}</SelectItem>
              <SelectItem value="running">{t("common.status.running")}</SelectItem>
              <SelectItem value="queued">{t("tickets.list.statusQueuedScheduled")}</SelectItem>
              <SelectItem value="failed">{t("common.status.failed")}</SelectItem>
              <SelectItem value="needs_reconciliation">{t("common.status.needsReconciliation")}</SelectItem>
              <SelectItem value="cancelled">{t("common.status.cancelled")}</SelectItem>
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
            <SelectTrigger className="h-8 w-40 bg-card" aria-label={t("tickets.list.filterKindAria")}>
              <SelectValue>{(v: string | null) => (!v || v === "all" ? t("tickets.list.allWorkflows") : v)}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("tickets.list.allWorkflows")}</SelectItem>
              <SelectItem value="DML">{t("tickets.list.kindDmlOption")}</SelectItem>
              <SelectItem value="DDL">{t("tickets.list.kindDdlOption")}</SelectItem>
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
            <SelectTrigger className="h-8 w-44 bg-card" aria-label={t("tickets.list.filterOriginAria")}>
              <SelectValue>
                {(v: string | null) => {
                  if (!v || v === "all") return t("tickets.list.allOrigins");
                  if (v === "manual") return t("tickets.list.originManualValue");
                  if (v === "ui_role") return t("tickets.list.originRoleValue");
                  if (v === "ui_catalog") return t("tickets.list.originCatalogValue");
                  return v;
                }}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{t("tickets.list.allOrigins")}</SelectItem>
              <SelectItem value="manual">{t("tickets.list.originManualOption")}</SelectItem>
              <SelectItem value="ui_role">{t("tickets.list.originRoleOption")}</SelectItem>
              <SelectItem value="ui_catalog">{t("tickets.list.originCatalogOption")}</SelectItem>
            </SelectContent>
          </Select>

          <Input
            value={searchQuery}
            onChange={(e) => {
              setSearchQuery(e.target.value);
              resetToFirstPage();
            }}
            placeholder={t("tickets.list.searchPlaceholder")}
            aria-label={t("tickets.list.searchAria")}
            className="h-8 w-60 bg-card text-xs"
          />
        </div>

        <div className="flex items-center gap-2 text-muted-foreground">
          <span>{t("tickets.list.rowsPerPage")}</span>
          <Select
            value={String(pageSize)}
            onValueChange={(v) => {
              if (v) {
                setPageSize(Number(v));
                resetToFirstPage();
              }
            }}
          >
            <SelectTrigger className="h-8 w-20 bg-card font-mono" aria-label={t("tickets.list.ticketsPerPageAria")}>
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
          <p className="px-5 py-6 text-xs text-muted-foreground">{t("tickets.list.loading")}</p>
        ) : tickets.length === 0 ? (
          <div className="px-5 py-8 text-center text-xs text-muted-foreground">
            <p className="font-semibold text-foreground">{t("tickets.list.emptyTitle")}</p>
            <p className="mt-1">{t("tickets.list.emptyDesc")}</p>
          </div>
        ) : (
          <>
            <ul className="divide-y divide-border">
              {tickets.map((ticket) => (
                <li key={ticket.id}>
                  <Link
                    to={`${base}/tickets/${ticket.id}`}
                    className="flex flex-wrap items-center justify-between gap-4 px-5 py-4 hover:bg-accent/50"
                  >
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-mono text-xs text-muted-foreground">#{ticket.number}</span>
                        <Badge variant="mono">{ticket.kind}</Badge>
                        <TicketSourceBadge source={ticket.source} />
                        <span className="font-semibold text-sm">{ticket.title}</span>
                        {ticket.status !== "draft" && ticket.config?.transactionMode === "autocommit" && (
                          <Badge variant="neutral">{t("tickets.list.autocommitBadge")}</Badge>
                        )}
                      </div>
                      <p className="mt-1 text-xs text-muted-foreground">
                        {t("tickets.list.databaseLabel")}{" "}
                        <span className="font-mono">
                          {ticket.databaseName}
                          {ticket.config?.defaultSchema ? `.${ticket.config.defaultSchema}` : ""}
                        </span>{" "}
                        · {t("tickets.list.roleLabel")} <span className="font-mono">{ticket.executionRole}</span> ·{" "}
                        {t("tickets.list.reasonLabel")} {ticket.reason} · {formatDateTime(ticket.createdAt, i18n.language)}
                      </p>
                    </div>
                    <div className="flex items-center gap-3">
                      {ticket.durationMs !== undefined && (
                        <span className="font-mono text-xs text-muted-foreground">{ticket.durationMs} ms</span>
                      )}
                      <TicketStatusBadge status={ticket.status} />
                    </div>
                  </Link>
                </li>
              ))}
            </ul>

            {/* Footer Pagination Bar */}
            <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border bg-[#fbfbf9] px-5 py-3 text-xs">
              <span className="text-muted-foreground">
                {t("tickets.list.showingRange", {
                  start: rangeStart,
                  end: rangeEnd,
                  total: totalCount,
                  count: totalCount,
                  page: currentPageNumber,
                })}
              </span>

              <div className="flex items-center gap-2">
                <Button
                  type="button"
                  variant="outline"
                  size="xs"
                  disabled={cursorStack.length <= 1 || ticketsListQuery.isFetching}
                  onClick={() => setCursorStack((prev) => (prev.length > 1 ? prev.slice(0, -1) : prev))}
                >
                  {t("tickets.list.prevPage")}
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
                  {t("tickets.list.nextPage")}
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
  const { t } = useTranslation();
  switch (source) {
    case "ui_role":
      return <Badge variant="neutral">{t("tickets.sourceRole")}</Badge>;
    case "ui_catalog":
      return <Badge variant="neutral">{t("tickets.sourceCatalog")}</Badge>;
    default:
      return null;
  }
}
