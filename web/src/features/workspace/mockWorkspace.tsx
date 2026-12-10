import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import type { MockServer } from "../servers/mockServers";

export interface MockColumn {
  ordinal: number;
  name: string;
  type: string;
  nullable: boolean;
  defaultValue?: string;
  comment?: string;
  isPrimaryKey?: boolean;
}

export interface MockConstraint {
  name: string;
  kind: "PRIMARY KEY" | "UNIQUE" | "FOREIGN KEY" | "CHECK";
  definition: string;
  referencedRelationOid?: number;
  referencedLabel?: string;
}

export interface MockIndex {
  name: string;
  unique: boolean;
  method: string;
  definition: string;
}

export interface MockRelation {
  oid: number;
  databaseId: string;
  schema: string;
  name: string;
  kind: "table" | "view";
  owner: string;
  estimatedRows: number;
  sizeLabel: string;
  viewDefinition?: string;
  columns: MockColumn[];
  constraints: MockConstraint[];
  indexes: MockIndex[];
  rows: Record<string, unknown>[];
}

export interface MockSchema {
  name: string;
  owner: string;
  isSystem?: boolean;
}

export interface MockDatabase {
  id: string;
  oid: number;
  name: string;
  owner: string;
  encoding: string;
  sizeLabel: string;
  isTemplate?: boolean;
  connectable: boolean;
  restrictedReason?: string;
  schemas: MockSchema[];
}

export interface RoleGrant {
  id: string;
  scope: "DATABASE" | "SCHEMA" | "TABLE" | "SEQUENCE" | "DEFAULT PRIVILEGES";
  target: string;
  privileges: string[];
  source: "direct" | "inherited" | "owner" | "PUBLIC";
}

export interface MockRole {
  oid: number;
  name: string;
  canLogin: boolean;
  isSuperuser: boolean;
  canCreateDb: boolean;
  canCreateRole: boolean;
  replication: boolean;
  bypassRls: boolean;
  memberOf: string[];
  note?: string;
  grants: RoleGrant[];
}

export type TicketStatus =
  | "draft"
  | "queued"
  | "running"
  | "succeeded"
  | "failed"
  | "cancelled"
  | "needs_reconciliation";

export type TicketExecutionTiming = "immediate" | "scheduled" | "manual";
export type TicketTransactionMode = "single_tx" | "autocommit";

export interface TicketExecutionConfig {
  timing: TicketExecutionTiming;
  scheduledAt?: string;
  transactionMode: TicketTransactionMode;
  statementTimeoutSec: number;
  lockTimeoutSec: number;
  enablePriorBackup: boolean;
  priorBackupTable?: string;
  skipSqlReviewWarnings?: boolean;
}

export interface SqlReviewFinding {
  ruleId: string;
  level: "error" | "warning" | "info";
  title: string;
  detail: string;
  statementIndex?: number;
}

export interface TicketStatementResult {
  index: number;
  tag: string;
  affectedRows?: number;
  uncommitted?: boolean;
}

export interface MockTicket {
  id: string;
  number: number;
  databaseId: string;
  databaseName: string;
  kind: "DDL" | "DML";
  title: string;
  reason: string;
  sqlText: string;
  rollbackSql?: string;
  config?: TicketExecutionConfig;
  reviewFindings?: SqlReviewFinding[];
  priorBackupArtifact?: string;
  parentTicketNumber?: number;
  status: TicketStatus;
  executionRole: string;
  createdAt: string;
  submittedAt?: string;
  finishedAt?: string;
  durationMs?: number;
  errorMessage?: string;
  statements?: TicketStatementResult[];
}

export interface MockQueryHistoryItem {
  id: string;
  databaseId: string;
  databaseName: string;
  kind: "sql" | "preview";
  sqlText: string;
  status: "succeeded" | "rejected" | "failed";
  durationMs: number;
  returnedRows: number;
  truncated: boolean;
  errorMessage?: string;
  createdAt: string;
}

export interface MockBackupRepository {
  stanza: string;
  kind: "disk" | "s3";
  status: "unconfigured" | "active" | "check_failed";
  pathOrBucket: string;
  region?: string;
  prefix?: string;
  endpoint?: string;
  retentionFull: number;
  walArchiveOk: boolean;
  verifiedAt?: string;
  scheduleEnabled: boolean;
  fullDay: string;
  diffDays: string;
  localTime: string;
  timezone: string;
  nextRunAt?: string;
}

export interface MockBackupSet {
  id: string;
  label: string;
  type: "full" | "diff";
  parentLabel?: string;
  startedAt: string;
  stoppedAt: string;
  sizeLabel: string;
  walStart: string;
  walStop: string;
  verifiedDrillAt?: string;
  verifiedDrillNotes?: string;
}

export interface MockBackupRun {
  id: string;
  requestedType: "full" | "diff";
  actualType: "full" | "diff";
  source: "manual" | "schedule";
  status: "succeeded" | "failed" | "running" | "skipped";
  backupLabel?: string;
  startedAt: string;
  durationSec: number;
  summary: string;
}

export interface MockAuditEvent {
  id: string;
  actor: "admin" | "scheduler";
  action: string;
  target: string;
  outcome: "succeeded" | "failed";
  detail: string;
  createdAt: string;
}

export interface ServerWorkspaceData {
  databases: MockDatabase[];
  relations: MockRelation[];
  roles: MockRole[];
  tickets: MockTicket[];
  queryHistory: MockQueryHistoryItem[];
  backupRepo: MockBackupRepository;
  backupSets: MockBackupSet[];
  backupRuns: MockBackupRun[];
  auditEvents: MockAuditEvent[];
}

export interface SqlWorkbenchDraft {
  databaseId?: string;
  sqlText: string;
}

export interface TicketDraftSeed {
  databaseId?: string;
  defaultSchema?: string;
  executionRole?: string;
  kind?: "DDL" | "DML";
  title?: string;
  reason?: string;
  sqlText?: string;
  rollbackSql?: string;
  parentTicketNumber?: number;
  config?: Partial<TicketExecutionConfig>;
}

function createInitialWorkspace(server: MockServer): ServerWorkspaceData {
  const appDbId = "db_commerce";
  const maintDbId = "db_postgres";
  const analyticsDbId = "db_analytics";

  const databases: MockDatabase[] = [
    {
      id: appDbId,
      oid: 16384,
      name: "commerce",
      owner: server.adminUsername,
      encoding: "UTF8",
      sizeLabel: "148 MB",
      connectable: true,
      schemas: [
        { name: "public", owner: server.adminUsername },
        { name: "billing", owner: "commerce_app" },
        { name: "audit", owner: server.adminUsername },
        { name: "pg_catalog", owner: "postgres", isSystem: true },
        { name: "information_schema", owner: "postgres", isSystem: true },
      ],
    },
    {
      id: analyticsDbId,
      oid: 16399,
      name: "analytics",
      owner: server.adminUsername,
      encoding: "UTF8",
      sizeLabel: "612 MB",
      connectable: true,
      schemas: [
        { name: "public", owner: server.adminUsername },
        { name: "reporting", owner: server.adminUsername },
        { name: "pg_catalog", owner: "postgres", isSystem: true },
      ],
    },
    {
      id: maintDbId,
      oid: 5,
      name: server.maintenanceDatabase || "postgres",
      owner: "postgres",
      encoding: "UTF8",
      sizeLabel: "8.7 MB",
      connectable: true,
      schemas: [
        { name: "public", owner: "postgres" },
        { name: "pg_catalog", owner: "postgres", isSystem: true },
      ],
    },
    {
      id: "db_template1",
      oid: 1,
      name: "template1",
      owner: "postgres",
      encoding: "UTF8",
      sizeLabel: "7.9 MB",
      isTemplate: true,
      connectable: false,
      restrictedReason: "Template database — hidden by default",
      schemas: [{ name: "pg_catalog", owner: "postgres", isSystem: true }],
    },
  ];

  const relations: MockRelation[] = [
    {
      oid: 24576,
      databaseId: appDbId,
      schema: "public",
      name: "customers",
      kind: "table",
      owner: "commerce_app",
      estimatedRows: 12840,
      sizeLabel: "14 MB",
      columns: [
        { ordinal: 1, name: "id", type: "bigint", nullable: false, defaultValue: "generated always as identity", isPrimaryKey: true, comment: "Customer surrogate primary key" },
        { ordinal: 2, name: "email", type: "citext", nullable: false, comment: "Unique login email" },
        { ordinal: 3, name: "full_name", type: "text", nullable: false },
        { ordinal: 4, name: "plan", type: "text", nullable: false, defaultValue: "'starter'::text" },
        { ordinal: 5, name: "metadata", type: "jsonb", nullable: true, comment: "Onboarding preferences and tags" },
        { ordinal: 6, name: "phone", type: "text", nullable: true },
        { ordinal: 7, name: "created_at", type: "timestamptz", nullable: false, defaultValue: "now()" },
      ],
      constraints: [
        { name: "customers_pkey", kind: "PRIMARY KEY", definition: "PRIMARY KEY (id)" },
        { name: "customers_email_key", kind: "UNIQUE", definition: "UNIQUE (email)" },
        { name: "customers_plan_check", kind: "CHECK", definition: "CHECK (plan = ANY (ARRAY['starter', 'pro', 'enterprise']))" },
      ],
      indexes: [
        { name: "customers_pkey", unique: true, method: "btree", definition: "CREATE UNIQUE INDEX customers_pkey ON public.customers USING btree (id)" },
        { name: "customers_email_key", unique: true, method: "btree", definition: "CREATE UNIQUE INDEX customers_email_key ON public.customers USING btree (email)" },
        { name: "customers_plan_created_idx", unique: false, method: "btree", definition: "CREATE INDEX customers_plan_created_idx ON public.customers USING btree (plan, created_at DESC)" },
      ],
      rows: [
        { id: "1001", email: "lin.mei@acme.io", full_name: "Lin Mei", plan: "enterprise", metadata: { region: "ap-east", seats: 42, sso: true }, phone: "+86-138-0013-8000", created_at: "2026-10-04T09:12:11Z" },
        { id: "1002", email: "alex.rivera@northwind.dev", full_name: "Alex Rivera", plan: "pro", metadata: { region: "us-west", seats: 8 }, phone: null, created_at: "2026-10-18T15:40:02Z" },
        { id: "1003", email: "hana.sato@kuro.jp", full_name: "Hana Sato", plan: "pro", metadata: { region: "ap-northeast", seats: 15, beta: ["sql-export"] }, phone: "+81-90-1234-5678", created_at: "2026-11-02T03:22:49Z" },
        { id: "1004", email: "chen.wei@studio.cn", full_name: "Chen Wei", plan: "starter", metadata: null, phone: "", created_at: "2026-11-19T11:05:30Z" },
        { id: "1005", email: "claire.dubois@atelier.fr", full_name: "Claire Dubois", plan: "enterprise", metadata: { region: "eu-west", seats: 110, dedicatedIp: true }, phone: "+33-6-12-34-56-78", created_at: "2026-11-28T17:54:09Z" },
        { id: "1006", email: "devon.brooks@solo.sh", full_name: "Devon Brooks", plan: "starter", metadata: { trialEnds: "2026-12-20" }, phone: null, created_at: "2026-12-03T08:15:44Z" },
      ],
    },
    {
      oid: 24592,
      databaseId: appDbId,
      schema: "public",
      name: "orders",
      kind: "table",
      owner: "commerce_app",
      estimatedRows: 84310,
      sizeLabel: "62 MB",
      columns: [
        { ordinal: 1, name: "id", type: "bigint", nullable: false, defaultValue: "generated always as identity", isPrimaryKey: true },
        { ordinal: 2, name: "customer_id", type: "bigint", nullable: false, comment: "References public.customers(id)" },
        { ordinal: 3, name: "status", type: "text", nullable: false, defaultValue: "'pending'::text" },
        { ordinal: 4, name: "total_cents", type: "bigint", nullable: false },
        { ordinal: 5, name: "currency", type: "char(3)", nullable: false, defaultValue: "'USD'::bpchar" },
        { ordinal: 6, name: "note", type: "text", nullable: true },
        { ordinal: 7, name: "placed_at", type: "timestamptz", nullable: false, defaultValue: "now()" },
      ],
      constraints: [
        { name: "orders_pkey", kind: "PRIMARY KEY", definition: "PRIMARY KEY (id)" },
        {
          name: "orders_customer_id_fkey",
          kind: "FOREIGN KEY",
          definition: "FOREIGN KEY (customer_id) REFERENCES public.customers(id) ON DELETE RESTRICT",
          referencedRelationOid: 24576,
          referencedLabel: "public.customers",
        },
        { name: "orders_total_positive", kind: "CHECK", definition: "CHECK (total_cents >= 0)" },
      ],
      indexes: [
        { name: "orders_pkey", unique: true, method: "btree", definition: "CREATE UNIQUE INDEX orders_pkey ON public.orders USING btree (id)" },
        { name: "orders_customer_placed_idx", unique: false, method: "btree", definition: "CREATE INDEX orders_customer_placed_idx ON public.orders USING btree (customer_id, placed_at DESC)" },
      ],
      rows: [
        { id: "90041", customer_id: "1001", status: "paid", total_cents: "240000", currency: "USD", note: "Annual enterprise seat renewal", placed_at: "2026-12-01T10:02:14Z" },
        { id: "90042", customer_id: "1002", status: "paid", total_cents: "4900", currency: "USD", note: null, placed_at: "2026-12-03T18:24:51Z" },
        { id: "90043", customer_id: "1003", status: "pending", total_cents: "14700", currency: "USD", note: "Awaiting bank wire confirmation", placed_at: "2026-12-07T04:11:08Z" },
        { id: "90044", customer_id: "1004", status: "refunded", total_cents: "1900", currency: "USD", note: "Duplicate charge reversed via ticket #102", placed_at: "2026-12-08T13:47:30Z" },
        { id: "90045", customer_id: "1005", status: "paid", total_cents: "580000", currency: "EUR", note: "", placed_at: "2026-12-09T07:29:00Z" },
      ],
    },
    {
      oid: 24610,
      databaseId: appDbId,
      schema: "billing",
      name: "invoices",
      kind: "table",
      owner: "commerce_app",
      estimatedRows: 41200,
      sizeLabel: "38 MB",
      columns: [
        { ordinal: 1, name: "invoice_no", type: "text", nullable: false, isPrimaryKey: true },
        { ordinal: 2, name: "order_id", type: "bigint", nullable: false },
        { ordinal: 3, name: "issued_at", type: "timestamptz", nullable: false },
        { ordinal: 4, name: "paid_at", type: "timestamptz", nullable: true },
        { ordinal: 5, name: "pdf_sha256", type: "bytea", nullable: true },
      ],
      constraints: [
        { name: "invoices_pkey", kind: "PRIMARY KEY", definition: "PRIMARY KEY (invoice_no)" },
        {
          name: "invoices_order_id_fkey",
          kind: "FOREIGN KEY",
          definition: "FOREIGN KEY (order_id) REFERENCES public.orders(id)",
          referencedRelationOid: 24592,
          referencedLabel: "public.orders",
        },
      ],
      indexes: [
        { name: "invoices_pkey", unique: true, method: "btree", definition: "CREATE UNIQUE INDEX invoices_pkey ON billing.invoices USING btree (invoice_no)" },
      ],
      rows: [
        { invoice_no: "INV-2026-0881", order_id: "90041", issued_at: "2026-12-01T10:03:00Z", paid_at: "2026-12-01T10:03:05Z", pdf_sha256: "\\x9f86d081884c7d65 (32 bytes)" },
        { invoice_no: "INV-2026-0882", order_id: "90042", issued_at: "2026-12-03T18:25:00Z", paid_at: "2026-12-03T18:25:10Z", pdf_sha256: "\\x4b227777d4dd1fc6 (32 bytes)" },
        { invoice_no: "INV-2026-0883", order_id: "90043", issued_at: "2026-12-07T04:12:00Z", paid_at: null, pdf_sha256: null },
      ],
    },
    {
      oid: 24631,
      databaseId: appDbId,
      schema: "public",
      name: "active_customer_spend",
      kind: "view",
      owner: server.adminUsername,
      estimatedRows: 0,
      sizeLabel: "0 B (view)",
      viewDefinition: `SELECT c.id AS customer_id,
       c.email,
       c.plan,
       count(o.id) AS paid_orders,
       COALESCE(sum(o.total_cents), 0) AS lifetime_cents
  FROM public.customers c
  LEFT JOIN public.orders o
    ON o.customer_id = c.id AND o.status = 'paid'
 GROUP BY c.id, c.email, c.plan;`,
      columns: [
        { ordinal: 1, name: "customer_id", type: "bigint", nullable: true },
        { ordinal: 2, name: "email", type: "citext", nullable: true },
        { ordinal: 3, name: "plan", type: "text", nullable: true },
        { ordinal: 4, name: "paid_orders", type: "bigint", nullable: true },
        { ordinal: 5, name: "lifetime_cents", type: "numeric", nullable: true },
      ],
      constraints: [],
      indexes: [],
      rows: [
        { customer_id: "1005", email: "claire.dubois@atelier.fr", plan: "enterprise", paid_orders: "1", lifetime_cents: "580000" },
        { customer_id: "1001", email: "lin.mei@acme.io", plan: "enterprise", paid_orders: "1", lifetime_cents: "240000" },
        { customer_id: "1002", email: "alex.rivera@northwind.dev", plan: "pro", paid_orders: "1", lifetime_cents: "4900" },
      ],
    },
    {
      oid: 31001,
      databaseId: analyticsDbId,
      schema: "reporting",
      name: "daily_revenue_rollup",
      kind: "table",
      owner: server.adminUsername,
      estimatedRows: 365,
      sizeLabel: "512 KB",
      columns: [
        { ordinal: 1, name: "day", type: "date", nullable: false },
        { ordinal: 2, name: "region", type: "text", nullable: false },
        { ordinal: 3, name: "gross_cents", type: "bigint", nullable: false },
      ],
      constraints: [],
      indexes: [
        { name: "daily_revenue_day_idx", unique: false, method: "btree", definition: "CREATE INDEX daily_revenue_day_idx ON reporting.daily_revenue_rollup USING btree (day DESC)" },
      ],
      rows: [
        { day: "2026-12-09", region: "eu-west", gross_cents: "580000" },
        { day: "2026-12-08", region: "ap-east", gross_cents: "192000" },
        { day: "2026-12-07", region: "us-west", gross_cents: "84500" },
      ],
    },
  ];

  const readerRoleName = server.queryUsername || "pgone_reader";
  const roles: MockRole[] = [
    {
      oid: 10,
      name: "postgres",
      canLogin: true,
      isSuperuser: true,
      canCreateDb: true,
      canCreateRole: true,
      replication: true,
      bypassRls: true,
      memberOf: [],
      note: "Cluster bootstrap superuser (sensitive attributes read-only in PGOne)",
      grants: [],
    },
    {
      oid: 16401,
      name: server.adminUsername,
      canLogin: true,
      isSuperuser: false,
      canCreateDb: true,
      canCreateRole: true,
      replication: false,
      bypassRls: false,
      memberOf: ["commerce_app"],
      note: "PGOne admin connection role",
      grants: [
        { id: "g1", scope: "DATABASE", target: "commerce", privileges: ["CONNECT", "CREATE"], source: "owner" },
        { id: "g2", scope: "DATABASE", target: "analytics", privileges: ["CONNECT", "CREATE"], source: "owner" },
      ],
    },
    {
      oid: 16410,
      name: "commerce_app",
      canLogin: true,
      isSuperuser: false,
      canCreateDb: false,
      canCreateRole: false,
      replication: false,
      bypassRls: false,
      memberOf: ["app_readwrite"],
      note: "Primary OLTP service login role",
      grants: [
        { id: "g3", scope: "DATABASE", target: "commerce", privileges: ["CONNECT"], source: "direct" },
        { id: "g4", scope: "SCHEMA", target: "commerce.public", privileges: ["USAGE"], source: "direct" },
        { id: "g5", scope: "SCHEMA", target: "commerce.billing", privileges: ["USAGE", "CREATE"], source: "owner" },
        { id: "g6", scope: "TABLE", target: "commerce.public.*", privileges: ["SELECT", "INSERT", "UPDATE", "DELETE"], source: "inherited" },
        { id: "g7", scope: "SEQUENCE", target: "commerce.public.*", privileges: ["USAGE", "SELECT"], source: "direct" },
      ],
    },
    {
      oid: 16418,
      name: readerRoleName,
      canLogin: true,
      isSuperuser: false,
      canCreateDb: false,
      canCreateRole: false,
      replication: false,
      bypassRls: false,
      memberOf: ["app_readonly"],
      note: "PGOne isolated read-only query role for SQL workbench & data preview",
      grants: [
        { id: "g8", scope: "DATABASE", target: "commerce", privileges: ["CONNECT"], source: "direct" },
        { id: "g9", scope: "DATABASE", target: "analytics", privileges: ["CONNECT"], source: "direct" },
        { id: "g10", scope: "SCHEMA", target: "commerce.public", privileges: ["USAGE"], source: "inherited" },
        { id: "g11", scope: "TABLE", target: "commerce.public.*", privileges: ["SELECT"], source: "inherited" },
        { id: "g12", scope: "DEFAULT PRIVILEGES", target: "commerce.public (for role commerce_app)", privileges: ["SELECT"], source: "direct" },
      ],
    },
    {
      oid: 16425,
      name: "app_readonly",
      canLogin: false,
      isSuperuser: false,
      canCreateDb: false,
      canCreateRole: false,
      replication: false,
      bypassRls: false,
      memberOf: [],
      note: "Group role (NOLOGIN) bundling read-only schema & table grants",
      grants: [
        { id: "g13", scope: "SCHEMA", target: "commerce.public", privileges: ["USAGE"], source: "direct" },
        { id: "g14", scope: "TABLE", target: "commerce.public.*", privileges: ["SELECT"], source: "direct" },
        { id: "g15", scope: "DATABASE", target: "commerce", privileges: ["CONNECT"], source: "PUBLIC" },
      ],
    },
  ];

  const tickets: MockTicket[] = [
    {
      id: "tkt_103",
      number: 103,
      databaseId: appDbId,
      databaseName: "commerce",
      kind: "DDL",
      title: "Add composite index on public.customers(plan, created_at)",
      reason: "Speed up billing cohort filtering on customer dashboard",
      sqlText: "CREATE INDEX CONCURRENTLY customers_plan_created_idx\n  ON public.customers (plan, created_at DESC);",
      rollbackSql: "DROP INDEX CONCURRENTLY IF EXISTS public.customers_plan_created_idx;",
      config: {
        timing: "immediate",
        transactionMode: "autocommit",
        statementTimeoutSec: 300,
        lockTimeoutSec: 5,
        enablePriorBackup: false,
      },
      status: "succeeded",
      executionRole: server.adminUsername,
      createdAt: "2026-12-08T09:18:00Z",
      submittedAt: "2026-12-08T09:18:12Z",
      finishedAt: "2026-12-08T09:18:13Z",
      durationMs: 412,
      statements: [{ index: 1, tag: "CREATE INDEX" }],
    },
    {
      id: "tkt_102",
      number: 102,
      databaseId: appDbId,
      databaseName: "commerce",
      kind: "DML",
      title: "Mark duplicate order #90044 as refunded",
      reason: "Customer charged twice during gateway retry; Stripe refund re_3Q9 confirmed",
      sqlText: "UPDATE public.orders\n   SET status = 'refunded',\n       note = 'Duplicate charge reversed via ticket #102'\n WHERE id = 90044;",
      rollbackSql: "UPDATE public.orders\n   SET status = 'paid',\n       note = NULL\n WHERE id = 90044;",
      config: {
        timing: "immediate",
        transactionMode: "single_tx",
        statementTimeoutSec: 300,
        lockTimeoutSec: 5,
        enablePriorBackup: true,
      },
      priorBackupArtifact: "_pgone_backup.tkt_102_orders_before (1 row snapshotted)",
      status: "succeeded",
      executionRole: server.adminUsername,
      createdAt: "2026-12-08T13:47:00Z",
      submittedAt: "2026-12-08T13:47:29Z",
      finishedAt: "2026-12-08T13:47:30Z",
      durationMs: 38,
      statements: [{ index: 1, tag: "UPDATE 1", affectedRows: 1 }],
    },
    {
      id: "tkt_101",
      number: 101,
      databaseId: appDbId,
      databaseName: "commerce",
      kind: "DML",
      title: "Backfill missing invoice paid_at timestamp",
      reason: "Webhook consumer missed batch on Dec 6",
      sqlText: "UPDATE billing.invoices SET paid_at = issued_at WHERE invoice_no = 'INV-2026-0881';\nINSERT INTO audit.nonexistent_log(entry) VALUES ('backfill');",
      config: {
        timing: "immediate",
        transactionMode: "single_tx",
        statementTimeoutSec: 300,
        lockTimeoutSec: 5,
        enablePriorBackup: false,
      },
      status: "failed",
      executionRole: server.adminUsername,
      createdAt: "2026-12-07T16:04:10Z",
      submittedAt: "2026-12-07T16:04:22Z",
      finishedAt: "2026-12-07T16:04:22Z",
      durationMs: 19,
      errorMessage: "ERROR: relation \"audit.nonexistent_log\" does not exist (SQLSTATE 42P01). Transaction rolled back cleanly.",
      statements: [
        { index: 1, tag: "UPDATE 1", affectedRows: 1, uncommitted: true },
        { index: 2, tag: "FAILED (42P01)" },
      ],
    },
  ];

  const queryHistory: MockQueryHistoryItem[] = [
    {
      id: "qh_1",
      databaseId: appDbId,
      databaseName: "commerce",
      kind: "sql",
      sqlText: "SELECT id, email, plan, created_at FROM public.customers WHERE plan = 'enterprise' ORDER BY id;",
      status: "succeeded",
      durationMs: 14,
      returnedRows: 2,
      truncated: false,
      createdAt: "2026-12-09T11:20:00Z",
    },
    {
      id: "qh_2",
      databaseId: appDbId,
      databaseName: "commerce",
      kind: "preview",
      sqlText: "SELECT * FROM public.orders ORDER BY id ASC LIMIT 50;",
      status: "succeeded",
      durationMs: 9,
      returnedRows: 5,
      truncated: false,
      createdAt: "2026-12-09T10:45:12Z",
    },
    {
      id: "qh_3",
      databaseId: appDbId,
      databaseName: "commerce",
      kind: "sql",
      sqlText: "DELETE FROM public.orders WHERE id = 90043;",
      status: "rejected",
      durationMs: 1,
      returnedRows: 0,
      truncated: false,
      errorMessage: "SQL workbench only executes read-only SELECT statements. Send DDL/DML to a change ticket.",
      createdAt: "2026-12-08T13:45:03Z",
    },
  ];

  const stanzaName = server.name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-|-$/g, "") || "pg-main";

  const backupRepo: MockBackupRepository = {
    stanza: stanzaName,
    kind: "s3",
    status: "active",
    pathOrBucket: "pgone-backups-prod",
    region: "ap-northeast-1",
    prefix: `/pgbackrest/${stanzaName}`,
    retentionFull: 2,
    walArchiveOk: true,
    verifiedAt: "2026-12-09T02:00:04Z",
    scheduleEnabled: true,
    fullDay: "Sunday",
    diffDays: "Mon–Sat",
    localTime: "02:00",
    timezone: "Asia/Shanghai",
    nextRunAt: "2026-12-10T02:00:00+08:00",
  };

  const backupSets: MockBackupSet[] = [
    {
      id: "bset_2",
      label: "20261207-020001F_20261209-020002D",
      type: "diff",
      parentLabel: "20261207-020001F",
      startedAt: "2026-12-09T02:00:02+08:00",
      stoppedAt: "2026-12-09T02:00:48+08:00",
      sizeLabel: "94.2 MB",
      walStart: "00000001000000140000003A",
      walStop: "00000001000000140000003C",
    },
    {
      id: "bset_1",
      label: "20261207-020001F",
      type: "full",
      startedAt: "2026-12-07T02:00:01+08:00",
      stoppedAt: "2026-12-07T02:03:19+08:00",
      sizeLabel: "782.6 MB",
      walStart: "000000010000001400000010",
      walStop: "000000010000001400000015",
      verifiedDrillAt: "2026-12-07T11:30:00Z",
      verifiedDrillNotes: "Restored onto isolated container pg-drill-01; verified customer & order counts.",
    },
  ];

  const backupRuns: MockBackupRun[] = [
    {
      id: "brun_3",
      requestedType: "diff",
      actualType: "diff",
      source: "schedule",
      status: "succeeded",
      backupLabel: "20261207-020001F_20261209-020002D",
      startedAt: "2026-12-09T02:00:02+08:00",
      durationSec: 46,
      summary: "Differential backup completed and verified via pgBackRest info",
    },
    {
      id: "brun_2",
      requestedType: "diff",
      actualType: "diff",
      source: "schedule",
      status: "succeeded",
      backupLabel: "20261207-020001F_20261208-020001D",
      startedAt: "2026-12-08T02:00:01+08:00",
      durationSec: 41,
      summary: "Differential backup completed",
    },
    {
      id: "brun_1",
      requestedType: "full",
      actualType: "full",
      source: "schedule",
      status: "succeeded",
      backupLabel: "20261207-020001F",
      startedAt: "2026-12-07T02:00:01+08:00",
      durationSec: 198,
      summary: "Weekly full base backup completed",
    },
  ];

  const auditEvents: MockAuditEvent[] = [
    {
      id: "evt_4",
      actor: "scheduler",
      action: "backup.run.succeeded",
      target: `stanza:${stanzaName}`,
      outcome: "succeeded",
      detail: "Generated differential backup set 20261207-020001F_20261209-020002D (94.2 MB)",
      createdAt: "2026-12-09T02:00:48+08:00",
    },
    {
      id: "evt_3",
      actor: "admin",
      action: "ticket.executed",
      target: "commerce · Ticket #102",
      outcome: "succeeded",
      detail: `Committed 1 DML statement as role "${server.adminUsername}"`,
      createdAt: "2026-12-08T13:47:30Z",
    },
    {
      id: "evt_2",
      actor: "admin",
      action: "role.grant.applied",
      target: `role:${readerRoleName}`,
      outcome: "succeeded",
      detail: "Applied Read-Only template on commerce.public (with default privileges)",
      createdAt: "2026-12-07T15:10:00Z",
    },
    {
      id: "evt_1",
      actor: "admin",
      action: "server.registered",
      target: server.name,
      outcome: "succeeded",
      detail: `Verified ${server.host}:${server.port}/${server.maintenanceDatabase} (tls=${server.tlsMode})`,
      createdAt: "2026-12-07T14:55:00Z",
    },
  ];

  return {
    databases,
    relations,
    roles,
    tickets,
    queryHistory,
    backupRepo,
    backupSets,
    backupRuns,
    auditEvents,
  };
}

const workspaceStorageKey = "pg-one.mock-workspaces.v1";

function loadStoredWorkspaces(): Record<string, ServerWorkspaceData> {
  try {
    const raw = localStorage.getItem(workspaceStorageKey);
    if (raw) {
      const parsed = JSON.parse(raw) as Record<string, ServerWorkspaceData>;
      if (parsed && typeof parsed === "object") return parsed;
    }
  } catch {
    // Ignore storage read errors in private mode.
  }
  return {};
}

interface WorkspaceContextValue {
  getWorkspace: (server: MockServer) => ServerWorkspaceData;
  createDatabase: (server: MockServer, name: string, owner: string) => MockDatabase;
  createSchema: (server: MockServer, databaseId: string, schemaName: string, owner: string) => void;
  createRole: (server: MockServer, input: { name: string; canLogin: boolean; memberOf?: string }) => MockRole;
  toggleRoleLogin: (server: MockServer, roleOid: number) => void;
  rotateRolePassword: (server: MockServer, roleOid: number) => void;
  applyRoleGrantTemplate: (
    server: MockServer,
    roleOid: number,
    input: { databaseName: string; schemaName: string; template: "readonly" | "readwrite"; includeDefaultPrivileges: boolean }
  ) => void;
  submitTicket: (
    server: MockServer,
    input: {
      databaseId: string;
      kind: "DDL" | "DML";
      title: string;
      reason: string;
      sqlText: string;
      rollbackSql?: string;
      config: TicketExecutionConfig;
      reviewFindings?: SqlReviewFinding[];
      parentTicketNumber?: number;
      asDraft?: boolean;
    }
  ) => MockTicket;
  executeQueuedTicket: (server: MockServer, ticketId: string) => void;
  cancelQueuedTicket: (server: MockServer, ticketId: string) => void;
  recordQueryHistory: (server: MockServer, entry: Omit<MockQueryHistoryItem, "id" | "createdAt">) => void;
  triggerManualBackup: (server: MockServer, type: "full" | "diff") => MockBackupRun;
  updateBackupRepo: (server: MockServer, patch: Partial<MockBackupRepository>) => void;
  recordRestoreDrill: (server: MockServer, backupSetId: string, notes: string) => void;
  recordAudit: (server: MockServer, action: string, target: string, detail: string) => void;
  sqlDraft: SqlWorkbenchDraft | null;
  setSqlDraft: (draft: SqlWorkbenchDraft | null) => void;
  ticketSeed: TicketDraftSeed | null;
  setTicketSeed: (seed: TicketDraftSeed | null) => void;
}

const WorkspaceContext = createContext<WorkspaceContextValue | null>(null);

export function MockWorkspaceProvider({ children }: { children: ReactNode }) {
  const [workspaces, setWorkspaces] = useState<Record<string, ServerWorkspaceData>>(loadStoredWorkspaces);
  const [sqlDraft, setSqlDraft] = useState<SqlWorkbenchDraft | null>(null);
  const [ticketSeed, setTicketSeed] = useState<TicketDraftSeed | null>(null);

  useEffect(() => {
    try {
      localStorage.setItem(workspaceStorageKey, JSON.stringify(workspaces));
    } catch {
      // Keep working in memory when storage quota is reached.
    }
  }, [workspaces]);

  function getWorkspace(server: MockServer): ServerWorkspaceData {
    return workspaces[server.id] ?? createInitialWorkspace(server);
  }

  function updateServerWorkspace(server: MockServer, updater: (current: ServerWorkspaceData) => ServerWorkspaceData) {
    setWorkspaces((prev) => {
      const base = prev[server.id] ?? createInitialWorkspace(server);
      return { ...prev, [server.id]: updater(base) };
    });
  }

  function pushAudit(ws: ServerWorkspaceData, action: string, target: string, detail: string): MockAuditEvent[] {
    const evt: MockAuditEvent = {
      id: `evt_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`,
      actor: "admin",
      action,
      target,
      outcome: "succeeded",
      detail,
      createdAt: new Date().toISOString(),
    };
    return [evt, ...ws.auditEvents];
  }

  function createDatabase(server: MockServer, name: string, owner: string): MockDatabase {
    const newDb: MockDatabase = {
      id: `db_${name.toLowerCase().replace(/[^a-z0-9_]/g, "_")}_${Date.now().toString(36)}`,
      oid: 40000 + Math.floor(Math.random() * 9000),
      name,
      owner,
      encoding: "UTF8",
      sizeLabel: "8.1 MB",
      connectable: true,
      schemas: [
        { name: "public", owner },
        { name: "pg_catalog", owner: "postgres", isSystem: true },
        { name: "information_schema", owner: "postgres", isSystem: true },
      ],
    };
    updateServerWorkspace(server, (ws) => ({
      ...ws,
      databases: [newDb, ...ws.databases],
      auditEvents: pushAudit(ws, "database.created", name, `CREATE DATABASE "${name}" OWNER "${owner}" (non-transactional admin action)`),
    }));
    return newDb;
  }

  function createSchema(server: MockServer, databaseId: string, schemaName: string, owner: string) {
    updateServerWorkspace(server, (ws) => {
      const targetDb = ws.databases.find((d) => d.id === databaseId);
      return {
        ...ws,
        databases: ws.databases.map((db) =>
          db.id === databaseId
            ? { ...db, schemas: [...db.schemas, { name: schemaName, owner }] }
            : db
        ),
        auditEvents: pushAudit(
          ws,
          "schema.created",
          `${targetDb?.name ?? databaseId}.${schemaName}`,
          `CREATE SCHEMA "${schemaName}" AUTHORIZATION "${owner}"`
        ),
      };
    });
  }

  function createRole(server: MockServer, input: { name: string; canLogin: boolean; memberOf?: string }): MockRole {
    const newRole: MockRole = {
      oid: 50000 + Math.floor(Math.random() * 9000),
      name: input.name,
      canLogin: input.canLogin,
      isSuperuser: false,
      canCreateDb: false,
      canCreateRole: false,
      replication: false,
      bypassRls: false,
      memberOf: input.memberOf ? [input.memberOf] : [],
      note: input.canLogin ? "Application login role created via PGOne" : "Group role (NOLOGIN) created via PGOne",
      grants: [],
    };
    updateServerWorkspace(server, (ws) => ({
      ...ws,
      roles: [...ws.roles, newRole],
      auditEvents: pushAudit(
        ws,
        "role.created",
        `role:${input.name}`,
        `Created ${input.canLogin ? "LOGIN" : "NOLOGIN"} role "${input.name}" (credential redacted)`
      ),
    }));
    return newRole;
  }

  function toggleRoleLogin(server: MockServer, roleOid: number) {
    updateServerWorkspace(server, (ws) => {
      const target = ws.roles.find((r) => r.oid === roleOid);
      if (!target || target.isSuperuser) return ws;
      const nextLogin = !target.canLogin;
      return {
        ...ws,
        roles: ws.roles.map((r) => (r.oid === roleOid ? { ...r, canLogin: nextLogin } : r)),
        auditEvents: pushAudit(
          ws,
          nextLogin ? "role.login.enabled" : "role.login.disabled",
          `role:${target.name}`,
          `ALTER ROLE "${target.name}" ${nextLogin ? "LOGIN" : "NOLOGIN"} (existing sessions unaffected until reconnect)`
        ),
      };
    });
  }

  function rotateRolePassword(server: MockServer, roleOid: number) {
    updateServerWorkspace(server, (ws) => {
      const target = ws.roles.find((r) => r.oid === roleOid);
      if (!target) return ws;
      return {
        ...ws,
        auditEvents: pushAudit(
          ws,
          "role.password.rotated",
          `role:${target.name}`,
          `Rotated SCRAM-SHA-256 password for "${target.name}" (secret never logged)`
        ),
      };
    });
  }

  function applyRoleGrantTemplate(
    server: MockServer,
    roleOid: number,
    input: { databaseName: string; schemaName: string; template: "readonly" | "readwrite"; includeDefaultPrivileges: boolean }
  ) {
    updateServerWorkspace(server, (ws) => {
      const target = ws.roles.find((r) => r.oid === roleOid);
      if (!target) return ws;
      const baseGrants: RoleGrant[] = [
        {
          id: `gr_${Date.now()}_db`,
          scope: "DATABASE",
          target: input.databaseName,
          privileges: ["CONNECT"],
          source: "direct",
        },
        {
          id: `gr_${Date.now()}_sc`,
          scope: "SCHEMA",
          target: `${input.databaseName}.${input.schemaName}`,
          privileges: input.template === "readwrite" ? ["USAGE", "CREATE"] : ["USAGE"],
          source: "direct",
        },
        {
          id: `gr_${Date.now()}_tb`,
          scope: "TABLE",
          target: `${input.databaseName}.${input.schemaName}.*`,
          privileges: input.template === "readwrite" ? ["SELECT", "INSERT", "UPDATE", "DELETE"] : ["SELECT"],
          source: "direct",
        },
      ];
      if (input.template === "readwrite") {
        baseGrants.push({
          id: `gr_${Date.now()}_sq`,
          scope: "SEQUENCE",
          target: `${input.databaseName}.${input.schemaName}.*`,
          privileges: ["USAGE", "SELECT"],
          source: "direct",
        });
      }
      if (input.includeDefaultPrivileges) {
        baseGrants.push({
          id: `gr_${Date.now()}_df`,
          scope: "DEFAULT PRIVILEGES",
          target: `${input.databaseName}.${input.schemaName} (future tables & sequences)`,
          privileges: input.template === "readwrite" ? ["SELECT", "INSERT", "UPDATE", "DELETE", "USAGE"] : ["SELECT"],
          source: "direct",
        });
      }

      return {
        ...ws,
        roles: ws.roles.map((r) =>
          r.oid === roleOid ? { ...r, grants: [...baseGrants, ...r.grants] } : r
        ),
        auditEvents: pushAudit(
          ws,
          "role.grant.applied",
          `role:${target.name}`,
          `Applied ${input.template === "readwrite" ? "Read-Write" : "Read-Only"} template on ${input.databaseName}.${input.schemaName}`
        ),
      };
    });
  }

  function submitTicket(
    server: MockServer,
    input: {
      databaseId: string;
      kind: "DDL" | "DML";
      title: string;
      reason: string;
      sqlText: string;
      rollbackSql?: string;
      config: TicketExecutionConfig;
      reviewFindings?: SqlReviewFinding[];
      parentTicketNumber?: number;
      asDraft?: boolean;
    }
  ): MockTicket {
    const currentWs = getWorkspace(server);
    const nextNumber = Math.max(100, ...currentWs.tickets.map((t) => t.number)) + 1;
    const targetDb = currentWs.databases.find((d) => d.id === input.databaseId) ?? currentWs.databases[0];
    const now = new Date().toISOString();

    const rawStatements = input.sqlText
      .split(";")
      .map((s) => s.trim())
      .filter(Boolean);

    const hasSimulatedError = /nonexistent|syntax_error|fail_now/i.test(input.sqlText);
    const isQueuedRollout = !input.asDraft && (input.config.timing === "scheduled" || input.config.timing === "manual");

    const matchedTable =
      input.sqlText.match(/\b(?:UPDATE|DELETE\s+FROM|INTO)\s+([a-z0-9_."]+)/i)?.[1]?.replace(/"/g, "") ?? "rows";
    const priorBackupArtifact =
      !input.asDraft && !isQueuedRollout && !hasSimulatedError && input.config.enablePriorBackup && input.kind === "DML"
        ? `_pgone_backup.tkt_${nextNumber}_${matchedTable.replace(".", "_")} (${rawStatements.length} pre-change snapshot)`
        : undefined;

    const baseFields = {
      id: `tkt_${nextNumber}`,
      number: nextNumber,
      databaseId: targetDb.id,
      databaseName: targetDb.name,
      kind: input.kind,
      title: input.title,
      reason: input.reason,
      sqlText: input.sqlText,
      rollbackSql: input.rollbackSql?.trim() || undefined,
      config: input.config,
      reviewFindings: input.reviewFindings,
      parentTicketNumber: input.parentTicketNumber,
      executionRole: server.adminUsername,
      createdAt: now,
    };

    const ticket: MockTicket = input.asDraft
      ? {
          ...baseFields,
          status: "draft",
        }
      : isQueuedRollout
        ? {
            ...baseFields,
            status: "queued",
            submittedAt: now,
          }
        : hasSimulatedError
          ? {
              ...baseFields,
              status: "failed",
              submittedAt: now,
              finishedAt: now,
              durationMs: 22,
              errorMessage:
                input.config.transactionMode === "autocommit"
                  ? 'ERROR: relation "nonexistent" does not exist (SQLSTATE 42P01). Note: Autocommit mode left earlier statements committed.'
                  : 'ERROR: target object validation failed during transactional execution (SQLSTATE 42P01). Full transaction rolled back.',
              statements: rawStatements.map((stmt, idx) => ({
                index: idx + 1,
                tag:
                  idx === rawStatements.length - 1
                    ? "FAILED (42P01)"
                    : `${stmt.split(/\s+/)[0]?.toUpperCase() || "SQL"}`,
                affectedRows: idx === rawStatements.length - 1 ? undefined : 1,
                uncommitted: input.config.transactionMode === "single_tx" && idx < rawStatements.length - 1,
              })),
            }
          : {
              ...baseFields,
              status: "succeeded",
              submittedAt: now,
              finishedAt: now,
              durationMs: 34 + rawStatements.length * 15,
              priorBackupArtifact,
              statements: rawStatements.map((stmt, idx) => {
                const verb = stmt.split(/\s+/)[0]?.toUpperCase() || "EXECUTE";
                const isDml = verb === "UPDATE" || verb === "INSERT" || verb === "DELETE";
                return {
                  index: idx + 1,
                  tag: isDml ? `${verb} 1` : verb,
                  affectedRows: isDml ? 1 : undefined,
                };
              }),
            };

    updateServerWorkspace(server, (ws) => ({
      ...ws,
      tickets: [ticket, ...ws.tickets],
      auditEvents: input.asDraft
        ? ws.auditEvents
        : pushAudit(
            ws,
            ticket.status === "queued"
              ? "ticket.queued"
              : ticket.status === "succeeded"
                ? "ticket.executed"
                : "ticket.failed",
            `${targetDb.name} · Ticket #${nextNumber}`,
            ticket.status === "queued"
              ? `Queued ${input.kind} rollout (${input.config.timing}${input.config.scheduledAt ? ` @ ${input.config.scheduledAt}` : ""})`
              : `${ticket.status === "succeeded" ? "Committed" : "Aborted"} ${rawStatements.length} ${input.kind} statement(s) [${input.config.transactionMode}]${priorBackupArtifact ? " with prior DML backup" : ""}`
          ),
    }));

    return ticket;
  }

  function executeQueuedTicket(server: MockServer, ticketId: string) {
    updateServerWorkspace(server, (ws) => {
      const target = ws.tickets.find((t) => t.id === ticketId);
      if (!target) return ws;
      const now = new Date().toISOString();
      const rawStatements = target.sqlText
        .split(";")
        .map((s) => s.trim())
        .filter(Boolean);
      const priorBackupArtifact =
        target.config?.enablePriorBackup && target.kind === "DML"
          ? `_pgone_backup.tkt_${target.number}_snapshot (${rawStatements.length} pre-change snapshot)`
          : undefined;

      return {
        ...ws,
        tickets: ws.tickets.map((t) =>
          t.id === ticketId
            ? {
                ...t,
                status: "succeeded",
                submittedAt: t.submittedAt ?? now,
                finishedAt: now,
                durationMs: 41 + rawStatements.length * 12,
                priorBackupArtifact,
                statements: rawStatements.map((stmt, idx) => {
                  const verb = stmt.split(/\s+/)[0]?.toUpperCase() || "EXECUTE";
                  const isDml = verb === "UPDATE" || verb === "INSERT" || verb === "DELETE";
                  return {
                    index: idx + 1,
                    tag: isDml ? `${verb} 1` : verb,
                    affectedRows: isDml ? 1 : undefined,
                  };
                }),
              }
            : t
        ),
        auditEvents: pushAudit(
          ws,
          "ticket.rollout.executed",
          `${target.databaseName} · Ticket #${target.number}`,
          `Executed queued ${target.kind} ticket as "${server.adminUsername}"`
        ),
      };
    });
  }

  function cancelQueuedTicket(server: MockServer, ticketId: string) {
    updateServerWorkspace(server, (ws) => {
      const target = ws.tickets.find((t) => t.id === ticketId);
      if (!target) return ws;
      return {
        ...ws,
        tickets: ws.tickets.map((t) =>
          t.id === ticketId ? { ...t, status: "cancelled", finishedAt: new Date().toISOString() } : t
        ),
        auditEvents: pushAudit(
          ws,
          "ticket.cancelled",
          `${target.databaseName} · Ticket #${target.number}`,
          `Cancelled queued ticket before database execution`
        ),
      };
    });
  }

  function recordQueryHistory(server: MockServer, entry: Omit<MockQueryHistoryItem, "id" | "createdAt">) {
    const item: MockQueryHistoryItem = {
      ...entry,
      id: `qh_${Date.now()}`,
      createdAt: new Date().toISOString(),
    };
    updateServerWorkspace(server, (ws) => ({
      ...ws,
      queryHistory: [item, ...ws.queryHistory.slice(0, 29)],
    }));
  }

  function triggerManualBackup(server: MockServer, type: "full" | "diff"): MockBackupRun {
    const now = new Date();
    const stamp = now.toISOString().replace(/[-:]/g, "").slice(0, 15).replace("T", "-");
    const wsSnapshot = getWorkspace(server);
    const latestFull = wsSnapshot.backupSets.find((s) => s.type === "full");
    const actualType: "full" | "diff" = type === "diff" && !latestFull ? "full" : type;
    const label =
      actualType === "full"
        ? `${stamp}F`
        : `${latestFull?.label ?? stamp + "F"}_${stamp}D`;

    const newSet: MockBackupSet = {
      id: `bset_${Date.now()}`,
      label,
      type: actualType,
      parentLabel: actualType === "diff" ? latestFull?.label : undefined,
      startedAt: now.toISOString(),
      stoppedAt: new Date(now.getTime() + (actualType === "full" ? 142000 : 38000)).toISOString(),
      sizeLabel: actualType === "full" ? "790.4 MB" : "68.5 MB",
      walStart: "000000010000001400000041",
      walStop: "000000010000001400000044",
    };

    const newRun: MockBackupRun = {
      id: `brun_${Date.now()}`,
      requestedType: type,
      actualType,
      source: "manual",
      status: "succeeded",
      backupLabel: label,
      startedAt: now.toISOString(),
      durationSec: actualType === "full" ? 142 : 38,
      summary: `Manual ${actualType === "full" ? "Full" : "Differential"} backup verified in repository`,
    };

    updateServerWorkspace(server, (ws) => ({
      ...ws,
      backupSets: [newSet, ...ws.backupSets],
      backupRuns: [newRun, ...ws.backupRuns],
      auditEvents: pushAudit(
        ws,
        "backup.manual.succeeded",
        `stanza:${ws.backupRepo.stanza}`,
        `Manual ${actualType.toUpperCase()} backup generated set ${label} (${newSet.sizeLabel})`
      ),
    }));

    return newRun;
  }

  function updateBackupRepo(server: MockServer, patch: Partial<MockBackupRepository>) {
    updateServerWorkspace(server, (ws) => ({
      ...ws,
      backupRepo: { ...ws.backupRepo, ...patch, verifiedAt: new Date().toISOString() },
      auditEvents: pushAudit(
        ws,
        "backup.config.updated",
        `stanza:${patch.stanza ?? ws.backupRepo.stanza}`,
        `Updated pgBackRest repository / schedule settings`
      ),
    }));
  }

  function recordRestoreDrill(server: MockServer, backupSetId: string, notes: string) {
    const now = new Date().toISOString();
    updateServerWorkspace(server, (ws) => {
      const target = ws.backupSets.find((b) => b.id === backupSetId);
      return {
        ...ws,
        backupSets: ws.backupSets.map((b) =>
          b.id === backupSetId ? { ...b, verifiedDrillAt: now, verifiedDrillNotes: notes } : b
        ),
        auditEvents: pushAudit(
          ws,
          "backup.restore_drill.recorded",
          target?.label ?? backupSetId,
          `Recorded manual isolated restore verification: ${notes}`
        ),
      };
    });
  }

  function recordAudit(server: MockServer, action: string, target: string, detail: string) {
    updateServerWorkspace(server, (ws) => ({
      ...ws,
      auditEvents: pushAudit(ws, action, target, detail),
    }));
  }

  return (
    <WorkspaceContext.Provider
      value={{
        getWorkspace,
        createDatabase,
        createSchema,
        createRole,
        toggleRoleLogin,
        rotateRolePassword,
        applyRoleGrantTemplate,
        submitTicket,
        executeQueuedTicket,
        cancelQueuedTicket,
        recordQueryHistory,
        triggerManualBackup,
        updateBackupRepo,
        recordRestoreDrill,
        recordAudit,
        sqlDraft,
        setSqlDraft,
        ticketSeed,
        setTicketSeed,
      }}
    >
      {children}
    </WorkspaceContext.Provider>
  );
}

export function useMockWorkspace() {
  const context = useContext(WorkspaceContext);
  if (!context) {
    throw new Error("useMockWorkspace must be used inside MockWorkspaceProvider");
  }
  return context;
}
