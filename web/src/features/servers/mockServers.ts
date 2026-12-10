import { useEffect, useState } from "react";

export type TlsMode = "disable" | "prefer" | "require" | "verify-ca" | "verify-full";

export const TLS_MODES: { value: TlsMode; label: string; description: string }[] = [
  { value: "prefer", label: "prefer", description: "Try TLS first, fall back to unencrypted" },
  { value: "require", label: "require", description: "Encrypt connection without verifying CA" },
  { value: "verify-ca", label: "verify-ca", description: "Encrypt and verify server certificate CA" },
  { value: "verify-full", label: "verify-full", description: "Encrypt, verify CA and match server hostname" },
  { value: "disable", label: "disable", description: "Plain TCP without encryption (local/trusted networks)" },
];

export type ProbeStageStatus = "ok" | "warning" | "error" | "skipped";

export interface ProbeDiagnostic {
  overall: "ok" | "error";
  checkedAt: string;
  latencyMs: number;
  pgVersion?: string;
  systemIdentifier?: string;
  errorStage?: "network" | "tls" | "auth" | "database";
  errorMessage?: string;
  stages: {
    network: { status: ProbeStageStatus; detail: string };
    tls: { status: ProbeStageStatus; detail: string };
    adminAuth: { status: ProbeStageStatus; detail: string };
    queryAuth: { status: ProbeStageStatus; detail: string };
  };
  capabilities: {
    admin: { enabled: boolean; detail: string };
    query: { enabled: boolean; detail: string };
    backup: { enabled: boolean; detail: string };
  };
}

export interface ServerDetails {
  name: string;
  host: string;
  port: number;
  maintenanceDatabase: string;
  tlsMode: TlsMode;
  caCertRef?: string;
  adminUsername: string;
  hasAdminPassword: boolean;
  queryConnectionEnabled: boolean;
  queryUsername?: string;
  hasQueryPassword?: boolean;
  probe?: ProbeDiagnostic;
}

export interface MockServer extends ServerDetails {
  id: string;
}

export interface ConnectionTestInput {
  host: string;
  port: number;
  maintenanceDatabase: string;
  tlsMode: TlsMode;
  caCertRef?: string;
  adminUsername: string;
  adminPassword?: string;
  queryConnectionEnabled: boolean;
  queryUsername?: string;
  queryPassword?: string;
}

interface ServerState {
  servers: MockServer[];
  recentId?: string;
}

const storageKey = "pg-one.mock-servers";

export function serverPath(id: string) {
  return `/servers/${id}`;
}

export function formatServerAddress({ host, port }: Pick<ServerDetails, "host" | "port">) {
  const address = host.includes(":") && !host.startsWith("[") ? `[${host}]` : host;
  return `${address}:${port}`;
}

function normalizeServer(raw: Partial<MockServer> & { id: string; name: string; host: string; port: number }): MockServer {
  return {
    id: raw.id,
    name: raw.name,
    host: raw.host,
    port: Number(raw.port) || 5432,
    maintenanceDatabase: raw.maintenanceDatabase || "postgres",
    tlsMode: raw.tlsMode || "prefer",
    caCertRef: raw.caCertRef,
    adminUsername: raw.adminUsername || "postgres",
    hasAdminPassword: raw.hasAdminPassword ?? true,
    queryConnectionEnabled: raw.queryConnectionEnabled ?? false,
    queryUsername: raw.queryUsername,
    hasQueryPassword: raw.hasQueryPassword,
    probe: raw.probe,
  };
}

function hashSeed(input: string): number {
  let hash = 2166136261;
  for (let i = 0; i < input.length; i++) {
    hash ^= input.charCodeAt(i);
    hash = Math.imul(hash, 16777619);
  }
  return hash >>> 0;
}

export function simulateConnectionProbe(input: ConnectionTestInput): ProbeDiagnostic {
  const checkedAt = new Date().toISOString();
  const hostLower = input.host.toLowerCase();
  const address = formatServerAddress(input);
  const seed = hashSeed(`${address}/${input.maintenanceDatabase}`);
  const latencyMs = 8 + (seed % 26);

  // Allow deterministic failure simulation via host/role/cert keywords so every diagnostic state can be previewed
  if (hostLower.includes("unreachable") || hostLower.includes("timeout") || input.port === 65535) {
    return {
      overall: "error",
      checkedAt,
      latencyMs: 3004,
      errorStage: "network",
      errorMessage: `Dial TCP ${address}: connection timed out after 3s. Check host reachability and firewall rules.`,
      stages: {
        network: { status: "error", detail: `No TCP response from ${address}` },
        tls: { status: "skipped", detail: "Not reached" },
        adminAuth: { status: "skipped", detail: "Not reached" },
        queryAuth: { status: "skipped", detail: "Not reached" },
      },
      capabilities: {
        admin: { enabled: false, detail: "Unavailable until connection succeeds" },
        query: { enabled: false, detail: "Unavailable until connection succeeds" },
        backup: { enabled: false, detail: "Pending pgBackRest repository configuration" },
      },
    };
  }

  if ((input.tlsMode === "verify-ca" || input.tlsMode === "verify-full") && !input.caCertRef?.trim()) {
    return {
      overall: "error",
      checkedAt,
      latencyMs,
      errorStage: "tls",
      errorMessage: `TLS mode "${input.tlsMode}" requires a trusted CA certificate bundle or system CA path.`,
      stages: {
        network: { status: "ok", detail: `TCP connected to ${address} (${latencyMs} ms)` },
        tls: { status: "error", detail: "x509: certificate signed by unknown authority (no CA provided)" },
        adminAuth: { status: "skipped", detail: "Aborted before authentication" },
        queryAuth: { status: "skipped", detail: "Aborted before authentication" },
      },
      capabilities: {
        admin: { enabled: false, detail: "Blocked by TLS verification failure" },
        query: { enabled: false, detail: "Blocked by TLS verification failure" },
        backup: { enabled: false, detail: "Pending pgBackRest repository configuration" },
      },
    };
  }

  if (!input.adminPassword || input.adminPassword === "wrong" || input.adminUsername.toLowerCase() === "denied") {
    return {
      overall: "error",
      checkedAt,
      latencyMs,
      errorStage: "auth",
      errorMessage: `FATAL: password authentication failed for user "${input.adminUsername}" (SQLSTATE 28P01).`,
      stages: {
        network: { status: "ok", detail: `TCP connected to ${address} (${latencyMs} ms)` },
        tls: {
          status: "ok",
          detail: input.tlsMode === "disable" ? "Plain TCP (TLS disabled)" : `TLS 1.3 negotiated (${input.tlsMode})`,
        },
        adminAuth: { status: "error", detail: `Role "${input.adminUsername}" rejected by pg_hba / SCRAM-SHA-256` },
        queryAuth: { status: "skipped", detail: "Skipped after admin authentication failed" },
      },
      capabilities: {
        admin: { enabled: false, detail: "Authentication failed" },
        query: { enabled: false, detail: "Authentication failed" },
        backup: { enabled: false, detail: "Pending pgBackRest repository configuration" },
      },
    };
  }

  const sysIdHigh = 7340000000 + (seed % 90000000);
  const sysIdLow = 100000000 + ((seed >> 5) % 899999999);
  const systemIdentifier = `${sysIdHigh}${sysIdLow}`;
  const minorVersions = ["17.4", "16.8", "15.12"];
  const pgVersion = `PostgreSQL ${minorVersions[seed % minorVersions.length]}`;

  const queryConfigured = input.queryConnectionEnabled && Boolean(input.queryUsername?.trim());
  const queryAuthFailed = queryConfigured && (!input.queryPassword || input.queryPassword === "wrong");

  return {
    overall: queryAuthFailed ? "error" : "ok",
    checkedAt,
    latencyMs,
    pgVersion,
    systemIdentifier,
    ...(queryAuthFailed
      ? {
          errorStage: "auth" as const,
          errorMessage: `Query connection failed: password authentication failed for role "${input.queryUsername}" (SQLSTATE 28P01).`,
        }
      : {}),
    stages: {
      network: { status: "ok", detail: `TCP connected to ${address} (${latencyMs} ms)` },
      tls: {
        status: input.tlsMode === "disable" ? "warning" : "ok",
        detail:
          input.tlsMode === "disable"
            ? "Unencrypted TCP session (tls_mode=disable)"
            : `TLS 1.3 negotiated (${input.tlsMode}${input.caCertRef ? ", custom CA" : ""})`,
      },
      adminAuth: {
        status: "ok",
        detail: `Authenticated as "${input.adminUsername}" on database "${input.maintenanceDatabase}" (CREATEROLE, CREATEDB)`,
      },
      queryAuth: !input.queryConnectionEnabled
        ? {
            status: "warning",
            detail: "Not configured yet — catalog loads via admin role; configure a read-only role before opening SQL workbench",
          }
        : queryAuthFailed
          ? { status: "error", detail: `Authentication failed for query role "${input.queryUsername}"` }
          : {
              status: "ok",
              detail: `Authenticated as "${input.queryUsername}" (READ ONLY session verified)`,
            },
    },
    capabilities: {
      admin: {
        enabled: true,
        detail: `Databases, schemas, roles & DDL/DML tickets via "${input.adminUsername}"`,
      },
      query: queryConfigured && !queryAuthFailed
        ? {
            enabled: true,
            detail: `SQL workbench & table data preview isolated under "${input.queryUsername}"`,
          }
        : {
            enabled: false,
            detail: "Configure a dedicated low-privilege query role in Server Settings to enable SQL workbench",
          },
      backup: {
        enabled: false,
        detail: "Not configured — set up pgBackRest stanza and repository after registering",
      },
    },
  };
}

function readServers(): ServerState {
  try {
    const saved = localStorage.getItem(storageKey);
    const state = saved ? (JSON.parse(saved) as ServerState | null) : null;
    if (Array.isArray(state?.servers)) {
      return {
        recentId: state.recentId,
        servers: state.servers
          .filter((item): item is MockServer => Boolean(item && item.id && item.name && item.host))
          .map(normalizeServer),
      };
    }
  } catch {
    // The mock can still run when browser storage is unavailable.
  }
  return { servers: [] };
}

export function useMockServers(routeServerId?: string) {
  const [state, setState] = useState(readServers);
  const routeServer = state.servers.find((server) => server.id === routeServerId);
  const currentServer = routeServer ?? state.servers.find((server) => server.id === state.recentId) ?? state.servers[0];
  const activeId = routeServer?.id;

  useEffect(() => {
    if (activeId) {
      setState((previous) => (previous.recentId === activeId ? previous : { ...previous, recentId: activeId }));
    }
  }, [activeId]);

  useEffect(() => {
    try {
      localStorage.setItem(storageKey, JSON.stringify(state));
    } catch {
      // Changes remain available in memory for this page session.
    }
  }, [state]);

  function addServer(details: ServerDetails) {
    const id = crypto.getRandomValues(new Uint32Array(4)).join("-");
    const server: MockServer = { id, ...details };
    setState((previous) => ({ servers: [...previous.servers, server], recentId: id }));
    return server;
  }

  function updateServer(id: string, patch: Partial<ServerDetails>) {
    setState((previous) => ({
      ...previous,
      servers: previous.servers.map((server) => (server.id === id ? { ...server, ...patch } : server)),
    }));
  }

  function removeServer(id: string) {
    setState((previous) => {
      const nextServers = previous.servers.filter((server) => server.id !== id);
      const nextRecent = previous.recentId === id ? nextServers[0]?.id : previous.recentId;
      return { servers: nextServers, recentId: nextRecent };
    });
  }

  return { servers: state.servers, routeServer, currentServer, addServer, updateServer, removeServer };
}
