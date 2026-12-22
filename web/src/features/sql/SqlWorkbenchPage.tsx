import type { EditorView } from "@codemirror/view";
import { memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "react-router";
import { APIError, errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Dialog, DialogClose, DialogContent, DialogTitle } from "@/shared/ui/dialog";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { useVirtualRows } from "@/shared/ui/useVirtualRows";
import { listDatabaseRelations, listServerDatabases } from "../catalog/api";
import { serverPath, type ManagedServer } from "../servers/api";
import { useWorkspaceDrafts, type SqlTab } from "../workspace/draftContext";
import { SqlEditor } from "./SqlEditor";
import { SavedQueries } from "./SavedQueries";
import { downloadQueryCSV } from "./csv";
import {
  cancelRunningQuery,
  listServerQueryHistoryPage,
  runReadOnlyQuery,
  type QueryHistoryItem,
  type QuerySessionMode,
} from "./api";

const INITIAL_TAB_BOILERPLATE_SQL =
  "SELECT current_database(), current_user, current_setting('transaction_read_only') AS read_only, now();";
const NEW_TAB_BOILERPLATE_SQL = "SELECT current_database(), current_user, now();";

function isBoilerplateOrEmptySql(raw: string): boolean {
  const trimmed = raw.trim();
  return trimmed === "" || trimmed === INITIAL_TAB_BOILERPLATE_SQL || trimmed === NEW_TAB_BOILERPLATE_SQL;
}

function quoteIdent(ident: string) {
  return /^[a-z_][a-z0-9_]*$/.test(ident) ? ident : `"${ident.replace(/"/g, '""')}"`;
}

export function SqlWorkbenchPage({ server, servers }: { server: ManagedServer; servers: ManagedServer[] }) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { sqlDraft, setSqlDraft, setTicketSeed, tabs, setTabs, activeTabId, setActiveTabId,
    runningQueryInfo, setRunningQueryInfo } = useWorkspaceDrafts();

  const dbsQuery = useQuery({
    queryKey: ["catalog", server.id, "databases"] as const,
    queryFn: ({ signal }) => listServerDatabases(server.id, signal),
    staleTime: 10_000,
  });
  const userDbs = useMemo(
    () => (dbsQuery.data?.databases ?? []).filter((d) => !d.isTemplate && d.connectable),
    [dbsQuery.data?.databases],
  );
  const defaultDb = userDbs.find((db) => db.name === server.maintenanceDatabase) ?? userDbs[0];

  const initialTab = useMemo<SqlTab>(() => ({
    id: "tab_1",
    title: "Query 1",
    serverId: server.id,
    serverName: server.name,
    databaseId: defaultDb?.id ?? "",
    databaseName: defaultDb?.name ?? server.maintenanceDatabase,
    sql: INITIAL_TAB_BOILERPLATE_SQL,
  }), [server.id, server.name, server.maintenanceDatabase, defaultDb]);

  useEffect(() => {
    if (dbsQuery.isPending) return;
    setTabs((current) => current.length ? current : [initialTab]);
  }, [dbsQuery.isPending, initialTab, setTabs]);

  const [sessionMode, setSessionMode] = useState<QuerySessionMode>("admin_ro");
  const [historyDbFilter, setHistoryDbFilter] = useState<string>("__all__");
  const [expandedCell, setExpandedCell] = useState<{ title: string; content: string } | null>(null);
  const [copiedNotice, setCopiedNotice] = useState("");
  const editorRef = useRef<EditorView | null>(null);
  const consumedDraftRef = useRef<object | null>(null);

  const activeTab = tabs.find((tab) => tab.id === activeTabId) ?? tabs[0] ?? initialTab;
  const targetServer = servers.find((item) => item.id === activeTab.serverId);
  const targetDatabasesQuery = useQuery({
    queryKey: ["catalog", activeTab.serverId, "databases"] as const,
    queryFn: ({ signal }) => listServerDatabases(activeTab.serverId, signal),
    enabled: Boolean(targetServer),
    staleTime: 10_000,
  });
  const targetDatabases = (targetDatabasesQuery.data?.databases ?? []).filter((db) => !db.isTemplate && db.connectable);
  const resolvedDatabase = targetDatabases.find((db) => db.id === activeTab.databaseId);
  const effectiveDatabaseId = activeTab.databaseId;
  const effectiveDatabaseName = resolvedDatabase?.name ?? activeTab.databaseName;
  const targetAvailable = Boolean(targetServer && resolvedDatabase && !targetDatabasesQuery.isError);
  const hasDedicatedQueryRole = Boolean(targetServer?.queryConnectionEnabled && targetServer.queryUsername);
  const effectiveSessionMode = hasDedicatedQueryRole ? sessionMode : "admin_ro";

  useEffect(() => {
    if (!sqlDraft || sqlDraft.serverId !== server.id || consumedDraftRef.current === sqlDraft) return;
    consumedDraftRef.current = sqlDraft;
    const newId = makeClientId("tab");
    const tab: SqlTab = {
      id: newId,
      title: "Preview · " + sqlDraft.databaseName,
      serverId: sqlDraft.serverId,
      serverName: server.name,
      databaseId: sqlDraft.databaseId,
      databaseName: sqlDraft.databaseName,
      sql: sqlDraft.sqlText,
    };
    setTabs((current) => [...current, tab]);
    setActiveTabId(newId);
    setSqlDraft(null);
  }, [sqlDraft, setSqlDraft, setTabs, setActiveTabId, server.id, server.name]);

  // 2. Live Relations in active tab's target database for Schema Quick Reference
  const relationsQuery = useQuery({
    queryKey: ["catalog", activeTab.serverId, "db", effectiveDatabaseId, "sql-relations"] as const,
    queryFn: ({ signal }) => listDatabaseRelations(activeTab.serverId, effectiveDatabaseId, signal, true),
    enabled: targetAvailable,
    staleTime: 10_000,
  });

  const dbRelations = useMemo(
    () =>
      (relationsQuery.data ?? []).filter(
        (r) => r.schema !== "pg_catalog" && r.schema !== "information_schema",
      ),
    [relationsQuery.data],
  );

  const editorSchema = useMemo(() => {
    const schemas = new Map<string, Record<string, string[]>>();
    for (const relation of dbRelations) {
      let tables = schemas.get(relation.schema);
      if (!tables) {
        tables = Object.create(null) as Record<string, string[]>;
        schemas.set(relation.schema, tables);
      }
      tables[relation.name] = relation.columnNames ?? [];
    }
    return Object.fromEntries(schemas);
  }, [dbRelations]);

  // 3. Live Persisted Query History (30-day retention in SQLite, cursor-paginated)
  const historyScopeKey = `${server.id}:${historyDbFilter}`;
  const historyQueryKey = ["queries", server.id, "history", historyDbFilter] as const;
  const historyQuery = useQuery({
    queryKey: historyQueryKey,
    queryFn: ({ signal }) =>
      listServerQueryHistoryPage(
        server.id,
        {
          databaseId: historyDbFilter === "__all__" ? undefined : historyDbFilter,
          limit: 25,
        },
        signal,
      ),
    staleTime: 5_000,
  });

  const [olderHistory, setOlderHistory] = useState<{
    scopeKey: string;
    baseTopId: string;
    items: QueryHistoryItem[];
    hasMore: boolean;
    nextCursor?: string;
  } | null>(null);
  const [loadingOlderHistory, setLoadingOlderHistory] = useState(false);

  const firstHistoryPage = historyQuery.data;
  const baseHistoryTopId = firstHistoryPage?.items[0]?.id ?? "";
  const validOlderHistory =
    olderHistory && olderHistory.scopeKey === historyScopeKey && olderHistory.baseTopId === baseHistoryTopId
      ? olderHistory
      : null;

  const historyItems = useMemo(() => {
    const base = firstHistoryPage?.items ?? [];
    if (!validOlderHistory || validOlderHistory.items.length === 0) return base;
    const seen = new Set(base.map((i) => i.id));
    return [...base, ...validOlderHistory.items.filter((i) => !seen.has(i.id))];
  }, [firstHistoryPage?.items, validOlderHistory]);

  const historyHasMore = validOlderHistory ? validOlderHistory.hasMore : Boolean(firstHistoryPage?.hasMore);
  const historyNextCursor = validOlderHistory ? validOlderHistory.nextCursor : firstHistoryPage?.nextCursor;

  async function handleLoadOlderHistory() {
    if (!historyNextCursor || loadingOlderHistory) return;
    setLoadingOlderHistory(true);
    try {
      const nextPage = await listServerQueryHistoryPage(server.id, {
        databaseId: historyDbFilter === "__all__" ? undefined : historyDbFilter,
        cursor: historyNextCursor,
        limit: 25,
      });
      setOlderHistory((prev) => {
        const existing =
          prev && prev.scopeKey === historyScopeKey && prev.baseTopId === baseHistoryTopId ? prev.items : [];
        return {
          scopeKey: historyScopeKey,
          baseTopId: baseHistoryTopId,
          items: [...existing, ...nextPage.items],
          hasMore: nextPage.hasMore,
          nextCursor: nextPage.nextCursor,
        };
      });
    } finally {
      setLoadingOlderHistory(false);
    }
  }

  const nextTabSeqRef = useRef(1);

  function makeClientId(prefix: string): string {
    if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
      return `${prefix}_${crypto.randomUUID()}`;
    }
    const rand = Math.random().toString(16).slice(2) + Date.now().toString(16);
    return `${prefix}_${rand}`;
  }

  function addTab() {
    flushPendingSql();
    const id = makeClientId("tab");
    setTabs((prev) => {
      let maxNum = nextTabSeqRef.current;
      for (const t of prev) {
        const m = /^Query (\d+)$/.exec(t.title);
        if (m) maxNum = Math.max(maxNum, Number(m[1]));
      }
      const nextNum = maxNum + 1;
      nextTabSeqRef.current = nextNum;
      return [
        ...prev,
        {
          id,
          title: `Query ${nextNum}`,
          serverId: server.id,
          serverName: server.name,
          databaseId: defaultDb?.id ?? "",
          databaseName: defaultDb?.name ?? server.maintenanceDatabase,
          sql: NEW_TAB_BOILERPLATE_SQL,
        },
      ];
    });
    setActiveTabId(id);
  }

  function closeTab(id: string) {
    if (tabs.length <= 1) return;
    const next = tabs.filter((t) => t.id !== id);
    setTabs(next);
    if (activeTabId === id) {
      setActiveTabId(next[next.length - 1]!.id);
    }
  }

  function updateTabById(tabId: string, patch: Partial<SqlTab>) {
    setTabs((prev) => prev.map((t) => (t.id === tabId ? { ...t, ...patch } : t)));
  }

  function updateActiveTab(patch: Partial<SqlTab>) {
    updateTabById(activeTab.id, patch);
  }

  const pendingSqlFlushRef = useRef<{ tabId: string; sql: string; timer: number } | null>(null);
  const flushPendingSql = useCallback(() => {
    const pending = pendingSqlFlushRef.current;
    if (!pending) return;
    window.clearTimeout(pending.timer);
    pendingSqlFlushRef.current = null;
    setTabs((prev) => prev.map((t) => (t.id === pending.tabId ? { ...t, sql: pending.sql } : t)));
  }, [setTabs]);

  useEffect(() => {
    return () => {
      flushPendingSql();
    };
  }, [activeTab.id, flushPendingSql]);

  const handleEditorSqlChange = useCallback(
    (nextSql: string) => {
      const tabId = activeTab.id;
      if (pendingSqlFlushRef.current) {
        window.clearTimeout(pendingSqlFlushRef.current.timer);
        if (pendingSqlFlushRef.current.tabId !== tabId) {
          const prevPending = pendingSqlFlushRef.current;
          setTabs((prev) => prev.map((t) => (t.id === prevPending.tabId ? { ...t, sql: prevPending.sql } : t)));
        }
      }
      const timer = window.setTimeout(() => {
        pendingSqlFlushRef.current = null;
        setTabs((prev) => prev.map((t) => (t.id === tabId ? { ...t, sql: nextSql } : t)));
      }, 220);
      pendingSqlFlushRef.current = { tabId, sql: nextSql, timer };
    },
    [activeTab.id, setTabs],
  );

  function getSelectedOrFullSql(): string {
    const state = editorRef.current?.state;
    const selection = state?.selection.main;
    const selected = selection && state?.sliceDoc(selection.from, selection.to).trim();
    return selected || (state ? state.doc.toString() : activeTab.sql).trim();
  }

  async function executeQuery(explain = false) {
    const sqlToRun = getSelectedOrFullSql();
    const tabId = activeTab.id;
    const targetServerId = activeTab.serverId;
    const targetDbId = effectiveDatabaseId;
    if (!targetAvailable || runningQueryInfo) return;

    if (!sqlToRun) {
      updateTabById(tabId, {
        result: {
          status: "failed",
          durationMs: 0,
          error: { code: "empty_query", message: "Enter a read-only SELECT query to run." },
        },
      });
      return;
    }

    const queryId = makeClientId("qry");
    const abort = new AbortController();

    setRunningQueryInfo({ tabId, serverId: targetServerId, databaseId: targetDbId, queryId, abort });

    try {
      const res = await runReadOnlyQuery(
        targetServerId,
        targetDbId,
        { queryId, sql: sqlToRun, mode: effectiveSessionMode, explain },
        abort.signal,
      );

      if (res.error?.code === "target_changed" || res.error?.code === "3D000") {
        void queryClient.invalidateQueries({ queryKey: ["catalog", targetServerId, "databases"] });
      }
      updateTabById(tabId, {
        result: {
          status: res.status,
          explained: explain,
          columns: res.columns,
          rows: res.rows,
          durationMs: res.durationMs,
          truncated: res.truncated,
          truncatedReason: res.truncatedReason,
          executedRole: res.executedRole,
          error: res.error,
          rejectedSql: res.status === "rejected" ? sqlToRun : undefined,
        },
      });
    } catch (cause) {
      if (cause instanceof APIError && cause.status === 404) {
        void queryClient.invalidateQueries({ queryKey: ["catalog", targetServerId, "databases"] });
      }
      if (abort.signal.aborted) {
        updateTabById(tabId, {
          result: {
            status: "cancelled",
            durationMs: 0,
            error: { code: "57014", message: "Query cancelled by user." },
          },
        });
      } else {
        updateTabById(tabId, {
          result: {
            status: "failed",
            durationMs: 0,
            error: { code: "request_error", message: errorMessage(cause) },
          },
        });
      }
    } finally {
      setRunningQueryInfo((cur) => (cur?.queryId === queryId ? null : cur));
      await queryClient.invalidateQueries({ queryKey: ["queries", targetServerId, "history"] });
    }
  }

  async function handleCancelRunning() {
    if (!runningQueryInfo) return;
    const { serverId: sId, databaseId: dId, queryId, abort } = runningQueryInfo;
    try {
      await cancelRunningQuery(sId, dId, queryId);
    } catch {
      // Fallback to aborting client fetch if server already finished
      abort.abort();
    }
  }

  function convertToTicket(sqlText: string) {
    if (!targetAvailable) return;
    const upper = sqlText.trim().toUpperCase();
    const isDdl = /^(CREATE|ALTER|DROP|TRUNCATE|COMMENT|RENAME|REINDEX)\b/.test(upper);
    setTicketSeed({
      databaseId: effectiveDatabaseId,
      kind: isDdl ? "DDL" : "DML",
      title: `${isDdl ? "Schema change" : "Data update"} on ${effectiveDatabaseName}`,
      sqlText,
    });
    navigate(`${serverPath(activeTab.serverId)}/tickets/new`);
  }

  const copyCellText = useCallback((raw: unknown) => {
    const text =
      raw === null || raw === undefined
        ? "NULL"
        : typeof raw === "object"
          ? JSON.stringify(raw, null, 2)
          : String(raw);
    void navigator.clipboard?.writeText(text);
    setCopiedNotice("Copied cell");
    window.setTimeout(() => setCopiedNotice(""), 1500);
  }, []);

  const handleExpandCell = useCallback((title: string, content: string) => {
    setExpandedCell({ title, content });
  }, []);

  const isRunningActiveTab = runningQueryInfo?.tabId === activeTab.id;
  const isAnyRunning = runningQueryInfo !== null;

  return (
    <section className="w-full min-w-0" aria-labelledby="sql-heading">
      <div className="mb-5 flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 id="sql-heading" className="text-3xl font-bold tracking-tight">
            SQL workbench
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            Read-only query console · Enforces <code className="font-mono text-xs">SET TRANSACTION READ ONLY</code> ·
            Limits: 30s timeout, 1,000 rows, 10 MiB.
          </p>
        </div>

        <div className="flex items-center gap-2 text-xs">
          <span className="text-muted-foreground">Query session:</span>
          {hasDedicatedQueryRole ? (
            <Select
              value={effectiveSessionMode}
              onValueChange={(v) => {
                if (v) setSessionMode(v as QuerySessionMode);
              }}
            >
              <SelectTrigger className="h-8 w-72 bg-card font-mono text-xs" aria-label="Query session mode">
                <SelectValue>
                  {(v: QuerySessionMode | null) =>
                    v === "query_role"
                      ? `${targetServer?.queryUsername} · Dedicated query role`
                      : `${targetServer?.adminUsername} · READ ONLY tx (Recommended)`
                  }
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="admin_ro">
                  <span className="font-mono font-semibold">{targetServer?.adminUsername}</span>
                  <span className="ml-2 text-xs text-muted-foreground">READ ONLY tx (Recommended)</span>
                </SelectItem>
                <SelectItem value="query_role">
                  <span className="font-mono font-semibold">{targetServer?.queryUsername}</span>
                  <span className="ml-2 text-xs text-muted-foreground">Dedicated query role</span>
                </SelectItem>
              </SelectContent>
            </Select>
          ) : (
            <Badge variant="ok">{targetServer?.adminUsername} · READ ONLY tx</Badge>
          )}
        </div>
      </div>

      <div className="grid items-start gap-5 lg:grid-cols-[1fr_310px]">
        {/* Editor & Results Pane */}
        <div className="min-w-0 rounded-lg border border-border bg-card">
          {/* Multi-tab bar */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border bg-[#fbfbf9] px-3 py-2">
            <div className="flex flex-wrap items-center gap-1.5">
              {tabs.map((tab) => {
                const active = tab.id === activeTab.id;
                return (
                  <div
                    key={tab.id}
                    className={`inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1 text-xs ${
                      active
                        ? "border-primary/30 bg-card font-semibold text-primary shadow-2xs"
                        : "border-transparent text-muted-foreground hover:bg-muted/70"
                    }`}
                  >
                    <button type="button" onClick={() => setActiveTabId(tab.id)} className="flex items-center gap-1.5">
                      <span>{tab.title}</span>
                      <span className="rounded bg-muted px-1 font-mono text-[10px] text-muted-foreground">
                        {tab.serverId !== server.id ? `${tab.serverName}/` : ""}
                        {tab.databaseName}
                      </span>
                    </button>
                    {tabs.length > 1 && (
                      <button
                        type="button"
                        aria-label={`Close ${tab.title}`}
                        onClick={() => closeTab(tab.id)}
                        className="ml-0.5 text-muted-foreground hover:text-foreground"
                      >
                        ×
                      </button>
                    )}
                  </div>
                );
              })}
              <Button type="button" variant="ghost" size="xs" onClick={addTab}>
                + New tab
              </Button>
            </div>

            {/* Explicit target selector per tab */}
            <div className="flex items-center gap-2 text-xs">
              <span className="text-muted-foreground">Target:</span>
              <Badge variant="mono">{activeTab.serverName}</Badge>
              {targetDatabases.length > 0 ? (
                <Select
                  value={resolvedDatabase?.id ?? null}
                  disabled={isRunningActiveTab}
                  onValueChange={(val) => {
                    const found = targetDatabases.find((d) => d.id === val);
                    if (found) updateActiveTab({ databaseId: found.id, databaseName: found.name, result: undefined });
                  }}
                >
                  <SelectTrigger className="h-7 w-40 bg-card font-mono text-xs" aria-label="Target database">
                    <SelectValue>{() => resolvedDatabase?.name ?? "Select database"}</SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    {targetDatabases.map((d) => (
                      <SelectItem key={d.id} value={d.id}>
                        <span className="font-mono">{d.name}</span>
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              ) : (
                <Badge variant="mono">{effectiveDatabaseName}</Badge>
              )}
            </div>
          </div>

          {/* SQL Editor */}
          <div className="p-4">
            {!targetAvailable && (!targetServer || !targetDatabasesQuery.isPending) && (
              <p role="alert" className="mb-3 text-xs text-destructive">
                {targetDatabasesQuery.isError
                  ? "Could not verify the target database. Refresh the database list to continue."
                  : `Database ${activeTab.serverName} / ${activeTab.databaseName} is unavailable. Select a database to continue.`}
              </p>
            )}
            {targetDatabasesQuery.isError && (
              <Button type="button" variant="outline" size="xs" className="mb-3"
                onClick={() => void targetDatabasesQuery.refetch()}>
                Refresh databases
              </Button>
            )}
            <SqlEditor
              key={activeTab.id}
              editorRef={editorRef}
              value={activeTab.sql}
              schema={editorSchema}
              onChange={handleEditorSqlChange}
              onRun={() => {
                flushPendingSql();
                void executeQuery();
              }}
            />

            <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  type="button"
                  onClick={() => {
                    flushPendingSql();
                    void executeQuery();
                  }}
                  disabled={isAnyRunning || !targetAvailable}
                  className="min-h-9 px-4"
                >
                  {isRunningActiveTab ? "Running query…" : "Run read-only query"}
                </Button>
                <Button type="button" variant="outline" className="min-h-9"
                  disabled={isAnyRunning || !targetAvailable}
                  onClick={() => {
                    flushPendingSql();
                    void executeQuery(true);
                  }}>
                  Explain query
                </Button>
                {isRunningActiveTab && (
                  <Button
                    type="button"
                    variant="destructive"
                    className="min-h-9"
                    onClick={() => void handleCancelRunning()}
                  >
                    Cancel query
                  </Button>
                )}
                <Button
                  type="button"
                  variant="outline"
                  className="min-h-9"
                  onClick={() => {
                    flushPendingSql();
                    convertToTicket(getSelectedOrFullSql());
                  }}
                  disabled={!targetAvailable}
                >
                  Send to DDL/DML ticket
                </Button>
              </div>
              <span className="text-xs text-muted-foreground">
                Shortcut: <kbd className="rounded border border-border bg-muted px-1 font-mono text-[10px]">⌘/Ctrl+Enter</kbd>{" "}
                · Runs selection when highlighted
              </span>
            </div>
          </div>

          {/* Execution Result */}
          <div className="border-t border-border p-4">
            {!activeTab.result ? (
              <p className="text-xs text-muted-foreground">
                Press <strong>Run read-only query</strong> to inspect results. Results stay in page memory and are never
                persisted to browser storage.
              </p>
            ) : activeTab.result.status === "rejected" ? (
              <div className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] p-3.5 text-xs text-[#812231]">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <p className="font-semibold">Write or non-SELECT statement blocked in read-only workbench</p>
                  <Button
                    type="button"
                    size="xs"
                    onClick={() => convertToTicket(activeTab.result?.rejectedSql ?? activeTab.sql)}
                    disabled={!targetAvailable}
                  >
                    Carry into new Ticket
                  </Button>
                </div>
                <p className="mt-1.5 leading-relaxed">{activeTab.result.error?.message}</p>
              </div>
            ) : activeTab.result.status === "cancelled" ? (
              <div className="rounded-md border border-[#d9c99e] bg-[#fdf9ec] p-3.5 text-xs text-[#6e5314]">
                <p className="font-semibold">Query cancelled ({activeTab.result.durationMs} ms)</p>
                <p className="mt-1">{activeTab.result.error?.message ?? "Execution stopped by user cancellation."}</p>
              </div>
            ) : activeTab.result.status === "failed" ? (
              <div
                className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] p-3.5 text-xs text-[#812231]"
                role="alert"
              >
                <div className="flex flex-wrap items-center gap-2">
                  <p className="font-semibold">Query execution failed</p>
                  {activeTab.result.error?.code && (
                    <Badge variant="mono">SQLSTATE {activeTab.result.error.code}</Badge>
                  )}
                  {Boolean(activeTab.result.error?.position) && (
                    <Badge variant="mono">char {activeTab.result.error?.position}</Badge>
                  )}
                </div>
                <p className="mt-1.5 font-mono leading-relaxed wrap-anywhere">
                  {activeTab.result.error?.message}
                </p>
                {activeTab.result.error?.detail && (
                  <p className="mt-1 font-mono text-[11px] opacity-90">{activeTab.result.error.detail}</p>
                )}
                {activeTab.result.error?.hint && (
                  <p className="mt-1 text-[11px]">Hint: {activeTab.result.error.hint}</p>
                )}
              </div>
            ) : activeTab.result.explained ? (
              <section aria-label="Execution plan">
                <h2 className="mb-2 text-sm font-semibold">Estimated execution plan</h2>
                <pre className="max-h-96 overflow-auto rounded border border-border bg-muted/50 p-3 text-xs">
                  {JSON.stringify(activeTab.result.rows?.[0]?.[0] ?? null, null, 2)}
                </pre>
              </section>
            ) : (
              <div className="grid gap-3">
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge variant="ok">{activeTab.result.rows?.length ?? 0} row(s)</Badge>
                    <span className="font-mono text-muted-foreground">{activeTab.result.durationMs} ms</span>
                    <span className="text-muted-foreground">
                      source: <span className="font-mono">{activeTab.serverName}/{activeTab.databaseName}</span>
                    </span>
                    {activeTab.result.executedRole && (
                      <span className="text-muted-foreground">
                        role: <span className="font-mono">{activeTab.result.executedRole}</span>
                      </span>
                    )}
                    {copiedNotice && <span className="font-medium text-[#1b6539]">{copiedNotice}</span>}
                  </div>
                  {activeTab.result.truncated && (
                    <Badge variant="warn">
                      {activeTab.result.truncatedReason === "byte_limit"
                        ? "Truncated at 10 MiB safety limit"
                        : "Truncated at 1,000-row safety limit"}
                    </Badge>
                  )}
                  {Boolean(activeTab.result.columns?.length) && (
                    <Button type="button" size="xs" variant="outline" onClick={() => downloadQueryCSV(
                      activeTab.result?.columns?.map((column) => column.name) ?? [],
                      activeTab.result?.rows ?? [],
                      activeTab.databaseName,
                    )}>
                      Export CSV
                    </Button>
                  )}
                </div>

                <QueryResultGrid
                  columns={activeTab.result.columns ?? []}
                  rows={activeTab.result.rows ?? []}
                  onCopyCell={copyCellText}
                  onExpandCell={handleExpandCell}
                />
              </div>
            )}
          </div>
        </div>

        {/* Right Sidebar: Schema Quick Reference & Persisted Query History */}
        <aside className="grid gap-4">
          {targetServer && (
            <SavedQueries
              key={targetServer.id}
              serverId={targetServer.id}
              databaseId={resolvedDatabase?.id}
              databaseName={effectiveDatabaseName}
              readSql={getSelectedOrFullSql}
              onOpen={(saved) => {
                const id = makeClientId("tab");
                setTabs((current) => [...current, {
                  id,
                  title: saved.name,
                  serverId: targetServer.id,
                  serverName: targetServer.name,
                  databaseId: saved.databaseId,
                  databaseName: saved.databaseName,
                  sql: saved.sql,
                }]);
                setActiveTabId(id);
              }}
            />
          )}
          <section className="rounded-lg border border-border bg-card p-4">
            <h2 className="text-xs font-semibold text-muted-foreground">
              Schema objects in <span className="font-mono text-foreground">{activeTab.databaseName}</span>
            </h2>
            {relationsQuery.isLoading ? (
              <p className="mt-2.5 text-xs text-muted-foreground">Loading tables &amp; views…</p>
            ) : dbRelations.length === 0 ? (
              <p className="mt-2.5 text-xs text-muted-foreground">No user tables or views in this database yet.</p>
            ) : (
              <ul className="mt-2.5 max-h-56 grid gap-1.5 overflow-y-auto text-xs">
                {dbRelations.map((rel) => (
                  <li key={rel.oid} className="flex items-center justify-between gap-2">
                    <button
                      type="button"
                      onClick={() => {
                        flushPendingSql();
                        const nextSql = `SELECT *\n  FROM ${quoteIdent(rel.schema)}.${quoteIdent(rel.name)}\n LIMIT 50;`;
                        const liveSql = editorRef.current?.state.doc.toString() ?? activeTab.sql;
                        if (isBoilerplateOrEmptySql(liveSql)) {
                          updateActiveTab({ sql: nextSql });
                          return;
                        }
                        const id = makeClientId("tab");
                        setTabs((prev) => [
                          ...prev,
                          {
                            id,
                            title: `${rel.schema}.${rel.name}`,
                            serverId: activeTab.serverId,
                            serverName: activeTab.serverName,
                            databaseId: effectiveDatabaseId,
                            databaseName: effectiveDatabaseName,
                            sql: nextSql,
                          },
                        ]);
                        setActiveTabId(id);
                      }}
                      className="truncate font-mono text-primary hover:underline"
                    >
                      {rel.schema}.{rel.name}
                    </button>
                    <span className="shrink-0 font-mono text-[10px] text-muted-foreground">{rel.columnCount} cols</span>
                  </li>
                ))}
              </ul>
            )}
          </section>

          <section className="rounded-lg border border-border bg-card p-4">
            <div className="flex items-center justify-between gap-2">
              <h2 className="text-xs font-semibold text-muted-foreground">Query history (30d)</h2>
              <Select
                value={historyDbFilter}
                onValueChange={(v) => {
                  if (v) setHistoryDbFilter(v);
                }}
              >
                <SelectTrigger className="h-6 w-28 bg-card font-mono text-[11px]" aria-label="Filter history by database">
                  <SelectValue>
                    {(val: string | null) => {
                      if (!val || val === "__all__") return "All DBs";
                      return userDbs.find((d) => d.id === val)?.name ?? "DB";
                    }}
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="__all__">All DBs</SelectItem>
                  {userDbs.map((d) => (
                    <SelectItem key={d.id} value={d.id}>
                      <span className="font-mono">{d.name}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>

            {historyQuery.isLoading ? (
              <p className="mt-2.5 text-xs text-muted-foreground">Loading query history…</p>
            ) : historyItems.length === 0 ? (
              <p className="mt-2.5 text-xs text-muted-foreground">No queries recorded on this server yet.</p>
            ) : (
              <>
                <ul className="mt-2.5 max-h-80 divide-y divide-border overflow-y-auto text-xs">
                  {historyItems.map((item) => (
                    <li key={item.id} className="py-2.5 first:pt-0 last:pb-0">
                      <div className="flex items-center justify-between gap-1.5">
                        <div className="flex items-center gap-1.5">
                          <Badge
                            variant={
                              item.status === "succeeded"
                                ? "ok"
                                : item.status === "cancelled"
                                  ? "warn"
                                  : "error"
                            }
                          >
                            {item.status}
                          </Badge>
                          {item.kind === "preview" && <Badge variant="mono">preview</Badge>}
                          {item.explained && <Badge variant="mono">explain</Badge>}
                        </div>
                        <span className="font-mono text-[10px] text-muted-foreground">
                          {item.databaseName} · {item.durationMs}ms
                        </span>
                      </div>
                      <p className="mt-1 line-clamp-2 font-mono text-[11px] text-foreground">{item.sqlText}</p>
                      <button
                        type="button"
                        onClick={() => {
                          flushPendingSql();
                          const id = makeClientId("tab");
                          setTabs((current) => [...current, {
                            id,
                            title: "History · " + item.databaseName,
                            serverId: server.id,
                            serverName: server.name,
                            databaseId: item.databaseId,
                            databaseName: item.databaseName,
                            sql: item.sqlText,
                          }]);
                          setActiveTabId(id);
                        }}
                        className="mt-1 text-[11px] font-semibold text-primary hover:underline"
                      >
                        Load into editor
                      </button>
                    </li>
                  ))}
                </ul>
                {historyHasMore && (
                  <div className="mt-2.5 border-t border-border pt-2.5">
                    <Button
                      type="button"
                      variant="outline"
                      size="xs"
                      className="w-full"
                      disabled={loadingOlderHistory}
                      onClick={() => void handleLoadOlderHistory()}
                    >
                      {loadingOlderHistory ? "Loading…" : "Load older queries"}
                    </Button>
                  </div>
                )}
              </>
            )}
          </section>
        </aside>
      </div>

      {/* Cell Inspector Dialog */}
      <Dialog open={expandedCell !== null} onOpenChange={(open) => !open && setExpandedCell(null)}>
        <DialogContent size="lg">
          <DialogTitle className="font-mono text-base">{expandedCell?.title}</DialogTitle>
          <pre className="max-h-80 overflow-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-xs leading-relaxed">
            {expandedCell?.content}
          </pre>
          <div className="flex justify-end gap-2">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={() => expandedCell && copyCellText(expandedCell.content)}
            >
              Copy
            </Button>
            <DialogClose render={<Button type="button" variant="outline" size="sm" />}>Close</DialogClose>
          </div>
        </DialogContent>
      </Dialog>
    </section>
  );
}

const QueryResultGrid = memo(function QueryResultGrid({
  columns,
  rows,
  onCopyCell,
  onExpandCell,
}: {
  columns: { name: string }[];
  rows: unknown[][];
  onCopyCell: (raw: unknown) => void;
  onExpandCell: (title: string, content: string) => void;
}) {
  const virtual = useVirtualRows(rows.length, 36, 16, 560);
  const colSpan = Math.max(1, columns.length);
  const visibleRows = virtual.isVirtualized ? rows.slice(virtual.startIndex, virtual.endIndex) : rows;

  return (
    <div
      ref={virtual.containerRef}
      onScroll={virtual.onScroll}
      className={
        virtual.isVirtualized
          ? "max-h-[560px] overflow-auto rounded-md border border-border"
          : "overflow-x-auto rounded-md border border-border"
      }
    >
      <table className="w-full border-collapse text-left font-mono text-xs">
        <thead className={virtual.isVirtualized ? "sticky top-0 z-10" : undefined}>
          <tr className="border-b border-border bg-[#fbfbf9] text-muted-foreground">
            {columns.map((col, idx) => (
              <th key={`${col.name}-${idx}`} className="px-3 py-2 font-semibold text-foreground">
                {col.name}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="divide-y divide-border">
          {rows.length === 0 ? (
            <tr>
              <td colSpan={colSpan} className="px-4 py-6 text-center font-sans text-muted-foreground">
                Query succeeded and returned 0 rows.
              </td>
            </tr>
          ) : (
            <>
              {virtual.topPaddingPx > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colSpan} style={{ height: virtual.topPaddingPx, padding: 0, border: 0 }} />
                </tr>
              )}
              {visibleRows.map((r, idx) => {
                const rIdx = virtual.startIndex + idx;
                return (
                  <tr key={rIdx} className="hover:bg-accent/30">
                    {r.map((cell, cIdx) => {
                      const colName = columns[cIdx]?.name ?? `col_${cIdx + 1}`;
                      return (
                        <td
                          key={cIdx}
                          className="max-w-[260px] px-3 py-2 align-top"
                          onDoubleClick={() => onCopyCell(cell)}
                          title="Double-click to copy cell value"
                        >
                          <ResultCell column={colName} value={cell} onExpand={onExpandCell} />
                        </td>
                      );
                    })}
                  </tr>
                );
              })}
              {virtual.bottomPaddingPx > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colSpan} style={{ height: virtual.bottomPaddingPx, padding: 0, border: 0 }} />
                </tr>
              )}
            </>
          )}
        </tbody>
      </table>
    </div>
  );
});

function ResultCell({
  column,
  value,
  onExpand,
}: {
  column: string;
  value: unknown;
  onExpand: (title: string, content: string) => void;
}) {
  if (value === null || value === undefined) {
    return <span className="italic text-muted-foreground">NULL</span>;
  }
  if (value === "") {
    return <span className="text-muted-foreground">&quot;&quot;</span>;
  }
  if (typeof value === "object") {
    const pretty = JSON.stringify(value, null, 2);
    const compact = JSON.stringify(value);
    return (
      <button
        type="button"
        onClick={() => onExpand(`Column "${column}" (JSON / Array)`, pretty)}
        className="max-w-full truncate rounded bg-accent/60 px-1.5 py-0.2 text-left text-primary hover:bg-accent"
      >
        {compact}
      </button>
    );
  }
  const text = String(value);
  if (text.length > 48) {
    return (
      <button
        type="button"
        onClick={() => onExpand(`Column "${column}"`, text)}
        className="max-w-full truncate text-left underline decoration-dotted underline-offset-2"
      >
        {text.slice(0, 48)}…
      </button>
    );
  }
  return <span className="whitespace-nowrap">{text}</span>;
}
