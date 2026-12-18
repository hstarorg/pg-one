import { request } from "@/shared/api/client";

export interface ClusterRoleSummary {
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
}

export interface RoleGrantItem {
  id: string;
  scope: "DATABASE" | "SCHEMA" | "TABLE" | "VIEW" | "SEQUENCE" | "DEFAULT PRIVILEGES";
  databaseName: string;
  schemaName?: string;
  objectName?: string;
  creatorRole?: string;
  objectKind?: "TABLES" | "SEQUENCES";
  target: string;
  privileges: string[];
  source: "direct" | "inherited" | "owner" | "PUBLIC";
}

export interface RoleDatabaseSetting {
  databaseName?: string;
  setting: string;
}

export interface ClusterRoleDetail extends ClusterRoleSummary {
  databaseSettings?: RoleDatabaseSetting[];
  grants: RoleGrantItem[];
}

export interface CreateRoleInput {
  name: string;
  canLogin: boolean;
  password?: string;
  memberOf?: string;
}

export interface ResetRolePasswordResponse {
  roleName: string;
  generatedPassword?: string;
}

export type AppRoleTemplate = "app_owner" | "app_rw" | "app_ro";
export type GrantScopeMode = "schema" | "database";

export interface ApplyGrantTemplateInput {
  databaseName: string;
  scope: GrantScopeMode;
  schemaName?: string;
  createSchemaIfMissing?: boolean;
  template: AppRoleTemplate;
  includeDefaultPrivileges: boolean;
  creatorRole?: string;
  strictIsolation?: boolean;
  bindSearchPath?: boolean;
}

export interface RevokeGrantInput {
  scope: RoleGrantItem["scope"] | "DATABASE_PUBLIC" | "SCHEMA_PUBLIC";
  databaseName: string;
  schemaName?: string;
  objectName?: string;
  creatorRole?: string;
  objectKind?: string;
  privileges?: string[];
}

export async function listServerRoles(serverId: string, signal?: AbortSignal) {
  const res = await request<{ roles: ClusterRoleSummary[] }>(`/servers/${encodeURIComponent(serverId)}/roles`, {
    signal,
  });
  return res.roles ?? [];
}

export function getServerRole(serverId: string, roleOid: number | string, signal?: AbortSignal) {
  return request<ClusterRoleDetail>(
    `/servers/${encodeURIComponent(serverId)}/roles/${encodeURIComponent(String(roleOid))}`,
    { signal },
  );
}

export function createServerRole(serverId: string, input: CreateRoleInput) {
  return request<ClusterRoleDetail>(`/servers/${encodeURIComponent(serverId)}/roles`, {
    method: "POST",
    data: input,
  });
}

export function updateServerRoleLogin(serverId: string, roleOid: number, canLogin: boolean) {
  return request<ClusterRoleDetail>(`/servers/${encodeURIComponent(serverId)}/roles/${roleOid}`, {
    method: "PATCH",
    data: { canLogin },
  });
}

export function resetServerRolePassword(serverId: string, roleOid: number, password?: string) {
  return request<ResetRolePasswordResponse>(
    `/servers/${encodeURIComponent(serverId)}/roles/${roleOid}/password-reset`,
    {
      method: "POST",
      data: password ? { password } : {},
    },
  );
}

export function grantServerRoleMembership(serverId: string, roleOid: number, groupRole: string) {
  return request<ClusterRoleDetail>(`/servers/${encodeURIComponent(serverId)}/roles/${roleOid}/memberships`, {
    method: "POST",
    data: { groupRole },
  });
}

export function revokeServerRoleMembership(serverId: string, roleOid: number, groupRole: string) {
  return request<ClusterRoleDetail>(
    `/servers/${encodeURIComponent(serverId)}/roles/${roleOid}/memberships/${encodeURIComponent(groupRole)}`,
    {
      method: "DELETE",
    },
  );
}

export function applyServerRoleGrantTemplate(
  serverId: string,
  roleOid: number,
  input: ApplyGrantTemplateInput,
) {
  return request<ClusterRoleDetail>(`/servers/${encodeURIComponent(serverId)}/roles/${roleOid}/grant-templates`, {
    method: "POST",
    data: input,
  });
}

export function revokeServerRoleGrant(serverId: string, roleOid: number, input: RevokeGrantInput) {
  return request<ClusterRoleDetail>(`/servers/${encodeURIComponent(serverId)}/roles/${roleOid}/revocations`, {
    method: "POST",
    data: input,
  });
}
