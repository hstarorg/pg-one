import { useEffect, useRef, useState } from "react";
import { Link, useNavigate } from "react-router";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { Textarea } from "@/shared/ui/textarea";
import { serverPath, type MockServer } from "../servers/mockServers";
import { useMockWorkspace } from "../workspace/mockWorkspace";

interface SqlTabResult {
  status: "ok" | "rejected" | "error";
  columns?: string[];
  rows?: unknown[][];
  durationMs: number;
  truncated?: boolean;
  message?: string;
  rejectedDmlSql?: string;
}

interface SqlTab {
  id: string;
  title: string;
  serverId: string;
  serverName: string;
  databaseId: string;
  databaseName: string;
  sql: string;
  result?: SqlTabResult;
}

export function SqlWorkbenchPage({ server }: { server: MockServer }) {
  const navigate = useNavigate();
  const { getWorkspace, sqlDraft, setSqlDraft, setTicketSeed, recordQueryHistory } = useMockWorkspace();
  const ws = getWorkspace(server);
  const base = serverPath(server.id);
  const userDbs = ws.databases.filter((d) => !d.isTemplate);
  const defaultDb = userDbs[0];

  const [tabs, setTabs] = useState<SqlTab[]>(() => [
    {
      id: "tab_1",
      title: "Query 1",
      serverId: server.id,
      serverName: server.name,
      databaseId: defaultDb.id,
      databaseName: defaultDb.name,
      sql: `SELECT id, email, full_name, plan, created_at\n  FROM public.customers\n ORDER BY id ASC\n LIMIT 50;`,
    },
  ]);
  const [activeTabId, setActiveTabId] = useState("tab_1");
  const [running, setRunning] = useState(false);
  const consumedDraftRef = useRef<object | null>(null);

  // Consume incoming draft from "Open in SQL workbench"
  useEffect(() => {
    if (sqlDraft && consumedDraftRef.current !== sqlDraft) {
      consumedDraftRef.current = sqlDraft;
      const targetDb = userDbs.find((d) => d.id === sqlDraft.databaseId) ?? defaultDb;
      const newId = `tab_${crypto.randomUUID()}`;
      setTabs((prev) => [
        ...prev,
        {
          id: newId,
          title: `Preview · ${targetDb.name}`,
          serverId: server.id,
          serverName: server.name,
          databaseId: targetDb.id,
          databaseName: targetDb.name,
          sql: sqlDraft.sqlText,
        },
      ]);
      setActiveTabId(newId);
      setSqlDraft(null);
    }
  }, [sqlDraft, setSqlDraft, server.id, server.name, userDbs, defaultDb]);

  const activeTab = tabs.find((t) => t.id === activeTabId) ?? tabs[0];

  function addTab() {
    const idx = tabs.length + 1;
    const id = `tab_${crypto.randomUUID()}`;
    setTabs((prev) => [
      ...prev,
      {
        id,
        title: `Query ${idx}`,
        serverId: server.id,
        serverName: server.name,
        databaseId: defaultDb.id,
        databaseName: defaultDb.name,
        sql: "SELECT current_database(), current_user, now();",
      },
    ]);
    setActiveTabId(id);
  }

  function closeTab(id: string) {
    if (tabs.length <= 1) return;
    const next = tabs.filter((t) => t.id !== id);
    setTabs(next);
    if (activeTabId === id) {
      setActiveTabId(next[next.length - 1].id);
    }
  }

  function updateActiveTab(patch: Partial<SqlTab>) {
    setTabs((prev) => prev.map((t) => (t.id === activeTab.id ? { ...t, ...patch } : t)));
  }

  function executeQuery() {
    const raw = activeTab.sql.trim();
    if (!raw) return;

    setRunning(true);
    window.setTimeout(() => {
      const stripped = raw.replace(/--.*$/gm, "").trim();
      const firstToken = stripped.split(/\s+/)[0]?.toUpperCase() ?? "";

      // Reject write / locking / transaction control statements in read-only workbench
      const isWriteOrTx =
        /^(INSERT|UPDATE|DELETE|ALTER|CREATE|DROP|TRUNCATE|GRANT|REVOKE|BEGIN|COMMIT|ROLLBACK|SET|VACUUM)\b/i.test(
          stripped
        ) || /\bFOR\s+(UPDATE|SHARE)\b/i.test(stripped);

      if (isWriteOrTx || (firstToken !== "SELECT" && firstToken !== "WITH")) {
        const msg =
          "Rejected by read-only AST guard: SQL workbench executes single read-only SELECT / WITH … SELECT statements inside a READ ONLY transaction. Move DDL/DML changes into an audited ticket.";
        updateActiveTab({
          result: {
            status: "rejected",
            durationMs: 1,
            message: msg,
            rejectedDmlSql: raw,
          },
        });
        recordQueryHistory(server, {
          databaseId: activeTab.databaseId,
          databaseName: activeTab.databaseName,
          kind: "sql",
          sqlText: raw,
          status: "rejected",
          durationMs: 1,
          returnedRows: 0,
          truncated: false,
          errorMessage: msg,
        });
        setRunning(false);
        return;
      }

      // Match against mock relations in the selected database
      const dbRels = ws.relations.filter((r) => r.databaseId === activeTab.databaseId);
      const matchedRel =
        dbRels.find((r) => new RegExp(`\\b${r.name}\\b`, "i").test(stripped)) ??
        (/current_database/i.test(stripped) ? null : dbRels[0]);

      if (!matchedRel) {
        const cols = ["current_database", "current_user", "transaction_read_only", "now"];
        const rows = [
          [
            activeTab.databaseName,
            server.queryUsername || server.adminUsername,
            "on",
            new Date().toISOString(),
          ],
        ];
        updateActiveTab({
          result: { status: "ok", columns: cols, rows, durationMs: 6, truncated: false },
        });
        recordQueryHistory(server, {
          databaseId: activeTab.databaseId,
          databaseName: activeTab.databaseName,
          kind: "sql",
          sqlText: raw,
          status: "succeeded",
          durationMs: 6,
          returnedRows: 1,
          truncated: false,
        });
        setRunning(false);
        return;
      }

      const cols = matchedRel.columns.map((c) => c.name);
      let sourceRows = [...matchedRel.rows];

      // Simple WHERE literal filter support for realistic previewing
      const whereEq = stripped.match(/WHERE\s+([a-z0-9_"]+)\s*=\s*'([^']*)'/i);
      if (whereEq) {
        const colName = whereEq[1].replace(/"/g, "");
        const expected = whereEq[2].toLowerCase();
        sourceRows = sourceRows.filter((r) => String(r[colName] ?? "").toLowerCase() === expected);
      }

      const limitMatch = stripped.match(/LIMIT\s+(\d+)/i);
      const limit = limitMatch ? Math.min(1000, Number(limitMatch[1])) : 1000;
      const truncated = sourceRows.length > limit;
      const sliced = sourceRows.slice(0, limit);
      const matrix = sliced.map((r) =>
        cols.map((c) => (typeof r[c] === "object" && r[c] !== null ? JSON.stringify(r[c]) : r[c]))
      );

      const durationMs = 9 + (raw.length % 19);
      updateActiveTab({
        result: {
          status: "ok",
          columns: cols,
          rows: matrix,
          durationMs,
          truncated,
        },
      });
      recordQueryHistory(server, {
        databaseId: activeTab.databaseId,
        databaseName: activeTab.databaseName,
        kind: "sql",
        sqlText: raw,
        status: "succeeded",
        durationMs,
        returnedRows: matrix.length,
        truncated,
      });
      setRunning(false);
    }, 180);
  }

  function convertToTicket(sqlText: string) {
    const upper = sqlText.trim().toUpperCase();
    const isDdl = /^(CREATE|ALTER|DROP|TRUNCATE)\b/.test(upper);
    setTicketSeed({
      databaseId: activeTab.databaseId,
      kind: isDdl ? "DDL" : "DML",
      title: `${isDdl ? "Schema change" : "Data update"} on ${activeTab.databaseName}`,
      sqlText,
    });
    navigate(`${base}/tickets/new`);
  }

  const dbRelations = ws.relations.filter((r) => r.databaseId === activeTab.databaseId);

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
          <span className="text-muted-foreground">Query role:</span>
          {server.queryConnectionEnabled && server.queryUsername ? (
            <Badge variant="ok">{server.queryUsername}</Badge>
          ) : (
            <Badge variant="warn">
              <Link to={`${base}/settings`}>Unconfigured (configure in Settings)</Link>
            </Badge>
          )}
        </div>
      </div>

      <div className="grid items-start gap-5 lg:grid-cols-[1fr_290px]">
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
              <Select
                value={activeTab.databaseId}
                onValueChange={(val) => {
                  const found = userDbs.find((d) => d.id === val);
                  if (found) updateActiveTab({ databaseId: found.id, databaseName: found.name });
                }}
              >
                <SelectTrigger className="h-7 w-36 bg-card font-mono text-xs" aria-label="Target database">
                  <SelectValue>{() => activeTab.databaseName}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {userDbs.map((d) => (
                    <SelectItem key={d.id} value={d.id}>
                      <span className="font-mono">{d.name}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </div>

          {/* SQL Editor */}
          <div className="p-4">
            <Textarea
              value={activeTab.sql}
              onChange={(e) => updateActiveTab({ sql: e.target.value })}
              rows={7}
              className="font-mono text-xs leading-relaxed"
              aria-label="SQL query editor"
              placeholder="SELECT * FROM public.customers LIMIT 50;"
            />

            <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-2">
                <Button type="button" onClick={executeQuery} disabled={running} className="min-h-9 px-4">
                  {running ? "Running SELECT…" : "Run read-only query"}
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  className="min-h-9"
                  onClick={() => convertToTicket(activeTab.sql)}
                >
                  Send to DDL/DML ticket
                </Button>
              </div>
              <span className="text-xs text-muted-foreground">
                Single read-only <code className="font-mono">SELECT</code> / <code className="font-mono">WITH</code>{" "}
                statement per execution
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
                    onClick={() => convertToTicket(activeTab.result?.rejectedDmlSql ?? activeTab.sql)}
                  >
                    Carry into new Ticket
                  </Button>
                </div>
                <p className="mt-1.5 leading-relaxed">{activeTab.result.message}</p>
              </div>
            ) : (
              <div className="grid gap-3">
                <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                  <div className="flex items-center gap-2">
                    <Badge variant="ok">{activeTab.result.rows?.length ?? 0} row(s)</Badge>
                    <span className="font-mono text-muted-foreground">{activeTab.result.durationMs} ms</span>
                    <span className="text-muted-foreground">
                      source: <span className="font-mono">{activeTab.serverName}/{activeTab.databaseName}</span>
                    </span>
                  </div>
                  {activeTab.result.truncated && (
                    <Badge variant="warn">Truncated at 1,000-row safety limit</Badge>
                  )}
                </div>

                <div className="overflow-x-auto rounded-md border border-border">
                  <table className="w-full border-collapse text-left font-mono text-xs">
                    <thead>
                      <tr className="border-b border-border bg-[#fbfbf9] text-muted-foreground">
                        {activeTab.result.columns?.map((col, idx) => (
                          <th key={`${col}-${idx}`} className="px-3 py-2 font-semibold text-foreground">
                            {col}
                          </th>
                        ))}
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {activeTab.result.rows?.map((r, rIdx) => (
                        <tr key={rIdx} className="hover:bg-accent/30">
                          {r.map((cell, cIdx) => (
                            <td key={cIdx} className="px-3 py-2 whitespace-nowrap">
                              {cell === null || cell === undefined ? (
                                <span className="italic text-muted-foreground">NULL</span>
                              ) : cell === "" ? (
                                <span className="text-muted-foreground">&quot;&quot;</span>
                              ) : (
                                String(cell)
                              )}
                            </td>
                          ))}
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </div>
            )}
          </div>
        </div>

        {/* Right Sidebar: Schema Quick Reference & Query History */}
        <aside className="grid gap-4">
          <section className="rounded-lg border border-border bg-card p-4">
            <h2 className="text-xs font-semibold text-muted-foreground">
              Schema objects in <span className="font-mono text-foreground">{activeTab.databaseName}</span>
            </h2>
            <ul className="mt-2.5 grid gap-1.5 text-xs">
              {dbRelations.map((rel) => (
                <li key={rel.oid} className="flex items-center justify-between gap-2">
                  <button
                    type="button"
                    onClick={() =>
                      updateActiveTab({
                        sql: `SELECT *\n  FROM ${rel.schema}.${rel.name}\n LIMIT 50;`,
                      })
                    }
                    className="truncate font-mono text-primary hover:underline"
                  >
                    {rel.schema}.{rel.name}
                  </button>
                  <span className="font-mono text-[10px] text-muted-foreground">{rel.columns.length} cols</span>
                </li>
              ))}
            </ul>
          </section>

          <section className="rounded-lg border border-border bg-card p-4">
            <h2 className="text-xs font-semibold text-muted-foreground">Recent query history (30d retention)</h2>
            <ul className="mt-2.5 divide-y divide-border text-xs">
              {ws.queryHistory.slice(0, 6).map((item) => (
                <li key={item.id} className="py-2.5 first:pt-0 last:pb-0">
                  <div className="flex items-center justify-between gap-1.5">
                    <Badge variant={item.status === "succeeded" ? "ok" : "error"}>{item.status}</Badge>
                    <span className="font-mono text-[10px] text-muted-foreground">
                      {item.databaseName} · {item.durationMs}ms
                    </span>
                  </div>
                  <p className="mt-1 line-clamp-2 font-mono text-[11px] text-foreground">{item.sqlText}</p>
                  <button
                    type="button"
                    onClick={() => updateActiveTab({ sql: item.sqlText })}
                    className="mt-1 text-[11px] font-semibold text-primary hover:underline"
                  >
                    Load into editor
                  </button>
                </li>
              ))}
            </ul>
          </section>
        </aside>
      </div>
    </section>
  );
}
