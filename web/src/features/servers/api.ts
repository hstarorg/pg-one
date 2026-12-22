import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { request } from "@/shared/api/client";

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

export interface ManagedServer extends ServerDetails {
  id: string;
}

export interface ConnectionTestInput {
  serverId?: string;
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

export interface CreateServerInput {
  name: string;
  host: string;
  port: number;
  maintenanceDatabase: string;
  tlsMode: TlsMode;
  caCertRef?: string;
  adminUsername: string;
  adminPassword: string;
  queryConnectionEnabled: boolean;
  queryUsername?: string;
  queryPassword?: string;
}

export interface UpdateServerInput {
  name?: string;
  tlsMode?: TlsMode;
  caCertRef?: string;
  adminUsername?: string;
  adminPassword?: string;
  queryConnectionEnabled?: boolean;
  queryUsername?: string;
  queryPassword?: string;
}

const serversQueryKey = ["servers", "list"] as const;
const retiredServersQueryKey = ["servers", "retired"] as const;

interface RetiredServer {
  id: string;
  name: string;
  retiredAt: string;
}

export function useRetiredServers() {
  return useQuery({
    queryKey: retiredServersQueryKey,
    queryFn: async ({ signal }) =>
      (await request<{ servers: RetiredServer[] }>("/servers/retired", { signal })).servers,
  });
}
const recentServerStorageKey = "pg-one.recent-server-id";

export function serverPath(id: string) {
  return `/servers/${id}`;
}

export function formatServerAddress({ host, port }: Pick<ServerDetails, "host" | "port">) {
  const address = host.includes(":") && !host.startsWith("[") ? `[${host}]` : host;
  return `${address}:${port}`;
}

export async function listServers(signal?: AbortSignal): Promise<ManagedServer[]> {
  const res = await request<{ servers: ManagedServer[] }>("/servers", { signal });
  return res.servers ?? [];
}

export function testServerConnection(input: ConnectionTestInput, signal?: AbortSignal) {
  return request<ProbeDiagnostic>("/server-connection-tests", {
    method: "POST",
    data: input,
    signal,
  });
}

export function registerServer(input: CreateServerInput) {
  return request<ManagedServer>("/servers", {
    method: "POST",
    data: input,
  });
}

export function updateServerConfig(serverId: string, input: UpdateServerInput) {
  return request<ManagedServer>(`/servers/${encodeURIComponent(serverId)}`, {
    method: "PATCH",
    data: input,
  });
}

export interface ServerAuditEvent {
  id: string;
  actorType: "admin" | "scheduler" | "system";
  actor: string;
  action: string;
  outcome: "succeeded" | "failed";
  target: string;
  detail: string;
  createdAt: string;
}

export function retireServerConnection(serverId: string) {
  return request<void>(`/servers/${encodeURIComponent(serverId)}`, {
    method: "DELETE",
  });
}

export interface ServerAuditEventPage {
  events: ServerAuditEvent[];
  hasMore: boolean;
  nextCursor?: string;
}

export async function listServerAuditEventsPage(
  serverId: string,
  options?: { action?: string; outcome?: string; cursor?: string; limit?: number },
  signal?: AbortSignal,
): Promise<ServerAuditEventPage> {
  const params = new URLSearchParams();
  if (options?.action) params.set("action", options.action);
  if (options?.outcome) params.set("outcome", options.outcome);
  if (options?.cursor) params.set("cursor", options.cursor);
  params.set("limit", String(options?.limit ?? 40));
  const res = await request<{ events: ServerAuditEvent[]; hasMore?: boolean; nextCursor?: string }>(
    `/servers/${encodeURIComponent(serverId)}/audit-events?${params.toString()}`,
    { signal },
  );
  return {
    events: res.events ?? [],
    hasMore: Boolean(res.hasMore),
    nextCursor: res.nextCursor,
  };
}

export async function listServerAuditEvents(serverId: string, limit = 40, signal?: AbortSignal) {
  const page = await listServerAuditEventsPage(serverId, { limit }, signal);
  return page.events;
}

function readRecentServerId(): string | undefined {
  try {
    return localStorage.getItem(recentServerStorageKey) ?? undefined;
  } catch {
    return undefined;
  }
}

function saveRecentServerId(id: string | undefined) {
  try {
    if (id) {
      localStorage.setItem(recentServerStorageKey, id);
    } else {
      localStorage.removeItem(recentServerStorageKey);
    }
  } catch {
    // Ignore storage failures in restricted browser modes
  }
}

export function useServers(enabled: boolean, routeServerId?: string) {
  const queryClient = useQueryClient();
  const [recentId, setRecentId] = useState<string | undefined>(readRecentServerId);

  const query = useQuery({
    queryKey: serversQueryKey,
    queryFn: ({ signal }) => listServers(signal),
    enabled,
    staleTime: 15_000,
  });

  const servers = query.data ?? [];
  const routeServer = servers.find((server) => server.id === routeServerId);
  const currentServer = routeServer ?? servers.find((server) => server.id === recentId) ?? servers[0];
  const activeId = routeServer?.id;

  useEffect(() => {
    if (activeId && activeId !== recentId) {
      setRecentId(activeId);
      saveRecentServerId(activeId);
    }
  }, [activeId, recentId]);

  function upsertCachedServer(server: ManagedServer) {
    queryClient.setQueryData<ManagedServer[]>(serversQueryKey, (prev = []) => {
      const exists = prev.some((item) => item.id === server.id);
      if (exists) {
        return prev.map((item) => (item.id === server.id ? server : item));
      }
      return [...prev, server];
    });
    setRecentId(server.id);
    saveRecentServerId(server.id);
  }

  function removeCachedServer(serverId: string) {
    void queryClient.invalidateQueries({ queryKey: retiredServersQueryKey });
    queryClient.setQueryData<ManagedServer[]>(serversQueryKey, (prev = []) => {
      const next = prev.filter((item) => item.id !== serverId);
      if (recentId === serverId) {
        const fallback = next[0]?.id;
        setRecentId(fallback);
        saveRecentServerId(fallback);
      }
      return next;
    });
  }

  async function clearServersCache() {
    await queryClient.cancelQueries({ queryKey: ["servers"] });
    queryClient.removeQueries({ queryKey: ["servers"] });
  }

  return {
    servers,
    isLoading: enabled && query.isLoading,
    isError: query.isError,
    error: query.error,
    refetch: query.refetch,
    routeServer,
    currentServer,
    upsertCachedServer,
    removeCachedServer,
    clearServersCache,
  };
}
