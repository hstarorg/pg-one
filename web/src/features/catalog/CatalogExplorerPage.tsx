import {
  memo,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type FormEvent,
  type MouseEvent as ReactMouseEvent,
} from "react";
import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/shared/ui/tabs";
import { useVirtualRows } from "@/shared/ui/useVirtualRows";
import { serverPath, type ManagedServer } from "../servers/api";
import { useWorkspaceDrafts } from "../workspace/draftContext";
import {
  createDatabaseSchema,
  createServerDatabase,
  getRelationDetail,
  listDatabaseRelations,
  listDatabaseSchemas,
  listServerDatabases,
  previewRelationRows,
  type CatalogColumn,
  type CatalogDatabase,
  type CatalogRelationDetail,
  type CatalogRelationSummary,
  type CatalogSchema,
  type PreviewFilterOperator,
} from "./api";

export function CatalogExplorerPage({ server }: { server: ManagedServer }) {
  const { databaseId, relationOid } = useParams();
  const [searchParams, setSearchParams] = useSearchParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { setSqlDraft, setTicketSeed } = useWorkspaceDrafts();
  const base = serverPath(server.id);

  // Tree visibility & filter controls
  const [treeFilter, setTreeFilter] = useState("");
  const [showTemplates, setShowTemplates] = useState(false);
  const [showSystemSchemas, setShowSystemSchemas] = useState(false);
  const [treeWidth, setTreeWidth] = useState(296);
  const splitLayoutRef = useRef<HTMLDivElement | null>(null);

  function startTreeResize(event: ReactMouseEvent) {
    event.preventDefault();
    const startX = event.clientX;
    const startWidth = treeWidth;
    let latestWidth = startWidth;

    function onMove(moveEvent: MouseEvent) {
      latestWidth = Math.min(520, Math.max(230, startWidth + (moveEvent.clientX - startX)));
      splitLayoutRef.current?.style.setProperty("--tree-w", `${latestWidth}px`);
    }
    function onUp() {
      window.removeEventListener("mousemove", onMove);
      window.removeEventListener("mouseup", onUp);
      setTreeWidth(latestWidth);
    }
    window.addEventListener("mousemove", onMove);
    window.addEventListener("mouseup", onUp);
  }

  // 1. Live Databases + Roles list for this Server
  const dbsQueryKey = ["catalog", server.id, "databases"] as const;
  const dbsQuery = useQuery({
    queryKey: dbsQueryKey,
    queryFn: ({ signal }) => listServerDatabases(server.id, signal),
    staleTime: 10_000,
  });

  const allDatabases = dbsQuery.data?.databases ?? [];
  const roleNames = useMemo(() => {
    const list = dbsQuery.data?.roleNames ?? [];
    return list.includes(server.adminUsername) ? list : [server.adminUsername, ...list];
  }, [dbsQuery.data?.roleNames, server.adminUsername]);

  const visibleDatabases = useMemo(
    () => allDatabases.filter((db) => showTemplates || !db.isTemplate),
    [allDatabases, showTemplates],
  );

  const activeDb: CatalogDatabase | undefined = databaseId
    ? allDatabases.find((d) => d.id === databaseId)
    : undefined;

  // Expanded tree node states
  const [expandedDbs, setExpandedDbs] = useState<Record<string, boolean>>({});
  const [expandedSchemas, setExpandedSchemas] = useState<Record<string, boolean>>({});
  const [autoExpandedInitial, setAutoExpandedInitial] = useState(false);

  useEffect(() => {
    setAutoExpandedInitial(false);
    setExpandedDbs({});
    setExpandedSchemas({});
  }, [server.id]);

  useEffect(() => {
    if (!autoExpandedInitial && allDatabases.length > 0) {
      const targetId =
        databaseId ??
        allDatabases.find((d) => d.name === server.maintenanceDatabase && d.connectable)?.id ??
        allDatabases.find((d) => !d.isTemplate && d.connectable)?.id ??
        allDatabases.find((d) => d.connectable)?.id;
      if (targetId) {
        setExpandedDbs((prev) => ({ ...prev, [targetId]: true }));
      }
      setAutoExpandedInitial(true);
    }
  }, [autoExpandedInitial, allDatabases, databaseId, server.maintenanceDatabase]);

  useEffect(() => {
    if (activeDb?.connectable) {
      setExpandedDbs((prev) => (prev[activeDb.id] ? prev : { ...prev, [activeDb.id]: true }));
    }
  }, [activeDb]);

  // Load objects for expanded databases and the selected database inspector.
  const query = treeFilter.trim().toLowerCase();
  const connectableDbs = useMemo(
    () => allDatabases.filter((db) => db.connectable && (
      db.id === activeDb?.id || (expandedDbs[db.id] && (showTemplates || !db.isTemplate))
    )),
    [allDatabases, activeDb?.id, expandedDbs, showTemplates],
  );

  const schemaQueries = useQueries({
    queries: connectableDbs.map((db) => ({
      queryKey: ["catalog", server.id, "db", db.id, "schemas"] as const,
      queryFn: ({ signal }: { signal: AbortSignal }) => listDatabaseSchemas(server.id, db.id, signal),
      staleTime: 10_000,
    })),
  });

  const relationQueries = useQueries({
    queries: connectableDbs.map((db) => ({
      queryKey: ["catalog", server.id, "db", db.id, "relations"] as const,
      queryFn: ({ signal }: { signal: AbortSignal }) => listDatabaseRelations(server.id, db.id, signal),
      staleTime: 10_000,
    })),
  });

  const schemasByDb = useMemo(() => {
    const map: Record<string, CatalogSchema[]> = {};
    connectableDbs.forEach((db, idx) => {
      const schemas = schemaQueries[idx]?.data;
      if (schemas) map[db.id] = schemas;
    });
    return map;
  }, [connectableDbs, schemaQueries]);

  const relationsByDb = useMemo(() => {
    const map: Record<string, CatalogRelationSummary[]> = {};
    connectableDbs.forEach((db, idx) => {
      const relations = relationQueries[idx]?.data;
      if (relations) map[db.id] = relations;
    });
    return map;
  }, [connectableDbs, relationQueries]);

  const allLoadedRelations = useMemo(
    () => Object.values(relationsByDb).flat(),
    [relationsByDb],
  );

  // 3. Selected Relation Structure Detail
  const relationDetailQuery = useQuery({
    queryKey: ["catalog", server.id, "db", databaseId, "relation", relationOid] as const,
    queryFn: ({ signal }) => getRelationDetail(server.id, databaseId!, relationOid!, signal),
    enabled: Boolean(activeDb?.connectable && databaseId && relationOid),
    staleTime: 10_000,
  });

  const selectedRelation: CatalogRelationDetail | undefined = relationDetailQuery.data;

  // Relation tab & data preview controls
  const activeTab = searchParams.get("tab") === "data" ? "data" : "structure";
  const [copiedNotice, setCopiedNotice] = useState("");
  const [filterCol, setFilterCol] = useState<string>("__all__");
  const [filterOp, setFilterOp] = useState<PreviewFilterOperator>("contains");
  const [filterVal, setFilterVal] = useState("");
  const [debouncedFilterVal, setDebouncedFilterVal] = useState("");
  const [sortCol, setSortCol] = useState<string>("__pk__");
  const [sortDir, setSortDir] = useState<"ASC" | "DESC">("ASC");
  const [pageSize, setPageSize] = useState<"50" | "100" | "200">("50");
  const [pageIndex, setPageIndex] = useState(0);
  const [expandedCell, setExpandedCell] = useState<{ title: string; content: string } | null>(null);
  const handleExpandPreviewCell = useCallback((title: string, content: string) => {
    setExpandedCell({ title, content });
  }, []);

  useEffect(() => {
    if (!filterVal) {
      setDebouncedFilterVal("");
      return;
    }
    const timer = window.setTimeout(() => setDebouncedFilterVal(filterVal), 250);
    return () => window.clearTimeout(timer);
  }, [filterVal]);

  // Reset column filter/sort/page when switching relation
  useEffect(() => {
    setFilterCol("__all__");
    setFilterVal("");
    setDebouncedFilterVal("");
    setSortCol("__pk__");
    setPageIndex(0);
  }, [relationOid, databaseId]);

  useEffect(() => {
    setPageIndex(0);
  }, [filterCol, filterOp, debouncedFilterVal, sortCol, sortDir, pageSize]);

  // 4. Live Parameterized READ ONLY Data Preview
  const numericLimit = Number(pageSize) || 50;
  const previewQuery = useQuery({
    queryKey: [
      "catalog",
      server.id,
      "db",
      databaseId,
      "relation",
      relationOid,
      "preview",
      { filterCol, filterOp, filterVal: debouncedFilterVal, sortCol, sortDir, limit: numericLimit, offset: pageIndex * numericLimit },
    ] as const,
    queryFn: ({ signal }) =>
      previewRelationRows(
        server.id,
        databaseId!,
        relationOid!,
        {
          filterColumn: filterCol,
          filterOperator: filterOp,
          filterValue: debouncedFilterVal,
          sortColumn: sortCol,
          sortDirection: sortDir,
          limit: numericLimit,
          offset: pageIndex * numericLimit,
        },
        signal,
      ),
    enabled: Boolean(activeTab === "data" && activeDb?.connectable && databaseId && relationOid),
  });

  // Create Database modal state
  const [dbModalOpen, setDbModalOpen] = useState(false);
  const [newDbName, setNewDbName] = useState("");
  const [newDbOwner, setNewDbOwner] = useState(server.adminUsername);
  const [creatingDb, setCreatingDb] = useState(false);
  const [dbError, setDbError] = useState("");

  // Create Schema modal state
  const [schemaModalDb, setSchemaModalDb] = useState<CatalogDatabase | null>(null);
  const [newSchemaName, setNewSchemaName] = useState("");
  const [newSchemaOwner, setNewSchemaOwner] = useState(server.adminUsername);
  const [creatingSchema, setCreatingSchema] = useState(false);
  const [schemaError, setSchemaError] = useState("");

  function isSchemaExpanded(dbId: string, schemaName: string, hasMatches: boolean) {
    if (query && hasMatches) return true;
    const key = `${dbId}:${schemaName}`;
    return expandedSchemas[key] ?? true;
  }

  function toggleDbExpand(dbId: string) {
    setExpandedDbs((prev) => ({ ...prev, [dbId]: !prev[dbId] }));
  }

  function toggleSchemaExpand(dbId: string, schemaName: string) {
    const key = `${dbId}:${schemaName}`;
    setExpandedSchemas((prev) => ({ ...prev, [key]: !(prev[key] ?? true) }));
  }

  function expandAll() {
    setExpandedDbs(Object.fromEntries(visibleDatabases.filter((db) => db.connectable).map((db) => [db.id, true])));
    setExpandedSchemas({});
  }

  function collapseAll() {
    setExpandedDbs({});
  }

  async function refreshAllCatalog() {
    await queryClient.invalidateQueries({ queryKey: ["catalog", server.id] });
  }

  async function handleCreateDatabase(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const trimmed = newDbName.trim();
    if (!trimmed) {
      setDbError("Enter a database name.");
      return;
    }
    setDbError("");
    setCreatingDb(true);
    try {
      const created = await createServerDatabase(server.id, {
        name: trimmed,
        owner: newDbOwner,
      });
      await queryClient.invalidateQueries({ queryKey: dbsQueryKey });
      setDbModalOpen(false);
      setNewDbName("");
      setExpandedDbs((prev) => ({ ...prev, [created.id]: true }));
      navigate(`${base}/databases/${created.id}`);
    } catch (cause) {
      setDbError(errorMessage(cause));
    } finally {
      setCreatingDb(false);
    }
  }

  async function handleCreateSchema(e: FormEvent) {
    e.preventDefault();
    const trimmed = newSchemaName.trim();
    if (!trimmed || !schemaModalDb) return;
    setSchemaError("");
    setCreatingSchema(true);
    try {
      await createDatabaseSchema(server.id, schemaModalDb.id, {
        name: trimmed,
        owner: newSchemaOwner,
      });
      const targetId = schemaModalDb.id;
      await queryClient.invalidateQueries({ queryKey: ["catalog", server.id, "db", targetId, "schemas"] });
      setExpandedDbs((prev) => ({ ...prev, [targetId]: true }));
      setExpandedSchemas((prev) => ({ ...prev, [`${targetId}:${trimmed}`]: true }));
      setNewSchemaName("");
      setSchemaModalDb(null);
      navigate(`${base}/databases/${targetId}`);
    } catch (cause) {
      setSchemaError(errorMessage(cause));
    } finally {
      setCreatingSchema(false);
    }
  }

  function quoteIdent(ident: string) {
    return /^[a-z_][a-z0-9_]*$/.test(ident) ? ident : `"${ident.replace(/"/g, '""')}"`;
  }

  function buildGeneratedSelect(rel: CatalogRelationDetail) {
    if (previewQuery.data?.generatedSql) {
      return previewQuery.data.generatedSql;
    }
    const qualified = `${quoteIdent(rel.schema)}.${quoteIdent(rel.name)}`;
    const pkCols = rel.columns.filter((c) => c.isPrimaryKey).map((c) => quoteIdent(c.name));
    let whereClause = "";
    if (filterCol !== "__all__") {
      const colIdent = quoteIdent(filterCol);
      if (filterOp === "is_null") {
        whereClause = `\n WHERE ${colIdent} IS NULL`;
      } else if (filterOp === "not_null") {
        whereClause = `\n WHERE ${colIdent} IS NOT NULL`;
      } else if (filterVal.trim()) {
        const escaped = filterVal.trim().replace(/'/g, "''");
        const opMap: Record<string, string> = { eq: "=", neq: "<>", gt: ">", gte: ">=", lt: "<", lte: "<=" };
        const sqlOp = opMap[filterOp];
        whereClause = sqlOp
          ? `\n WHERE ${colIdent} ${sqlOp} '${escaped}'`
          : `\n WHERE ${colIdent}::text ILIKE '%${escaped}%'`;
      }
    }

    const orderParts: string[] = [];
    if (sortCol !== "__pk__") {
      orderParts.push(`${quoteIdent(sortCol)} ${sortDir}`);
    }
    for (const pk of pkCols) {
      if (!orderParts.some((p) => p.startsWith(`${pk} `))) {
        orderParts.push(`${pk} ${sortCol === "__pk__" ? sortDir : "ASC"}`);
      }
    }
    const orderClause = orderParts.length > 0 ? `\n ORDER BY ${orderParts.join(", ")}` : "";
    return `SELECT *\n  FROM ${qualified}${whereClause}${orderClause}\n LIMIT ${pageSize};`;
  }

  function handleCopyQualified(rel: CatalogRelationDetail) {
    const qualified = `\"${rel.schema.replace(/\"/g, '\"\"')}\".\"${rel.name.replace(/\"/g, '\"\"')}\"`;
    void navigator.clipboard?.writeText(qualified);
    setCopiedNotice(`Copied ${qualified}`);
    window.setTimeout(() => setCopiedNotice(""), 1800);
  }

  function openRelationInSqlWorkbench(db: CatalogDatabase, rel: CatalogRelationDetail) {
    const sqlText = buildGeneratedSelect(rel);
    setSqlDraft({ serverId: server.id, databaseId: db.id, databaseName: db.name, sqlText });
    navigate(`${base}/sql`);
  }

  function openDatabaseInSqlWorkbench(db: CatalogDatabase) {
    setSqlDraft({
      serverId: server.id,
      databaseId: db.id,
      databaseName: db.name,
      sqlText: `-- Connected to ${server.name} / ${db.name}\nSELECT table_schema, table_name\n  FROM information_schema.tables\n WHERE table_schema NOT IN ('pg_catalog', 'information_schema')\n ORDER BY 1, 2;`,
    });
    navigate(`${base}/sql`);
  }

  function openDdlTicketForRelation(db: CatalogDatabase, rel: CatalogRelationDetail) {
    setTicketSeed({
      databaseId: db.id,
      kind: "DDL",
      title: `Alter ${rel.schema}.${rel.name}`,
      sqlText: `ALTER TABLE ${quoteIdent(rel.schema)}.${quoteIdent(rel.name)}\n  ADD COLUMN updated_at timestamptz DEFAULT now();`,
    });
    navigate(`${base}/tickets/new`);
  }

  function openDdlTicketForDatabase(db: CatalogDatabase, schemaName = "public") {
    setTicketSeed({
      databaseId: db.id,
      kind: "DDL",
      title: `Create table in ${db.name}.${schemaName}`,
      sqlText: `CREATE TABLE ${quoteIdent(schemaName)}.example_events (\n  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,\n  payload jsonb NOT NULL,\n  created_at timestamptz NOT NULL DEFAULT now()\n);`,
    });
    navigate(`${base}/tickets/new`);
  }

  const previewRows = previewQuery.data?.rows ?? [];
  const hasPrimaryKey = Boolean(selectedRelation?.columns.some((c) => c.isPrimaryKey));
  const safeDbIdent = newDbName.trim() ? `"${newDbName.trim().replace(/"/g, '""')}"` : '"app_db"';
  const safeDbOwner = `"${newDbOwner.replace(/"/g, '""')}"`;

  return (
    <section className="w-full min-w-0" aria-label="Database object explorer">
      {/* Top Breadcrumb & Quick Actions */}
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <Link to={`${base}/databases`} className={!activeDb ? "font-bold text-foreground" : "text-link"}>
            Cluster Catalog
          </Link>
          {activeDb && (
            <>
              <span className="text-muted-foreground">/</span>
              <Link
                to={`${base}/databases/${activeDb.id}`}
                className={
                  !relationOid
                    ? "font-mono font-bold text-foreground"
                    : "font-mono font-semibold text-primary hover:underline"
                }
              >
                {activeDb.name}
              </Link>
            </>
          )}
          {activeDb && selectedRelation && (
            <>
              <span className="text-muted-foreground">/</span>
              <span className="font-mono font-bold text-foreground">
                {selectedRelation.schema}.{selectedRelation.name}
              </span>
              <Badge variant="mono">{selectedRelation.kind.toUpperCase()}</Badge>
            </>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            onClick={() => void refreshAllCatalog()}
            disabled={dbsQuery.isFetching}
          >
            {dbsQuery.isFetching ? "Refreshing…" : "Refresh"}
          </Button>
          <Button
            type="button"
            variant="outline"
            size="sm"
            onClick={() => {
              setDbError("");
              setDbModalOpen(true);
            }}
          >
            + New database
          </Button>
          {activeDb && activeDb.connectable && (
            <Button
              type="button"
              variant="outline"
              size="sm"
              onClick={() => {
                setSchemaError("");
                setSchemaModalDb(activeDb);
              }}
            >
              + New schema
            </Button>
          )}
          {activeDb && selectedRelation ? (
            <>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => openRelationInSqlWorkbench(activeDb, selectedRelation)}
              >
                Open in SQL workbench
              </Button>
              <Button
                type="button"
                size="sm"
                onClick={() => openDdlTicketForRelation(activeDb, selectedRelation)}
              >
                Change via ticket
              </Button>
            </>
          ) : activeDb && activeDb.connectable ? (
            <>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => openDatabaseInSqlWorkbench(activeDb)}
              >
                Query database
              </Button>
              <Button type="button" size="sm" onClick={() => openDdlTicketForDatabase(activeDb)}>
                DDL ticket
              </Button>
            </>
          ) : null}
        </div>
      </div>

      {dbsQuery.isError && (
        <div
          className="mb-4 rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-4 py-3 text-xs text-[#812231]"
          role="alert"
        >
          {errorMessage(dbsQuery.error)}
        </div>
      )}

      {/* Main Split Workspace: Left Multi-Level Object Tree (resizable) + Right Context View */}
      <div
        ref={splitLayoutRef}
        className="grid items-start gap-4 lg:grid-cols-[var(--tree-w)_1fr]"
        style={{ "--tree-w": `${treeWidth}px` } as CSSProperties}
      >
        {/* =================================================================== */}
        {/* LEFT PANE: Multi-level Object Tree (Server -> Database -> Schema -> Table/View) */}
        {/* =================================================================== */}
        <aside
          className="relative rounded-lg border border-border bg-card lg:sticky lg:top-[116px]"
          aria-label="Cluster object tree"
        >
          <div
            role="separator"
            aria-orientation="vertical"
            aria-label="Resize object tree"
            onMouseDown={startTreeResize}
            title="Drag to resize object tree"
            className="absolute top-2 -right-2.5 bottom-2 hidden w-2 cursor-col-resize rounded hover:bg-primary/20 lg:block"
          />
          {/* Tree Header & Search */}
          <div className="border-b border-border p-3">
            <div className="mb-2 flex items-center justify-between gap-2">
              <span className="text-xs font-semibold text-muted-foreground">Object Explorer</span>
              <div className="flex items-center gap-1.5 text-[11px]">
                <button type="button" onClick={expandAll} className="text-primary hover:underline">
                  Expand all
                </button>
                <span className="text-muted-foreground">·</span>
                <button type="button" onClick={collapseAll} className="text-primary hover:underline">
                  Collapse
                </button>
              </div>
            </div>

            <Input
              value={treeFilter}
              onChange={(e) => setTreeFilter(e.target.value)}
              placeholder="Search databases and expanded objects…"
              className="h-8 bg-[#fcfcfa] font-mono text-xs"
              aria-label="Search databases and expanded objects"
            />

            <div className="mt-2.5 flex flex-wrap items-center gap-x-3.5 gap-y-1.5">
              <Label htmlFor="tree-sys-schemas" className="cursor-pointer text-[11px] text-muted-foreground">
                <Checkbox
                  id="tree-sys-schemas"
                  checked={showSystemSchemas}
                  onCheckedChange={(c) => setShowSystemSchemas(Boolean(c))}
                />
                System schemas
              </Label>
              <Label htmlFor="tree-templates" className="cursor-pointer text-[11px] text-muted-foreground">
                <Checkbox
                  id="tree-templates"
                  checked={showTemplates}
                  onCheckedChange={(c) => setShowTemplates(Boolean(c))}
                />
                Templates
              </Label>
            </div>
          </div>

          {/* Hierarchical Tree Body */}
          <div className="max-h-[calc(100svh-245px)] overflow-y-auto p-2 text-xs" role="tree">
            {dbsQuery.isLoading ? (
              <p className="px-2 py-4 text-xs text-muted-foreground">Discovering cluster databases…</p>
            ) : (
              visibleDatabases.map((db) => {
                const allDbRels = relationsByDb[db.id] ?? [];
                const rawDbSchemas = schemasByDb[db.id] ?? [];
                const dbSchemas = rawDbSchemas.filter((s) => showSystemSchemas || !s.isSystem);

                const matchingRelsInDb = query
                  ? allDbRels.filter(
                      (r) =>
                        r.name.toLowerCase().includes(query) ||
                        r.schema.toLowerCase().includes(query) ||
                        `${r.schema}.${r.name}`.toLowerCase().includes(query) ||
                        db.name.toLowerCase().includes(query),
                    )
                  : allDbRels;

                const dbMatchesQuery =
                  !query ||
                  db.name.toLowerCase().includes(query) ||
                  dbSchemas.some((s) => s.name.toLowerCase().includes(query)) ||
                  matchingRelsInDb.length > 0;

                if (!dbMatchesQuery) return null;

                const isDbOpen = Boolean(expandedDbs[db.id] || (query && db.id === activeDb?.id));
                const dbIndex = connectableDbs.findIndex((candidate) => candidate.id === db.id);
                const schemaQuery = schemaQueries[dbIndex];
                const relationQuery = relationQueries[dbIndex];
                const isDbSelected = activeDb?.id === db.id && !relationOid;

                return (
                  <div key={db.id} className="mb-1 last:mb-0" role="treeitem" aria-expanded={isDbOpen}>
                    {/* Level 1: Database Row */}
                    <div
                      className={`group flex items-center justify-between gap-1 rounded-md px-1.5 py-1.5 ${
                        isDbSelected ? "bg-accent text-primary" : "hover:bg-muted/65"
                      }`}
                    >
                      <div className="flex min-w-0 flex-1 items-center gap-1">
                        {db.connectable ? (
                          <button
                            type="button"
                            onClick={() => toggleDbExpand(db.id)}
                            aria-label={`${isDbOpen ? "Collapse" : "Expand"} database ${db.name}`}
                            className="flex size-5 shrink-0 items-center justify-center rounded text-muted-foreground hover:bg-muted hover:text-foreground"
                          >
                            <ChevronIcon open={isDbOpen} />
                          </button>
                        ) : (
                          <span className="size-5 shrink-0" />
                        )}

                        {db.connectable ? (
                          <button
                            type="button"
                            onClick={() => {
                              setExpandedDbs((prev) => ({ ...prev, [db.id]: true }));
                              navigate(`${base}/databases/${db.id}`);
                            }}
                            className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
                          >
                            <DbIcon />
                            <span className={`truncate font-mono ${isDbSelected ? "font-bold" : "font-semibold"}`}>
                              {db.name}
                            </span>
                          </button>
                        ) : (
                          <span
                            className="flex min-w-0 flex-1 items-center gap-1.5 text-muted-foreground"
                            title={db.restrictedReason}
                          >
                            <DbIcon />
                            <span className="truncate font-mono">{db.name}</span>
                          </span>
                        )}
                      </div>

                      <div className="flex shrink-0 items-center gap-1">
                        {db.isTemplate ? (
                          <span className="rounded bg-muted px-1 font-mono text-[10px] text-muted-foreground">
                            tpl
                          </span>
                        ) : (
                          <span className="font-mono text-[10px] text-muted-foreground">{db.sizeLabel}</span>
                        )}
                        {db.connectable && (
                          <button
                            type="button"
                            title={`New schema in ${db.name}`}
                            onClick={() => {
                              setSchemaError("");
                              setSchemaModalDb(db);
                            }}
                            className="hidden size-5 items-center justify-center rounded text-muted-foreground hover:bg-card hover:text-primary group-hover:inline-flex"
                          >
                            +
                          </button>
                        )}
                      </div>
                    </div>

                    {/* Level 2: Schemas inside Database */}
                    {db.connectable && isDbOpen && (
                      <div className="ml-3.5 border-l border-border pl-2 pt-0.5">
                        {(schemaQuery?.isPending || relationQuery?.isPending) && (
                          <p role="status" className="px-2 py-1 text-muted-foreground">Loading database objects…</p>
                        )}
                        {(schemaQuery?.isError || relationQuery?.isError) && (
                          <button type="button" className="px-2 py-1 text-destructive hover:underline"
                            onClick={() => {
                              void schemaQuery?.refetch();
                              void relationQuery?.refetch();
                            }}>
                            Retry loading database objects
                          </button>
                        )}
                        {dbSchemas.map((schema) => {
                          const schemaRels = (query ? matchingRelsInDb : allDbRels).filter(
                            (r) => r.schema === schema.name,
                          );
                          if (
                            query &&
                            schemaRels.length === 0 &&
                            !schema.name.toLowerCase().includes(query) &&
                            !db.name.toLowerCase().includes(query)
                          ) {
                            return null;
                          }

                          const schemaOpen = isSchemaExpanded(db.id, schema.name, schemaRels.length > 0);
                          const tables = schemaRels.filter((r) => r.kind === "table");
                          const views = schemaRels.filter((r) => r.kind === "view");

                          return (
                            <div key={schema.name} className="mt-0.5">
                              <button
                                type="button"
                                onClick={() => toggleSchemaExpand(db.id, schema.name)}
                                className="flex w-full items-center justify-between gap-1.5 rounded px-1.5 py-1 text-left text-muted-foreground hover:bg-muted/55 hover:text-foreground"
                              >
                                <span className="flex min-w-0 items-center gap-1.5">
                                  <ChevronIcon open={schemaOpen} />
                                  <SchemaIcon />
                                  <span className="truncate font-mono font-medium text-foreground">{schema.name}</span>
                                  {schema.isSystem && (
                                    <span className="rounded bg-muted px-1 text-[9px] uppercase">sys</span>
                                  )}
                                </span>
                                <span className="shrink-0 font-mono text-[10px]">{schemaRels.length}</span>
                              </button>

                              {/* Level 3: Tables & Views inside Schema */}
                              {schemaOpen && (
                                <div className="ml-3.5 border-l border-border/70 pl-2">
                                  {schemaRels.length === 0 ? (
                                    <p className="px-2 py-1 text-[11px] text-muted-foreground/70">Empty schema</p>
                                  ) : (
                                    <ul className="grid gap-0.5 py-0.5">
                                      {[...tables, ...views].map((rel) => {
                                        const isSelected = String(rel.oid) === relationOid && activeDb?.id === db.id;
                                        return (
                                          <li key={rel.oid}>
                                            <Link
                                              to={`${base}/databases/${db.id}/relations/${rel.oid}?tab=${activeTab}`}
                                              className={`flex items-center justify-between gap-1.5 rounded px-2 py-1 ${
                                                isSelected
                                                  ? "bg-accent font-semibold text-primary"
                                                  : "text-foreground hover:bg-muted/60"
                                              }`}
                                            >
                                              <span className="flex min-w-0 items-center gap-1.5">
                                                {rel.kind === "view" ? <ViewIcon /> : <TableIcon />}
                                                <span className="truncate font-mono">{rel.name}</span>
                                              </span>
                                              <span className="shrink-0 font-mono text-[10px] text-muted-foreground">
                                                {rel.kind === "view" ? "view" : `${rel.columnCount}c`}
                                              </span>
                                            </Link>
                                          </li>
                                        );
                                      })}
                                    </ul>
                                  )}
                                </div>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    )}
                  </div>
                );
              })
            )}
          </div>
        </aside>

        {/* =================================================================== */}
        {/* RIGHT PANE: Context-aware Detail Inspector */}
        {/* =================================================================== */}
        <div className="min-w-0">
          {relationOid && activeDb ? (
            relationDetailQuery.isLoading ? (
              <div className="rounded-lg border border-border bg-card p-6 text-sm text-muted-foreground">
                Loading relation metadata…
              </div>
            ) : relationDetailQuery.isError || !selectedRelation ? (
              <div className="rounded-lg border border-border bg-card p-6">
                <h1 className="text-lg font-bold">Object unavailable</h1>
                <p className="mt-1.5 text-sm text-muted-foreground">
                  {relationDetailQuery.isError
                    ? errorMessage(relationDetailQuery.error)
                    : "This table or view may have been dropped or you lack privileges to inspect it."}
                </p>
                <div className="mt-4">
                  <Button render={<Link to={`${base}/databases/${activeDb.id}`} />} variant="outline" size="sm">
                    Back to {activeDb.name}
                  </Button>
                </div>
              </div>
            ) : (
              <div className="rounded-lg border border-border bg-card p-5">
                {/* Relation Header */}
                <div className="mb-4 flex flex-wrap items-start justify-between gap-3 border-b border-border pb-4">
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <h1 className="font-mono text-xl font-bold">
                        {selectedRelation.schema}.{selectedRelation.name}
                      </h1>
                      <Badge variant="default">{selectedRelation.kind === "view" ? "View" : "Table"}</Badge>
                      <Badge variant="mono">OID {selectedRelation.oid}</Badge>
                    </div>
                    <p className="mt-1 text-xs text-muted-foreground">
                      Database: <span className="font-mono font-semibold text-foreground">{activeDb.name}</span> ·
                      Owner: <span className="font-mono">{selectedRelation.owner}</span> · Size:{" "}
                      <span className="font-mono">{selectedRelation.sizeLabel}</span>
                      {selectedRelation.kind === "table" && (
                        <>
                          {" "}
                          · Est. rows:{" "}
                          <span className="font-mono">~{selectedRelation.estimatedRows.toLocaleString()}</span>
                        </>
                      )}
                    </p>
                  </div>
                  <div className="flex items-center gap-2">
                    {copiedNotice && <span className="text-xs font-medium text-[#1b6539]">{copiedNotice}</span>}
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => handleCopyQualified(selectedRelation)}
                    >
                      Copy identifier
                    </Button>
                  </div>
                </div>

                <Tabs
                  value={activeTab}
                  onValueChange={(val) => {
                    setSearchParams({ tab: String(val) });
                  }}
                >
                  <TabsList>
                    <TabsTrigger value="structure">Structure ({selectedRelation.columns.length} columns)</TabsTrigger>
                    <TabsTrigger value="data">Data preview</TabsTrigger>
                  </TabsList>

                  {/* TAB 1: STRUCTURE */}
                  <TabsContent value="structure" className="grid gap-6">
                    <div>
                      <h2 className="mb-2.5 text-sm font-semibold">Columns</h2>
                      <div className="overflow-x-auto rounded-md border border-border">
                        <table className="w-full border-collapse text-left text-xs">
                          <thead>
                            <tr className="border-b border-border bg-[#fbfbf9] text-muted-foreground">
                              <th className="px-3 py-2.5">#</th>
                              <th className="px-3 py-2.5">Column</th>
                              <th className="px-3 py-2.5">Data type</th>
                              <th className="px-3 py-2.5">Nullable</th>
                              <th className="px-3 py-2.5">Default</th>
                              <th className="px-3 py-2.5">Comment</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-border">
                            {selectedRelation.columns.map((col) => (
                              <tr key={col.ordinal} className="hover:bg-accent/30">
                                <td className="px-3 py-2.5 font-mono text-muted-foreground">{col.ordinal}</td>
                                <td className="px-3 py-2.5 font-mono font-semibold">
                                  {col.name}
                                  {col.isPrimaryKey && (
                                    <Badge variant="default" className="ml-2">
                                      PK
                                    </Badge>
                                  )}
                                </td>
                                <td className="px-3 py-2.5 font-mono text-primary">{col.type}</td>
                                <td className="px-3 py-2.5 font-mono">
                                  {col.nullable ? (
                                    <span className="text-muted-foreground">NULL</span>
                                  ) : (
                                    <span className="font-semibold">NOT NULL</span>
                                  )}
                                </td>
                                <td className="px-3 py-2.5 font-mono text-muted-foreground">
                                  {col.defaultValue || "—"}
                                </td>
                                <td className="px-3 py-2.5 text-muted-foreground">{col.comment || "—"}</td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </div>

                    {selectedRelation.constraints.length > 0 && (
                      <div>
                        <h2 className="mb-2.5 text-sm font-semibold">Constraints &amp; foreign keys</h2>
                        <ul className="grid gap-2 text-xs">
                          {selectedRelation.constraints.map((c) => (
                            <li
                              key={c.name}
                              className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-[#fbfbf9] px-3.5 py-2.5"
                            >
                              <div className="min-w-0">
                                <div className="flex flex-wrap items-center gap-2">
                                  <span className="font-mono font-semibold">{c.name}</span>
                                  <Badge variant="mono">{c.kind}</Badge>
                                </div>
                                <p className="mt-1 font-mono text-muted-foreground wrap-anywhere">{c.definition}</p>
                              </div>
                              {Boolean(c.referencedRelationOid) && (
                                <Button
                                  render={
                                    <Link
                                      to={`${base}/databases/${activeDb.id}/relations/${c.referencedRelationOid}?tab=structure`}
                                    />
                                  }
                                  variant="outline"
                                  size="xs"
                                >
                                  Jump to {c.referencedLabel}
                                </Button>
                              )}
                            </li>
                          ))}
                        </ul>
                      </div>
                    )}

                    {selectedRelation.indexes.length > 0 && (
                      <div>
                        <h2 className="mb-2.5 text-sm font-semibold">Indexes</h2>
                        <ul className="grid gap-2 text-xs">
                          {selectedRelation.indexes.map((idx) => (
                            <li key={idx.name} className="rounded-md border border-border bg-[#fbfbf9] px-3.5 py-2.5">
                              <div className="flex items-center gap-2">
                                <span className="font-mono font-semibold">{idx.name}</span>
                                <Badge variant="mono">{idx.method}</Badge>
                                {idx.unique && <Badge variant="ok">UNIQUE</Badge>}
                              </div>
                              <p className="mt-1 font-mono text-muted-foreground wrap-anywhere">{idx.definition}</p>
                            </li>
                          ))}
                        </ul>
                      </div>
                    )}

                    {selectedRelation.viewDefinition && (
                      <div>
                        <h2 className="mb-2.5 text-sm font-semibold">View definition</h2>
                        <pre className="overflow-x-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-xs leading-relaxed">
                          {selectedRelation.viewDefinition}
                        </pre>
                      </div>
                    )}
                  </TabsContent>

                  {/* TAB 2: DATA PREVIEW */}
                  <TabsContent value="data" className="grid gap-4">
                    {!server.queryConnectionEnabled && (
                      <div className="rounded-md border border-[#d9c99e] bg-[#fdf9ec] px-3.5 py-2.5 text-xs text-[#6e5314]">
                        No dedicated query role is configured on this server. Configure a read-only query role in{" "}
                        <Link to={`${base}/settings`} className="font-semibold underline">
                          Server Settings
                        </Link>{" "}
                        to isolate data browsing from the admin pool.
                      </div>
                    )}

                    {!hasPrimaryKey && (
                      <div className="rounded-md border border-border bg-muted/50 px-3.5 py-2 text-xs text-muted-foreground">
                        This relation has no primary key. Pagination across large batches may repeat or skip rows if
                        concurrent writes occur.
                      </div>
                    )}

                    {/* Filter & Sort Toolbar */}
                    <div className="flex flex-wrap items-center gap-2 rounded-md border border-border bg-[#fbfbf9] p-2.5 text-xs">
                      <span className="font-semibold text-muted-foreground">Filter:</span>
                      <Select
                        value={filterCol}
                        onValueChange={(v) => {
                          if (v) setFilterCol(v);
                        }}
                      >
                        <SelectTrigger className="h-7 w-36 bg-card font-mono text-xs" aria-label="Filter column">
                          <SelectValue>
                            {(val: string | null) => (!val || val === "__all__" ? "All columns" : val)}
                          </SelectValue>
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="__all__">All columns</SelectItem>
                          {selectedRelation.columns.map((c) => (
                            <SelectItem key={c.name} value={c.name}>
                              <span className="font-mono">{c.name}</span>
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>

                      {filterCol !== "__all__" && (
                        <>
                          <Select
                            value={filterOp}
                            onValueChange={(v) => {
                              if (v) setFilterOp(v as typeof filterOp);
                            }}
                          >
                            <SelectTrigger className="h-7 w-28 bg-card font-mono text-xs" aria-label="Filter operator">
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value="contains">ILIKE %…%</SelectItem>
                              <SelectItem value="eq">= equals</SelectItem>
                              <SelectItem value="neq">&lt;&gt; not eq</SelectItem>
                              <SelectItem value="gt">&gt; greater</SelectItem>
                              <SelectItem value="gte">&gt;= at least</SelectItem>
                              <SelectItem value="lt">&lt; less</SelectItem>
                              <SelectItem value="lte">&lt;= at most</SelectItem>
                              <SelectItem value="is_null">IS NULL</SelectItem>
                              <SelectItem value="not_null">IS NOT NULL</SelectItem>
                            </SelectContent>
                          </Select>

                          {filterOp !== "is_null" && filterOp !== "not_null" && (
                            <Input
                              value={filterVal}
                              onChange={(e) => setFilterVal(e.target.value)}
                              placeholder="Parameter value…"
                              className="h-7 w-40 bg-card font-mono text-xs"
                            />
                          )}
                        </>
                      )}

                      <span className="ml-auto font-semibold text-muted-foreground">Sort:</span>
                      <Select
                        value={sortCol}
                        onValueChange={(v) => {
                          if (v) setSortCol(v);
                        }}
                      >
                        <SelectTrigger className="h-7 w-36 bg-card font-mono text-xs" aria-label="Sort column">
                          <SelectValue>
                            {(val: string | null) => (!val || val === "__pk__" ? "Primary key" : val)}
                          </SelectValue>
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="__pk__">Primary key</SelectItem>
                          {selectedRelation.columns.map((c) => (
                            <SelectItem key={c.name} value={c.name}>
                              <span className="font-mono">{c.name}</span>
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>

                      <Button
                        type="button"
                        variant="outline"
                        size="xs"
                        onClick={() => setSortDir((d) => (d === "ASC" ? "DESC" : "ASC"))}
                        className="font-mono"
                      >
                        {sortDir}
                      </Button>

                      <Select
                        value={pageSize}
                        onValueChange={(v) => {
                          if (v) setPageSize(v as typeof pageSize);
                        }}
                      >
                        <SelectTrigger className="h-7 w-24 bg-card font-mono text-xs" aria-label="Batch size">
                          <SelectValue>{(v: string | null) => `${v ?? "50"} rows`}</SelectValue>
                        </SelectTrigger>
                        <SelectContent>
                          <SelectItem value="50">50 rows</SelectItem>
                          <SelectItem value="100">100 rows</SelectItem>
                          <SelectItem value="200">200 rows</SelectItem>
                        </SelectContent>
                      </Select>
                    </div>

                    {previewQuery.isError && (
                      <div
                        className="rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-3.5 py-2.5 text-xs text-[#812231]"
                        role="alert"
                      >
                        {errorMessage(previewQuery.error)}
                      </div>
                    )}

                    {/* Data Grid */}
                    <PreviewDataGrid
                      columns={selectedRelation.columns}
                      rows={previewRows}
                      isLoading={previewQuery.isLoading}
                      onExpandCell={handleExpandPreviewCell}
                    />

                    <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
                      <span>
                        Showing {previewRows.length} row(s)
                        {pageIndex > 0 ? ` (offset ${pageIndex * numericLimit})` : ""}
                        {previewQuery.data
                          ? ` · role="${previewQuery.data.executedRole}" · ${previewQuery.data.durationMs} ms`
                          : ""}{" "}
                        · <code className="font-mono">READ ONLY</code> transaction
                      </span>
                      <div className="flex items-center gap-2">
                        {pageIndex > 0 && (
                          <Button
                            type="button"
                            variant="outline"
                            size="xs"
                            onClick={() => setPageIndex((p) => Math.max(0, p - 1))}
                          >
                            Previous
                          </Button>
                        )}
                        {previewQuery.data?.hasMore && (
                          <Button
                            type="button"
                            variant="outline"
                            size="xs"
                            onClick={() => setPageIndex((p) => p + 1)}
                          >
                            Next batch
                          </Button>
                        )}
                        <Button
                          type="button"
                          variant="outline"
                          size="xs"
                          onClick={() => openRelationInSqlWorkbench(activeDb, selectedRelation)}
                        >
                          Edit generated SELECT in SQL workbench
                        </Button>
                      </div>
                    </div>
                  </TabsContent>
                </Tabs>
              </div>
            )
          ) : databaseId && !dbsQuery.isLoading && !activeDb ? (
            <div className="rounded-lg border border-border bg-card p-6">
              <h1 className="text-lg font-bold">Database not found</h1>
              <p className="mt-1 text-sm text-muted-foreground">
                The requested database does not exist on <strong>{server.name}</strong> or was dropped.
              </p>
              <div className="mt-4">
                <Button render={<Link to={`${base}/databases`} />} variant="outline" size="sm">
                  Back to Cluster Catalog
                </Button>
              </div>
            </div>
          ) : activeDb ? (
            /* STATE 2: Database-level Inspector */
            <DatabaseOverviewPanel
              base={base}
              db={activeDb}
              schemas={schemasByDb[activeDb.id] ?? []}
              relations={relationsByDb[activeDb.id] ?? []}
              showSystemSchemas={showSystemSchemas}
              onNewSchema={() => {
                setSchemaError("");
                setSchemaModalDb(activeDb);
              }}
              onNewTable={(schemaName) => openDdlTicketForDatabase(activeDb, schemaName)}
            />
          ) : (
            /* STATE 3: Cluster-level Inspector (/databases root) */
            <ClusterCatalogPanel
              base={base}
              serverName={server.name}
              databases={visibleDatabases}
              schemasByDb={schemasByDb}
              relations={allLoadedRelations}
              onNewDatabase={() => {
                setDbError("");
                setDbModalOpen(true);
              }}
              onNewSchema={(db) => {
                setSchemaError("");
                setSchemaModalDb(db);
              }}
            />
          )}
        </div>
      </div>

      {/* Create Database Modal */}
      <Dialog open={dbModalOpen} onOpenChange={setDbModalOpen}>
        <DialogContent>
          <div>
            <DialogTitle>Create database</DialogTitle>
            <DialogDescription className="mt-1">
              Runs as a dedicated non-transactional admin action on <strong>{server.name}</strong>.
            </DialogDescription>
          </div>
          <form onSubmit={(e) => void handleCreateDatabase(e)} className="grid gap-4">
            <div className="field">
              <Label htmlFor="new-db-name">Database name</Label>
              <Input
                id="new-db-name"
                value={newDbName}
                onChange={(e) => setNewDbName(e.target.value)}
                placeholder="billing_ledger"
                className="font-mono"
                maxLength={63}
                required
              />
            </div>
            <div className="field">
              <Label htmlFor="new-db-owner">Owner role</Label>
              <Select
                value={newDbOwner}
                onValueChange={(val) => {
                  if (val) setNewDbOwner(val);
                }}
              >
                <SelectTrigger id="new-db-owner">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {roleNames.map((roleName) => (
                    <SelectItem key={roleName} value={roleName}>
                      <span className="font-mono">{roleName}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            <div className="rounded-md border border-border bg-[#fbfbf9] p-3 text-xs">
              <p className="font-semibold text-muted-foreground">SQL preview (target: {server.name})</p>
              <pre className="mt-1.5 overflow-x-auto font-mono text-foreground">
                {`CREATE DATABASE ${safeDbIdent} OWNER ${safeDbOwner} ENCODING 'UTF8';`}
              </pre>
            </div>
            {dbError && (
              <p
                className="rounded-r border-l-[3px] border-destructive bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]"
                role="alert"
              >
                {dbError}
              </p>
            )}
            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
              <Button type="submit" disabled={creatingDb}>
                {creatingDb ? "Creating…" : "Create database"}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* Create Schema Dialog */}
      <Dialog open={schemaModalDb !== null} onOpenChange={(open) => !open && setSchemaModalDb(null)}>
        <DialogContent>
          <div>
            <DialogTitle>Create schema in {schemaModalDb?.name}</DialogTitle>
            <DialogDescription className="mt-1">
              Creates a new namespace inside database <strong className="font-mono">{schemaModalDb?.name}</strong>.
            </DialogDescription>
          </div>
          <form onSubmit={(e) => void handleCreateSchema(e)} className="grid gap-4">
            <div className="field">
              <Label htmlFor="schema-name">Schema name</Label>
              <Input
                id="schema-name"
                value={newSchemaName}
                onChange={(e) => setNewSchemaName(e.target.value)}
                placeholder="analytics_staging"
                className="font-mono"
                maxLength={63}
                required
              />
            </div>
            <div className="field">
              <Label htmlFor="schema-owner">Owner role</Label>
              <Select
                value={newSchemaOwner}
                onValueChange={(v) => {
                  if (v) setNewSchemaOwner(v);
                }}
              >
                <SelectTrigger id="schema-owner">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {roleNames.map((roleName) => (
                    <SelectItem key={roleName} value={roleName}>
                      <span className="font-mono">{roleName}</span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
            {schemaError && (
              <p
                className="rounded-r border-l-[3px] border-destructive bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]"
                role="alert"
              >
                {schemaError}
              </p>
            )}
            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
              <Button type="submit" disabled={creatingSchema}>
                {creatingSchema ? "Creating…" : "Create schema"}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* Cell Inspector Dialog */}
      <Dialog open={expandedCell !== null} onOpenChange={(open) => !open && setExpandedCell(null)}>
        <DialogContent size="lg">
          <DialogTitle className="font-mono text-base">{expandedCell?.title}</DialogTitle>
          <pre className="max-h-80 overflow-auto rounded-md border border-border bg-[#fbfbf9] p-3.5 font-mono text-xs leading-relaxed">
            {expandedCell?.content}
          </pre>
          <div className="flex justify-end">
            <DialogClose render={<Button type="button" variant="outline" />}>Close</DialogClose>
          </div>
        </DialogContent>
      </Dialog>
    </section>
  );
}

/* ============================================================================
 * Right-Pane Inspector when a Database node is selected
 * ============================================================================ */
function DatabaseOverviewPanel({
  base,
  db,
  schemas: allSchemas,
  relations,
  showSystemSchemas,
  onNewSchema,
  onNewTable,
}: {
  base: string;
  db: CatalogDatabase;
  schemas: CatalogSchema[];
  relations: CatalogRelationSummary[];
  showSystemSchemas: boolean;
  onNewSchema: () => void;
  onNewTable: (schemaName: string) => void;
}) {
  const schemas = allSchemas.filter((s) => showSystemSchemas || !s.isSystem);
  const tableCount = relations.filter((r) => r.kind === "table").length;
  const viewCount = relations.filter((r) => r.kind === "view").length;

  return (
    <div className="grid gap-5 rounded-lg border border-border bg-card p-5">
      <div className="flex flex-wrap items-start justify-between gap-3 border-b border-border pb-4">
        <div>
          <div className="flex flex-wrap items-center gap-2">
            <h1 className="font-mono text-2xl font-bold">{db.name}</h1>
            <Badge variant={db.connectable ? "ok" : "warn"}>
              {db.connectable ? "Connectable" : "Restricted"}
            </Badge>
            <Badge variant="mono">OID {db.oid}</Badge>
          </div>
          <p className="mt-1 text-xs text-muted-foreground">
            Owner: <span className="font-mono text-foreground">{db.owner}</span> · Encoding:{" "}
            <span className="font-mono">{db.encoding}</span> · Size:{" "}
            <span className="font-mono">{db.sizeLabel}</span> · {schemas.length} schemas · {tableCount} tables ·{" "}
            {viewCount} views
          </p>
        </div>
      </div>

      {/* Schemas & their Relations */}
      <div className="grid gap-4">
        {schemas.map((schema) => {
          const schemaRels = relations.filter((r) => r.schema === schema.name);
          return (
            <section key={schema.name} className="rounded-lg border border-border bg-[#fbfbf9] p-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <SchemaIcon />
                  <h2 className="font-mono text-sm font-bold">{schema.name}</h2>
                  <span className="text-xs text-muted-foreground">owner: {schema.owner}</span>
                  {schema.isSystem && <Badge variant="neutral">System</Badge>}
                </div>
                {!schema.isSystem && (
                  <Button type="button" variant="ghost" size="xs" onClick={() => onNewTable(schema.name)}>
                    + Create table via ticket
                  </Button>
                )}
              </div>

              {schemaRels.length === 0 ? (
                <p className="mt-2.5 text-xs text-muted-foreground">
                  No tables or views in <code className="font-mono">{schema.name}</code>.
                </p>
              ) : (
                <div className="mt-3 overflow-x-auto rounded-md border border-border bg-card">
                  <table className="w-full border-collapse text-left text-xs">
                    <thead>
                      <tr className="border-b border-border bg-[#fbfbf9] text-muted-foreground">
                        <th className="px-3.5 py-2">Relation</th>
                        <th className="px-3 py-2">Kind</th>
                        <th className="px-3 py-2">Columns</th>
                        <th className="px-3 py-2">Est. rows</th>
                        <th className="px-3 py-2">Size</th>
                        <th className="px-3.5 py-2 text-right">Inspect</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {schemaRels.map((rel) => (
                        <tr key={rel.oid} className="hover:bg-accent/40">
                          <td className="px-3.5 py-2.5 font-mono font-semibold">
                            <Link
                              to={`${base}/databases/${db.id}/relations/${rel.oid}?tab=structure`}
                              className="text-primary hover:underline"
                            >
                              {rel.name}
                            </Link>
                          </td>
                          <td className="px-3 py-2.5">
                            <Badge variant="mono">{rel.kind}</Badge>
                          </td>
                          <td className="px-3 py-2.5 font-mono">{rel.columnCount}</td>
                          <td className="px-3 py-2.5 font-mono text-muted-foreground">
                            {rel.kind === "view" ? "—" : `~${rel.estimatedRows.toLocaleString()}`}
                          </td>
                          <td className="px-3 py-2.5 font-mono">{rel.sizeLabel}</td>
                          <td className="px-3.5 py-2.5 text-right">
                            <div className="inline-flex items-center gap-2">
                              <Link
                                to={`${base}/databases/${db.id}/relations/${rel.oid}?tab=structure`}
                                className="font-semibold text-primary hover:underline"
                              >
                                Structure
                              </Link>
                              <span className="text-muted-foreground">·</span>
                              <Link
                                to={`${base}/databases/${db.id}/relations/${rel.oid}?tab=data`}
                                className="font-semibold text-primary hover:underline"
                              >
                                Data
                              </Link>
                            </div>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          );
        })}
      </div>

      <div className="flex items-center justify-between border-t border-border pt-3 text-xs text-muted-foreground">
        <span>Select any table or view in the left tree to inspect columns, constraints, indexes, and live rows.</span>
        <Button type="button" variant="outline" size="xs" onClick={onNewSchema}>
          + Add schema
        </Button>
      </div>
    </div>
  );
}

/* ============================================================================
 * Right-Pane Inspector at Cluster Root (/databases)
 * ============================================================================ */
function ClusterCatalogPanel({
  base,
  serverName,
  databases,
  schemasByDb,
  relations,
  onNewDatabase,
  onNewSchema,
}: {
  base: string;
  serverName: string;
  databases: CatalogDatabase[];
  schemasByDb: Record<string, CatalogSchema[]>;
  relations: CatalogRelationSummary[];
  onNewDatabase: () => void;
  onNewSchema: (db: CatalogDatabase) => void;
}) {
  return (
    <div className="grid gap-5">
      {/* Database Cards with Quick Schema & Object Chips */}
      <div className="rounded-lg border border-border bg-card">
        <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border px-5 py-4">
          <div>
            <h1 className="text-lg font-bold">Databases on {serverName}</h1>
            <p className="text-xs text-muted-foreground">
              Expand a database in the object tree to load its schemas, tables, and views.
            </p>
          </div>
          <Button type="button" size="sm" onClick={onNewDatabase}>
            Create database
          </Button>
        </div>

        <ul className="divide-y divide-border">
          {databases.map((db) => {
            const userSchemas = (schemasByDb[db.id] ?? []).filter((s) => !s.isSystem);
            const dbRels = relations.filter(
              (r) =>
                r.databaseId === db.id &&
                r.schema !== "pg_catalog" &&
                r.schema !== "information_schema",
            );
            return (
              <li key={db.id} className="p-5">
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <DbIcon />
                      {db.connectable ? (
                        <Link
                          to={`${base}/databases/${db.id}`}
                          className="font-mono text-base font-bold text-primary hover:underline"
                        >
                          {db.name}
                        </Link>
                      ) : (
                        <span className="font-mono text-base font-bold text-muted-foreground">{db.name}</span>
                      )}
                      <Badge variant="mono">{db.sizeLabel}</Badge>
                      <Badge variant="mono">{db.encoding}</Badge>
                      {db.isTemplate && <Badge variant="neutral">Template</Badge>}
                      {!db.connectable && <Badge variant="warn">Restricted</Badge>}
                    </div>
                    <p className="mt-1 text-xs text-muted-foreground">
                      Owner: <span className="font-mono text-foreground">{db.owner}</span>
                      {schemasByDb[db.id] && ` · ${userSchemas.length} user schemas`}
                      {db.restrictedReason ? ` · ${db.restrictedReason}` : ""}
                    </p>
                  </div>

                  {db.connectable && (
                    <div className="flex items-center gap-2">
                      <Button type="button" variant="ghost" size="xs" onClick={() => onNewSchema(db)}>
                        + Schema
                      </Button>
                      <Button render={<Link to={`${base}/databases/${db.id}`} />} variant="outline" size="xs">
                        Open database
                      </Button>
                    </div>
                  )}
                </div>

                {db.connectable && dbRels.length > 0 && (
                  <div className="mt-3 flex flex-wrap items-center gap-1.5">
                    {dbRels.slice(0, 16).map((rel) => (
                      <Link
                        key={rel.oid}
                        to={`${base}/databases/${db.id}/relations/${rel.oid}?tab=structure`}
                        className="inline-flex items-center gap-1.5 rounded-md border border-border bg-[#fbfbf9] px-2.5 py-1 font-mono text-xs hover:border-primary/40 hover:bg-accent"
                      >
                        {rel.kind === "view" ? <ViewIcon /> : <TableIcon />}
                        <span>
                          <span className="text-muted-foreground">{rel.schema}.</span>
                          <span className="font-semibold text-foreground">{rel.name}</span>
                        </span>
                      </Link>
                    ))}
                    {dbRels.length > 16 && (
                      <Link
                        to={`${base}/databases/${db.id}`}
                        className="inline-flex items-center rounded-md border border-dashed border-border px-2.5 py-1 text-xs text-muted-foreground hover:bg-accent hover:text-foreground"
                      >
                        +{dbRels.length - 16} more
                      </Link>
                    )}
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      </div>
    </div>
  );
}

const PreviewDataGrid = memo(function PreviewDataGrid({
  columns,
  rows,
  isLoading,
  onExpandCell,
}: {
  columns: CatalogColumn[];
  rows: Record<string, unknown>[];
  isLoading: boolean;
  onExpandCell: (title: string, content: string) => void;
}) {
  const virtual = useVirtualRows(isLoading ? 0 : rows.length, 36, 16, 540);
  const colSpan = Math.max(1, columns.length);
  const visibleRows = virtual.isVirtualized ? rows.slice(virtual.startIndex, virtual.endIndex) : rows;

  return (
    <div
      ref={virtual.containerRef}
      onScroll={virtual.onScroll}
      className={
        virtual.isVirtualized
          ? "max-h-[540px] overflow-auto rounded-md border border-border"
          : "overflow-x-auto rounded-md border border-border"
      }
    >
      <table className="w-full border-collapse text-left text-xs">
        <thead className={virtual.isVirtualized ? "sticky top-0 z-10" : undefined}>
          <tr className="border-b border-border bg-[#fbfbf9] text-muted-foreground">
            {columns.map((col) => (
              <th key={col.name} className="px-3 py-2.5 whitespace-nowrap">
                <span className="font-mono font-semibold text-foreground">{col.name}</span>
                <span className="ml-1.5 font-mono text-[10px] font-normal text-muted-foreground">
                  {col.type}
                </span>
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="divide-y divide-border font-mono">
          {isLoading ? (
            <tr>
              <td colSpan={colSpan} className="px-4 py-8 text-center font-sans text-muted-foreground">
                Running READ ONLY preview query…
              </td>
            </tr>
          ) : rows.length === 0 ? (
            <tr>
              <td colSpan={colSpan} className="px-4 py-8 text-center font-sans text-muted-foreground">
                0 rows matched the current filter criteria.
              </td>
            </tr>
          ) : (
            <>
              {virtual.topPaddingPx > 0 && (
                <tr aria-hidden="true">
                  <td colSpan={colSpan} style={{ height: virtual.topPaddingPx, padding: 0, border: 0 }} />
                </tr>
              )}
              {visibleRows.map((row, idx) => {
                const rIdx = virtual.startIndex + idx;
                return (
                  <tr key={rIdx} className="hover:bg-accent/30">
                    {columns.map((col) => (
                      <td key={col.name} className="max-w-[240px] px-3 py-2 align-top">
                        <CellValue column={col.name} value={row[col.name]} onExpand={onExpandCell} />
                      </td>
                    ))}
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

function CellValue({
  column,
  value,
  onExpand,
}: {
  column: string;
  value: unknown;
  onExpand: (title: string, content: string) => void;
}) {
  if (value === null || value === undefined) {
    return (
      <span className="inline-block rounded border border-border bg-muted px-1.5 py-0.2 text-[10px] font-semibold text-muted-foreground italic">
        NULL
      </span>
    );
  }
  if (value === "") {
    return (
      <span className="inline-block rounded border border-dashed border-border px-1.5 py-0.2 text-[10px] text-muted-foreground">
        &quot;&quot; (empty)
      </span>
    );
  }
  if (typeof value === "object") {
    const pretty = JSON.stringify(value, null, 2);
    const compact = JSON.stringify(value);
    return (
      <button
        type="button"
        onClick={() => onExpand(`Column "${column}" (JSON / Array)`, pretty)}
        className="max-w-full truncate rounded bg-accent/60 px-1.5 py-0.5 text-left text-primary hover:bg-accent"
        title="Click to inspect JSON"
      >
        {compact}
      </button>
    );
  }
  const text = String(value);
  if (text.length > 42) {
    return (
      <button
        type="button"
        onClick={() => onExpand(`Column "${column}"`, text)}
        className="max-w-full truncate text-left underline decoration-dotted underline-offset-2"
      >
        {text.slice(0, 42)}…
      </button>
    );
  }
  return <span className="whitespace-nowrap">{text}</span>;
}

/* Compact vector icons for tree hierarchy clarity */
function ChevronIcon({ open }: { open: boolean }) {
  return (
    <svg
      width="12"
      height="12"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2.2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className={`shrink-0 transition-transform ${open ? "rotate-90" : ""}`}
      aria-hidden="true"
    >
      <path d="m9 18 6-6-6-6" />
    </svg>
  );
}

function DbIcon() {
  return (
    <svg
      width="13"
      height="13"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className="shrink-0 text-primary"
      aria-hidden="true"
    >
      <ellipse cx="12" cy="5" rx="9" ry="3" />
      <path d="M3 5v14c0 1.66 4 3 9 3s9-1.34 9-3V5" />
      <path d="M3 12c0 1.66 4 3 9 3s9-1.34 9-3" />
    </svg>
  );
}

function SchemaIcon() {
  return (
    <svg
      width="12"
      height="12"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className="shrink-0 text-muted-foreground"
      aria-hidden="true"
    >
      <path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z" />
    </svg>
  );
}

function TableIcon() {
  return (
    <svg
      width="12"
      height="12"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className="shrink-0 text-primary/80"
      aria-hidden="true"
    >
      <rect width="18" height="18" x="3" y="3" rx="2" />
      <path d="M3 9h18" />
      <path d="M3 15h18" />
      <path d="M9 9v12" />
    </svg>
  );
}

function ViewIcon() {
  return (
    <svg
      width="12"
      height="12"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className="shrink-0 text-[#1b6539]"
      aria-hidden="true"
    >
      <path d="M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0" />
      <circle cx="12" cy="12" r="3" />
    </svg>
  );
}
