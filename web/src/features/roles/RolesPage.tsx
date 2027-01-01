import { useEffect, useMemo, useState, type FormEvent } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { useNavigate, useParams } from "react-router";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { copyToClipboard } from "@/shared/ui/clipboard";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { listDatabaseSchemas, listServerDatabases } from "../catalog/api";
import { serverPath, type ManagedServer } from "../servers/api";
import {
  applyServerRoleGrantTemplate,
  createServerRole,
  getServerRole,
  grantServerRoleMembership,
  listServerRoles,
  resetServerRolePassword,
  revokeServerRoleGrant,
  revokeServerRoleMembership,
  updateServerRoleLogin,
  type AppRoleTemplate,
  type RoleDatabaseSetting,
  type RoleGrantItem,
} from "./api";

const WHOLE_DB_VALUE = "__whole_database__";
const NEW_SCHEMA_VALUE = "__create_new_schema__";

export function RolesPage({ server }: { server: ManagedServer }) {
  const { t } = useTranslation();
  const { roleOid } = useParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const base = serverPath(server.id);

  // 1. Live Cluster Roles
  const rolesQueryKey = ["roles", server.id, "list"] as const;
  const rolesQuery = useQuery({
    queryKey: rolesQueryKey,
    queryFn: ({ signal }) => listServerRoles(server.id, signal),
    staleTime: 10_000,
  });
  const roles = rolesQuery.data ?? [];

  const selectedSummary = useMemo(
    () =>
      (roleOid ? roles.find((r) => String(r.oid) === roleOid) : undefined) ??
      roles.find((r) => !r.isSuperuser) ??
      roles[0],
    [roleOid, roles],
  );

  // 2. Selected Role Detail + Live PostgreSQL ACL Grants + Bound Role Settings
  const roleDetailQuery = useQuery({
    queryKey: ["roles", server.id, "detail", selectedSummary?.oid] as const,
    queryFn: ({ signal }) => getServerRole(server.id, selectedSummary!.oid, signal),
    enabled: Boolean(selectedSummary?.oid),
    staleTime: 8_000,
  });

  const selectedRole = roleDetailQuery.data ?? (selectedSummary ? { ...selectedSummary, grants: [] } : undefined);

  // 3. Connectable Databases & Schemas for Grant Template Dialog
  const dbsQuery = useQuery({
    queryKey: ["catalog", server.id, "databases"] as const,
    queryFn: ({ signal }) => listServerDatabases(server.id, signal),
    staleTime: 10_000,
  });
  const connectableDbs = useMemo(
    () => (dbsQuery.data?.databases ?? []).filter((d) => !d.isTemplate && d.connectable),
    [dbsQuery.data?.databases],
  );

  // Create Role Modal state
  const [createOpen, setCreateOpen] = useState(false);
  const [roleName, setRoleName] = useState("");
  const [newRoleCanLogin, setNewRoleCanLogin] = useState(true);
  const [initialPassword, setInitialPassword] = useState("");
  const [showInitialPassword, setShowInitialPassword] = useState(false);
  const [passwordCopied, setPasswordCopied] = useState(false);
  const [creating, setCreating] = useState(false);
  const [createError, setCreateError] = useState("");

  // Role Membership state
  const [membershipSelection, setMembershipSelection] = useState<string>("");
  const [mutatingMembership, setMutatingMembership] = useState<string | null>(null);

  // Reset Password Modal state
  const [resetOpen, setResetOpen] = useState(false);
  const [customResetPassword, setCustomResetPassword] = useState("");
  const [resetting, setResetting] = useState(false);
  const [resetError, setResetError] = useState("");

  // Grant Template Modal state (3 templates: app_owner | app_rw | app_ro + schema vs whole-db scope)
  const [grantOpen, setGrantOpen] = useState(false);
  const [grantDbName, setGrantDbName] = useState("");
  const [grantSchemaSelection, setGrantSchemaSelection] = useState<string>("public");
  const [newSchemaInput, setNewSchemaInput] = useState("");
  const [grantTemplate, setGrantTemplate] = useState<AppRoleTemplate>("app_rw");
  const [strictIsolation, setStrictIsolation] = useState(true);
  const [bindSearchPath, setBindSearchPath] = useState(true);
  const [includeDefaults, setIncludeDefaults] = useState(true);
  const [defaultCreatorRole, setDefaultCreatorRole] = useState(server.adminUsername);
  const [granting, setGranting] = useState(false);
  const [grantError, setGrantError] = useState("");

  // Revoke, PUBLIC lock & expanded object details state
  const [togglingLogin, setTogglingLogin] = useState(false);
  const [revokingGrantId, setRevokingGrantId] = useState<string | null>(null);
  const [lockingPublicDb, setLockingPublicDb] = useState<string | null>(null);
  const [expandedObjectSchemas, setExpandedObjectSchemas] = useState<Record<string, boolean>>({});

  const [feedbackBanner, setFeedbackBanner] = useState("");
  const [errorBanner, setErrorBanner] = useState("");

  useEffect(() => {
    if (!grantDbName && connectableDbs.length > 0) {
      setGrantDbName(connectableDbs[0]!.name);
    }
  }, [connectableDbs, grantDbName]);

  const targetDbObj = connectableDbs.find((d) => d.name === grantDbName) ?? connectableDbs[0];
  const schemasQuery = useQuery({
    queryKey: ["catalog", server.id, "db", targetDbObj?.id, "schemas"] as const,
    queryFn: ({ signal }) => listDatabaseSchemas(server.id, targetDbObj!.id, signal),
    enabled: Boolean(grantOpen && targetDbObj?.id),
    staleTime: 10_000,
  });

  const availableSchemas = useMemo(() => {
    const list = (schemasQuery.data ?? []).filter((s) => !s.isSystem);
    return list.length > 0 ? list : [{ oid: 2200, name: "public", owner: server.adminUsername }];
  }, [schemasQuery.data, server.adminUsername]);

  const isWholeDbScope = grantSchemaSelection === WHOLE_DB_VALUE;
  const isCreatingNewSchema = grantSchemaSelection === NEW_SCHEMA_VALUE;
  const effectiveSchemaName = isCreatingNewSchema ? newSchemaInput.trim() : grantSchemaSelection;

  // Auto-select schema owner as defaultCreatorRole when applying app_rw / app_ro on an existing schema
  useEffect(() => {
    if (!isWholeDbScope && !isCreatingNewSchema) {
      const matchedSchema = availableSchemas.find((s) => s.name === grantSchemaSelection);
      if (matchedSchema?.owner) {
        setDefaultCreatorRole(matchedSchema.owner);
      }
    }
  }, [availableSchemas, grantSchemaSelection, isCreatingNewSchema, isWholeDbScope]);

  // If user switches away from app_owner while "+ Create new schema" was selected, revert to first existing schema
  useEffect(() => {
    if (grantTemplate !== "app_owner" && grantSchemaSelection === NEW_SCHEMA_VALUE) {
      setGrantSchemaSelection(availableSchemas[0]?.name ?? "public");
    }
  }, [availableSchemas, grantSchemaSelection, grantTemplate]);

  async function refreshRolesAndAudit(targetOid?: number) {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ["roles", server.id] }),
      queryClient.invalidateQueries({ queryKey: ["catalog", server.id] }),
      queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] }),
    ]);
    if (targetOid) {
      await queryClient.invalidateQueries({ queryKey: ["roles", server.id, "detail", targetOid] });
    }
  }

  function generateRandomClientPassword() {
    const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789";
    const arr = new Uint32Array(20);
    crypto.getRandomValues(arr);
    let out = "pg1_";
    for (const v of arr) {
      out += alphabet[v % alphabet.length];
    }
    return out;
  }

  const assignableGroupRoles = useMemo(() => {
    if (!selectedRole) return [];
    const currentMemberships = new Set(selectedRole.memberOf);
    return roles
      .filter((r) => !r.isSuperuser && r.name !== selectedRole.name && !currentMemberships.has(r.name))
      .sort((a, b) => Number(a.canLogin) - Number(b.canLogin) || a.name.localeCompare(b.name));
  }, [roles, selectedRole]);

  useEffect(() => {
    if (assignableGroupRoles.length === 0) {
      setMembershipSelection("");
    } else if (!assignableGroupRoles.some((r) => r.name === membershipSelection)) {
      setMembershipSelection(assignableGroupRoles[0]!.name);
    }
  }, [assignableGroupRoles, membershipSelection]);

  async function handleCreateRole(e: FormEvent) {
    e.preventDefault();
    const trimmed = roleName.trim();
    if (!trimmed) return;
    setCreateError("");
    setCreating(true);
    try {
      const created = await createServerRole(server.id, {
        name: trimmed,
        canLogin: newRoleCanLogin,
        password: newRoleCanLogin ? initialPassword : undefined,
      });
      await refreshRolesAndAudit(created.oid);
      setCreateOpen(false);
      setRoleName("");
      setNewRoleCanLogin(true);
      setInitialPassword("");
      setShowInitialPassword(false);
      setPasswordCopied(false);
      setErrorBanner("");
      setFeedbackBanner(
        newRoleCanLogin
          ? t("roles.feedback.createdLogin", { name: created.name })
          : t("roles.feedback.createdGroup", { name: created.name }),
      );
      navigate(`${base}/roles/${created.oid}`);
    } catch (cause) {
      setCreateError(errorMessage(cause));
    } finally {
      setCreating(false);
    }
  }

  async function handleGrantMembership() {
    if (!selectedRole || selectedRole.isSuperuser || !membershipSelection) return;
    setErrorBanner("");
    setMutatingMembership(membershipSelection);
    try {
      const updated = await grantServerRoleMembership(server.id, selectedRole.oid, membershipSelection);
      queryClient.setQueryData(["roles", server.id, "detail", selectedRole.oid], updated);
      await refreshRolesAndAudit(selectedRole.oid);
      setFeedbackBanner(t("roles.feedback.membershipAdded", { role: selectedRole.name, group: membershipSelection }));
    } catch (cause) {
      setErrorBanner(errorMessage(cause));
    } finally {
      setMutatingMembership(null);
    }
  }

  async function handleRevokeMembership(groupRole: string) {
    if (!selectedRole || selectedRole.isSuperuser) return;
    setErrorBanner("");
    setMutatingMembership(groupRole);
    try {
      const updated = await revokeServerRoleMembership(server.id, selectedRole.oid, groupRole);
      queryClient.setQueryData(["roles", server.id, "detail", selectedRole.oid], updated);
      await refreshRolesAndAudit(selectedRole.oid);
      setFeedbackBanner(t("roles.feedback.membershipRevoked", { role: selectedRole.name, group: groupRole }));
    } catch (cause) {
      setErrorBanner(errorMessage(cause));
    } finally {
      setMutatingMembership(null);
    }
  }

  async function handleToggleLogin() {
    if (!selectedRole || selectedRole.isSuperuser) return;
    const nextCanLogin = !selectedRole.canLogin;
    setErrorBanner("");
    setTogglingLogin(true);
    try {
      await updateServerRoleLogin(server.id, selectedRole.oid, nextCanLogin);
      await refreshRolesAndAudit(selectedRole.oid);
      setFeedbackBanner(
        !nextCanLogin
          ? t("roles.feedback.loginDisabled", { name: selectedRole.name })
          : t("roles.feedback.loginEnabled", { name: selectedRole.name }),
      );
    } catch (cause) {
      setErrorBanner(errorMessage(cause));
    } finally {
      setTogglingLogin(false);
    }
  }

  async function handleResetPassword(e: FormEvent) {
    e.preventDefault();
    if (!selectedRole) return;
    setResetError("");
    setResetting(true);
    try {
      const res = await resetServerRolePassword(
        server.id,
        selectedRole.oid,
        customResetPassword.trim() || undefined,
      );
      await refreshRolesAndAudit(selectedRole.oid);
      setResetOpen(false);
      setCustomResetPassword("");
      setErrorBanner("");
      if (res.generatedPassword) {
        setFeedbackBanner(
          t("roles.feedback.passwordGenerated", { name: res.roleName, password: res.generatedPassword }),
        );
      } else {
        setFeedbackBanner(t("roles.feedback.passwordUpdated", { name: res.roleName }));
      }
    } catch (cause) {
      setResetError(errorMessage(cause));
    } finally {
      setResetting(false);
    }
  }

  async function handleApplyGrant(e: FormEvent) {
    e.preventDefault();
    if (!selectedRole || !grantDbName) return;
    if (!isWholeDbScope && !effectiveSchemaName) {
      setGrantError(t("roles.feedback.schemaRequired"));
      return;
    }

    setGrantError("");
    setGranting(true);
    try {
      await applyServerRoleGrantTemplate(server.id, selectedRole.oid, {
        databaseName: grantDbName,
        scope: isWholeDbScope ? "database" : "schema",
        schemaName: isWholeDbScope ? undefined : effectiveSchemaName,
        createSchemaIfMissing: isCreatingNewSchema,
        template: grantTemplate,
        includeDefaultPrivileges: grantTemplate !== "app_owner" && includeDefaults,
        creatorRole: grantTemplate !== "app_owner" && includeDefaults ? defaultCreatorRole : undefined,
        strictIsolation,
        bindSearchPath: !isWholeDbScope && bindSearchPath,
      });
      await refreshRolesAndAudit(selectedRole.oid);
      setGrantOpen(false);
      setNewSchemaInput("");
      setErrorBanner("");
      const scopeLabel = isWholeDbScope
        ? t("roles.feedback.scopeAllSchemas", { db: grantDbName })
        : `${grantDbName}.${effectiveSchemaName}`;
      setFeedbackBanner(
        t("roles.feedback.grantApplied", { template: grantTemplate, scope: scopeLabel, role: selectedRole.name }),
      );
    } catch (cause) {
      setGrantError(errorMessage(cause));
    } finally {
      setGranting(false);
    }
  }

  async function handleRevokeDirectGrant(g: RoleGrantItem) {
    if (!selectedRole || g.source !== "direct") return;
    setErrorBanner("");
    setRevokingGrantId(g.id);
    try {
      const updated = await revokeServerRoleGrant(server.id, selectedRole.oid, {
        scope: g.scope,
        databaseName: g.databaseName,
        schemaName: g.schemaName,
        objectName: g.objectName,
        creatorRole: g.creatorRole,
        objectKind: g.objectKind,
        privileges: g.privileges,
      });
      queryClient.setQueryData(["roles", server.id, "detail", selectedRole.oid], updated);
      await queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] });

      const remainingSources = updated.grants
        .filter((item) => item.scope === g.scope && item.target === g.target && item.source !== "direct")
        .map((item) => item.source);

      if (remainingSources.length > 0) {
        setFeedbackBanner(
          t("roles.feedback.revokedRetained", {
            scope: g.scope,
            target: g.target,
            role: selectedRole.name,
            sources: remainingSources.join(", "),
          }),
        );
      } else {
        setFeedbackBanner(
          t("roles.feedback.revokedDirect", {
            scope: g.scope,
            privileges: g.privileges.join(", "),
            target: g.target,
          }),
        );
      }
    } catch (cause) {
      setErrorBanner(errorMessage(cause));
    } finally {
      setRevokingGrantId(null);
    }
  }

  async function handleLockPublicDatabase(databaseName: string) {
    if (!selectedRole) return;
    setErrorBanner("");
    setLockingPublicDb(databaseName);
    try {
      const updated = await revokeServerRoleGrant(server.id, selectedRole.oid, {
        scope: "DATABASE_PUBLIC",
        databaseName,
      });
      queryClient.setQueryData(["roles", server.id, "detail", selectedRole.oid], updated);
      await queryClient.invalidateQueries({ queryKey: ["servers", server.id, "audit-events"] });
      setFeedbackBanner(t("roles.feedback.lockedPublic", { db: databaseName }));
    } catch (cause) {
      setErrorBanner(errorMessage(cause));
    } finally {
      setLockingPublicDb(null);
    }
  }

  const databaseAccessGroups = useMemo(
    () => buildDatabaseAccessGroups(selectedRole?.grants ?? [], selectedRole?.databaseSettings ?? []),
    [selectedRole?.grants, selectedRole?.databaseSettings],
  );

  const explicitDbGroups = useMemo(
    () => databaseAccessGroups.filter((g) => !g.isPurePublicExposure),
    [databaseAccessGroups],
  );
  const publicOnlyDbGroups = useMemo(
    () => databaseAccessGroups.filter((g) => g.isPurePublicExposure),
    [databaseAccessGroups],
  );

  const creatorRoleOptions = useMemo(() => {
    const names = roles.map((r) => r.name);
    return names.includes(server.adminUsername) ? names : [server.adminUsername, ...names];
  }, [roles, server.adminUsername]);

  const previewManifestLines = useMemo(() => {
    const roleIdent = `"${selectedRole?.name ?? "app_role"}"`;
    const dbIdent = `"${grantDbName || "app_db"}"`;
    const schIdent = `"${effectiveSchemaName || "app_schema"}"`;
    const lines: string[] = [];

    if (strictIsolation) {
      lines.push(`REVOKE CONNECT ON DATABASE ${dbIdent} FROM PUBLIC;`);
      lines.push(`REVOKE CREATE, USAGE ON SCHEMA "public" FROM PUBLIC;`);
    }
    lines.push(`GRANT CONNECT ON DATABASE ${dbIdent} TO ${roleIdent};`);

    if (grantTemplate === "app_owner") {
      if (isWholeDbScope) {
        lines.push(`ALTER DATABASE ${dbIdent} OWNER TO ${roleIdent};`);
        lines.push(`GRANT CREATE, TEMPORARY ON DATABASE ${dbIdent} TO ${roleIdent};`);
        for (const s of availableSchemas) {
          lines.push(`ALTER SCHEMA "${s.name}" OWNER TO ${roleIdent};`);
        }
      } else {
        if (isCreatingNewSchema) {
          lines.push(`CREATE SCHEMA IF NOT EXISTS ${schIdent} AUTHORIZATION ${roleIdent};`);
        }
        lines.push(`ALTER SCHEMA ${schIdent} OWNER TO ${roleIdent};`);
        lines.push(`GRANT USAGE, CREATE ON SCHEMA ${schIdent} TO ${roleIdent};`);
        lines.push(`GRANT ALL PRIVILEGES ON ALL TABLES IN SCHEMA ${schIdent} TO ${roleIdent};`);
        lines.push(`GRANT ALL PRIVILEGES ON ALL SEQUENCES IN SCHEMA ${schIdent} TO ${roleIdent};`);
      }
    } else if (grantTemplate === "app_rw") {
      const targets = isWholeDbScope ? availableSchemas.map((s) => `"${s.name}"`) : [schIdent];
      for (const t of targets) {
        lines.push(`GRANT USAGE ON SCHEMA ${t} TO ${roleIdent};`);
        lines.push(`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ${t} TO ${roleIdent};`);
        lines.push(`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA ${t} TO ${roleIdent};`);
      }
      if (includeDefaults) {
        const scopeClause = isWholeDbScope ? "" : ` IN SCHEMA ${schIdent}`;
        lines.push(
          `ALTER DEFAULT PRIVILEGES FOR ROLE "${defaultCreatorRole}"${scopeClause}\n  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO ${roleIdent};`,
        );
        lines.push(
          `ALTER DEFAULT PRIVILEGES FOR ROLE "${defaultCreatorRole}"${scopeClause}\n  GRANT USAGE, SELECT ON SEQUENCES TO ${roleIdent};`,
        );
      }
    } else {
      const targets = isWholeDbScope ? availableSchemas.map((s) => `"${s.name}"`) : [schIdent];
      for (const t of targets) {
        lines.push(`GRANT USAGE ON SCHEMA ${t} TO ${roleIdent};`);
        lines.push(`GRANT SELECT ON ALL TABLES IN SCHEMA ${t} TO ${roleIdent};`);
        lines.push(`GRANT SELECT ON ALL SEQUENCES IN SCHEMA ${t} TO ${roleIdent};`);
      }
      if (includeDefaults) {
        const scopeClause = isWholeDbScope ? "" : ` IN SCHEMA ${schIdent}`;
        lines.push(
          `ALTER DEFAULT PRIVILEGES FOR ROLE "${defaultCreatorRole}"${scopeClause}\n  GRANT SELECT ON TABLES TO ${roleIdent};`,
        );
      }
    }

    if (!isWholeDbScope && bindSearchPath && effectiveSchemaName) {
      lines.push(`ALTER ROLE ${roleIdent} IN DATABASE ${dbIdent} SET search_path = ${schIdent}, pg_catalog;`);
    }

    return lines;
  }, [
    availableSchemas,
    bindSearchPath,
    defaultCreatorRole,
    effectiveSchemaName,
    grantDbName,
    grantTemplate,
    includeDefaults,
    isCreatingNewSchema,
    isWholeDbScope,
    selectedRole?.name,
    strictIsolation,
  ]);

  return (
    <section className="w-full min-w-0" aria-labelledby="roles-heading">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 id="roles-heading" className="text-3xl font-bold tracking-tight">
            {t("roles.title")}
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            {t("roles.subtitlePrefix")}
            <code className="font-mono text-xs">app_owner</code> /{" "}
            <code className="font-mono text-xs">app_rw</code> / <code className="font-mono text-xs">app_ro</code>
            {t("roles.subtitleSuffix")}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="ghost"
            className="min-h-10"
            onClick={() => void refreshRolesAndAudit(selectedRole?.oid)}
            disabled={rolesQuery.isFetching || roleDetailQuery.isFetching}
          >
            {rolesQuery.isFetching || roleDetailQuery.isFetching ? t("common.refreshing") : t("common.refresh")}
          </Button>
          <Button
            type="button"
            className="min-h-10 px-4"
            onClick={() => {
              setCreateError("");
              setShowInitialPassword(false);
              setPasswordCopied(false);
              setCreateOpen(true);
            }}
          >
            {t("roles.createRole")}
          </Button>
        </div>
      </div>

      {feedbackBanner && (
        <div
          className="mb-5 flex items-center justify-between gap-3 rounded-md border border-[#a9d5ba] bg-[#edf8f1] px-4 py-3 text-xs text-[#1b6539]"
          role="status"
        >
          <span className="font-mono wrap-anywhere">{feedbackBanner}</span>
          <button type="button" className="shrink-0 font-semibold underline" onClick={() => setFeedbackBanner("")}>
            {t("common.dismiss")}
          </button>
        </div>
      )}

      {(errorBanner || rolesQuery.isError) && (
        <div
          className="mb-5 rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-4 py-3 text-xs text-[#812231]"
          role="alert"
        >
          {errorBanner || errorMessage(rolesQuery.error)}
        </div>
      )}

      <div className="grid items-start gap-6 lg:grid-cols-[310px_1fr]">
        {/* Role List */}
        <aside className="rounded-lg border border-border bg-card">
          <div className="border-b border-border px-4 py-3 text-xs font-semibold text-muted-foreground">
            {t("roles.clusterRoles", { count: roles.length })}
          </div>
          {rolesQuery.isLoading ? (
            <p className="px-4 py-5 text-xs text-muted-foreground">{t("roles.loading")}</p>
          ) : (
            <ul className="divide-y divide-border">
              {roles.map((role) => {
                const active = role.oid === selectedRole?.oid;
                return (
                  <li key={role.oid}>
                    <button
                      type="button"
                      onClick={() => navigate(`${base}/roles/${role.oid}`)}
                      className={`flex w-full items-start justify-between gap-2 px-4 py-3 text-left text-sm ${
                        active ? "bg-accent" : "hover:bg-muted/60"
                      }`}
                    >
                      <div className="min-w-0">
                        <p className={`truncate font-mono ${active ? "font-bold text-primary" : "font-semibold"}`}>
                          {role.name}
                        </p>
                        <p className="mt-0.5 truncate text-xs text-muted-foreground">
                          {role.memberOf.length > 0
                            ? t("roles.inherits", { roles: role.memberOf.join(", ") })
                            : role.isSuperuser
                              ? t("roles.clusterSuperuser")
                              : role.canLogin
                                ? t("roles.loginRole")
                                : t("roles.nologinRole")}
                        </p>
                      </div>
                      <div className="flex shrink-0 flex-col items-end gap-1">
                        {role.isSuperuser ? (
                          <Badge variant="warn">SUPERUSER</Badge>
                        ) : role.canLogin ? (
                          <Badge variant="ok">LOGIN</Badge>
                        ) : (
                          <Badge variant="neutral">NOLOGIN</Badge>
                        )}
                      </div>
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        </aside>

        {/* Role Detail & Grants */}
        {selectedRole && (
          <div className="grid gap-5 rounded-lg border border-border bg-card p-5">
            <div className="flex flex-wrap items-start justify-between gap-3 border-b border-border pb-4">
              <div>
                <div className="flex flex-wrap items-center gap-2">
                  <h2 className="font-mono text-2xl font-bold">{selectedRole.name}</h2>
                  <Badge variant="mono">OID {selectedRole.oid}</Badge>
                  {selectedRole.canLogin ? <Badge variant="ok">LOGIN</Badge> : <Badge variant="neutral">NOLOGIN</Badge>}
                  {selectedRole.isSuperuser && <Badge variant="warn">{t("roles.superuserReadOnly")}</Badge>}
                  {selectedRole.replication && <Badge variant="mono">REPLICATION</Badge>}
                  {selectedRole.bypassRls && <Badge variant="mono">BYPASSRLS</Badge>}
                </div>
                {selectedRole.note && <p className="mt-1.5 text-xs text-muted-foreground">{selectedRole.note}</p>}
              </div>

              {!selectedRole.isSuperuser && (
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={togglingLogin}
                    onClick={() => void handleToggleLogin()}
                  >
                    {selectedRole.canLogin ? t("roles.disableLogin") : t("roles.enableLogin")}
                  </Button>
                  {selectedRole.canLogin && (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={() => {
                        setResetError("");
                        setCustomResetPassword("");
                        setResetOpen(true);
                      }}
                    >
                      {t("roles.resetPassword")}
                    </Button>
                  )}
                  <Button
                    type="button"
                    size="sm"
                    onClick={() => {
                      setGrantError("");
                      setGrantOpen(true);
                    }}
                  >
                    {t("roles.grantTemplate")}
                  </Button>
                </div>
              )}
            </div>

            {/* Attributes, Bound search_path & Isolation Notes */}
            <div className="grid gap-4 rounded-md border border-border bg-[#fbfbf9] p-3.5 text-xs sm:grid-cols-2">
              <div>
                <span className="text-muted-foreground">{t("roles.attributesTitle")}</span>
                <p className="mt-1 font-mono font-medium">
                  {[
                    selectedRole.canLogin ? "LOGIN" : "NOLOGIN",
                    selectedRole.canCreateDb ? "CREATEDB" : null,
                    selectedRole.canCreateRole ? "CREATEROLE" : null,
                  ]
                    .filter(Boolean)
                    .join(", ")}
                </p>
                {selectedRole.databaseSettings && selectedRole.databaseSettings.length > 0 && (
                  <ul className="mt-1.5 grid gap-1 font-mono text-[11px] text-primary">
                    {selectedRole.databaseSettings.map((s, idx) => (
                      <li key={idx} className="truncate" title={s.setting}>
                        {s.databaseName ? `${s.databaseName}: ` : ""}
                        {s.setting}
                      </li>
                    ))}
                  </ul>
                )}
                <div className="mt-2.5 grid gap-2">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="text-muted-foreground">{t("roles.inheritedRoles")}</span>
                    {selectedRole.memberOf.length === 0 ? (
                      <span className="text-[11px] text-muted-foreground">{t("common.none")}</span>
                    ) : (
                      selectedRole.memberOf.map((grp) => (
                        <span
                          key={grp}
                          className="inline-flex items-center gap-1.5 rounded border border-border bg-card px-2 py-0.5 font-mono text-[11px]"
                        >
                          <span>{grp}</span>
                          {!selectedRole.isSuperuser && (
                            <button
                              type="button"
                              disabled={mutatingMembership !== null}
                              onClick={() => void handleRevokeMembership(grp)}
                              className="text-muted-foreground hover:text-destructive"
                              aria-label={t("roles.revokeMembershipAria", { group: grp })}
                              title={t("roles.revokeMembershipTitle", { group: grp })}
                            >
                              ×
                            </button>
                          )}
                        </span>
                      ))
                    )}
                  </div>
                  {!selectedRole.isSuperuser && assignableGroupRoles.length > 0 && (
                    <div className="flex flex-wrap items-center gap-2">
                      <Select
                        value={membershipSelection || null}
                        onValueChange={(val) => {
                          if (val) setMembershipSelection(val);
                        }}
                      >
                        <SelectTrigger
                          className="h-7 w-44 bg-card font-mono text-[11px]"
                          aria-label={t("roles.selectGroupAria")}
                        >
                          <SelectValue>{() => membershipSelection || t("roles.selectRole")}</SelectValue>
                        </SelectTrigger>
                        <SelectContent>
                          {assignableGroupRoles.map((r) => (
                            <SelectItem key={r.oid} value={r.name}>
                              <span className="font-mono">
                                {r.name} {!r.canLogin ? t("roles.groupSuffix") : ""}
                              </span>
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <Button
                        type="button"
                        variant="outline"
                        size="xs"
                        disabled={!membershipSelection || mutatingMembership !== null}
                        onClick={() => void handleGrantMembership()}
                      >
                        {mutatingMembership === membershipSelection
                          ? t("roles.addingMembership")
                          : t("roles.addMembership")}
                      </Button>
                    </div>
                  )}
                </div>
              </div>

              <div>
                <span className="text-muted-foreground">{t("roles.isolationTitle")}</span>
                <p className="mt-1 leading-relaxed text-muted-foreground">
                  {t("roles.isolationDescPrefix")}
                  <code className="font-mono">PUBLIC</code>
                  {t("roles.isolationDescMid")}
                  <strong>{t("roles.isolationDescStrong")}</strong>
                  {t("roles.isolationDescSuffix")}
                </p>
              </div>
            </div>

            {/* Effective Permissions Hierarchy (Database -> Schema -> Objects & Default Privileges) */}
            <div className="grid gap-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div>
                  <h3 className="text-sm font-semibold">{t("roles.effectiveTitle")}</h3>
                  <p className="text-xs text-muted-foreground">{t("roles.effectiveSubtitle")}</p>
                </div>
                {roleDetailQuery.isFetching && (
                  <span className="text-xs text-muted-foreground">{t("roles.refreshingPermissions")}</span>
                )}
              </div>

              {selectedRole.isSuperuser ? (
                <div className="rounded-lg border border-[#d9c99e] bg-[#fdf9ec] p-4 text-xs text-[#6e5314]">
                  <p className="font-semibold">{t("roles.superuserCardTitle")}</p>
                  <p className="mt-1">
                    <strong>{selectedRole.name}</strong>
                    {t("roles.superuserCardMid")}
                    <code className="font-mono">SUPERUSER</code>
                    {t("roles.superuserCardSuffix")}
                  </p>
                </div>
              ) : roleDetailQuery.isLoading && databaseAccessGroups.length === 0 ? (
                <p className="rounded-md border border-border p-4 text-xs text-muted-foreground">
                  {t("roles.inspecting")}
                </p>
              ) : explicitDbGroups.length === 0 && publicOnlyDbGroups.length === 0 ? (
                <div className="rounded-md border border-border bg-[#fbfbf9] p-4 text-xs text-muted-foreground">
                  <strong>{selectedRole.name}</strong>
                  {t("roles.noAccessMid")}
                  <strong>{t("roles.noAccessStrong")}</strong>
                  {t("roles.noAccessAfter")}
                  <strong>{t("roles.noAccessGrantStrong")}</strong>
                  {t("roles.noAccessEnd")}
                  <code className="font-mono">app_owner</code>, <code className="font-mono">app_rw</code>,{" "}
                  {t("roles.or")} <code className="font-mono">app_ro</code>.
                </div>
              ) : (
                <>
                  {explicitDbGroups.length === 0 && (
                    <div className="rounded-md border border-border bg-[#fbfbf9] p-3.5 text-xs text-muted-foreground">
                      {t("roles.noExplicitPrefix")}
                      <strong>{t("roles.noAccessGrantStrong")}</strong>
                      {t("roles.noExplicitMid")}
                      <code className="font-mono">app_owner</code>, <code className="font-mono">app_rw</code>,{" "}
                      {t("roles.or")} <code className="font-mono">app_ro</code>.
                    </div>
                  )}

                  {/* Explicitly Granted / Owned Databases */}
                  {explicitDbGroups.map((dbGroup) => (
                    <DatabaseAccessCard
                      key={dbGroup.databaseName}
                      group={dbGroup}
                      revokingGrantId={revokingGrantId}
                      lockingPublicDb={lockingPublicDb}
                      expandedSchemas={expandedObjectSchemas}
                      onToggleSchemaObjects={(key) =>
                        setExpandedObjectSchemas((prev) => ({ ...prev, [key]: !prev[key] }))
                      }
                      onRevokeGrant={(g) => void handleRevokeDirectGrant(g)}
                      onLockPublicDb={(dbName) => void handleLockPublicDatabase(dbName)}
                    />
                  ))}

                  {/* Unintended Default PUBLIC Exposure Section */}
                  {publicOnlyDbGroups.length > 0 && (
                    <div className="rounded-lg border border-[#d9c99e] bg-[#fdf9ec]/75 p-4 text-xs">
                      <div className="flex flex-wrap items-start justify-between gap-2">
                        <div>
                          <div className="flex items-center gap-2">
                            <span className="font-semibold text-[#6e5314]">
                              {t("roles.publicExposure.title", { count: publicOnlyDbGroups.length })}
                            </span>
                            <Badge variant="warn">{t("roles.publicExposure.badge")}</Badge>
                          </div>
                          <p className="mt-0.5 text-[#6e5314]/90">
                            {t("roles.publicExposure.descPrefix")}
                            <code className="font-mono">PUBLIC</code>
                            {t("roles.publicExposure.descSuffix")}
                          </p>
                        </div>
                      </div>

                      <ul className="mt-3 divide-y divide-[#e6d9b8] rounded-md border border-[#e6d9b8] bg-card">
                        {publicOnlyDbGroups.map((pubDb) => {
                          const schemaNames = pubDb.schemas.map((s) => s.schemaName);
                          return (
                            <li
                              key={pubDb.databaseName}
                              className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5"
                            >
                              <div className="min-w-0">
                                <div className="flex flex-wrap items-center gap-2">
                                  <span className="font-mono font-bold text-foreground">{pubDb.databaseName}</span>
                                  <Badge variant="mono">CONNECT</Badge>
                                  {schemaNames.map((sName) => (
                                    <span key={sName} className="font-mono text-[11px] text-muted-foreground">
                                      {t("roles.publicExposure.schemaUsage")}
                                      <code className="font-mono">{sName}</code>
                                      {t("roles.publicExposure.schemaUsageSuffix")}
                                    </span>
                                  ))}
                                </div>
                              </div>
                              <Button
                                type="button"
                                variant="outline"
                                size="xs"
                                disabled={lockingPublicDb === pubDb.databaseName}
                                onClick={() => void handleLockPublicDatabase(pubDb.databaseName)}
                              >
                                {lockingPublicDb === pubDb.databaseName
                                  ? t("roles.publicExposure.locking")
                                  : t("roles.publicExposure.lockButton")}
                              </Button>
                            </li>
                          );
                        })}
                      </ul>
                    </div>
                  )}
                </>
              )}
            </div>
          </div>
        )}
      </div>

      {/* Create Role Modal */}
      <Dialog
        open={createOpen}
        onOpenChange={(open) => {
          setCreateOpen(open);
          if (!open) {
            setShowInitialPassword(false);
            setPasswordCopied(false);
          }
        }}
      >
        <DialogContent>
          <div>
            <DialogTitle>{t("roles.createModal.title")}</DialogTitle>
            <DialogDescription className="mt-1">
              {t("roles.createModal.desc1")}
              <code className="font-mono text-xs">LOGIN</code>
              {t("roles.createModal.desc2")}
              <code className="font-mono text-xs">NOLOGIN</code>
              {t("roles.createModal.desc3")}
            </DialogDescription>
          </div>
          <form onSubmit={(e) => void handleCreateRole(e)} className="grid gap-4">
            <div className="field">
              <Label htmlFor="new-role-name">{t("roles.createModal.roleNameLabel")}</Label>
              <Input
                id="new-role-name"
                value={roleName}
                onChange={(e) => setRoleName(e.target.value)}
                placeholder="blog_owner / blog_rw / analytics_grp"
                className="font-mono"
                maxLength={63}
                required
              />
            </div>

            <Label htmlFor="new-role-can-login" className="flex cursor-pointer items-center gap-2 text-xs">
              <Checkbox
                id="new-role-can-login"
                checked={newRoleCanLogin}
                onCheckedChange={(checked) => {
                  const next = Boolean(checked);
                  setNewRoleCanLogin(next);
                  if (!next) {
                    setInitialPassword("");
                    setShowInitialPassword(false);
                    setPasswordCopied(false);
                  }
                }}
              />
              <span>
                {t("roles.createModal.canLoginPrefix")}
                <code className="font-mono">LOGIN</code>
                {t("roles.createModal.canLoginMid")}
                <code className="font-mono">NOLOGIN</code>
                {t("roles.createModal.canLoginSuffix")}
              </span>
            </Label>

            {newRoleCanLogin ? (
              <div className="field">
                <div className="flex items-center justify-between gap-2">
                  <Label htmlFor="new-role-pass">{t("roles.createModal.initialPassword")}</Label>
                  <button
                    type="button"
                    className="text-xs font-semibold text-primary hover:underline"
                    onClick={() => {
                      const generated = generateRandomClientPassword();
                      setInitialPassword(generated);
                      setShowInitialPassword(true);
                      void copyToClipboard(generated).then((ok) => {
                        if (!ok) return;
                        setPasswordCopied(true);
                        window.setTimeout(() => setPasswordCopied(false), 1800);
                      });
                    }}
                  >
                    {passwordCopied ? t("roles.createModal.generatedAndCopied") : t("roles.createModal.generateRandom")}
                  </button>
                </div>
                <div className="relative">
                  <Input
                    id="new-role-pass"
                    type={showInitialPassword ? "text" : "password"}
                    value={initialPassword}
                    onChange={(e) => setInitialPassword(e.target.value)}
                    placeholder={t("roles.createModal.passwordPlaceholder")}
                    className={showInitialPassword ? "pr-10 font-mono" : "pr-10"}
                    autoComplete="new-password"
                    required
                  />
                  <button
                    type="button"
                    aria-label={
                      showInitialPassword ? t("roles.createModal.hidePassword") : t("roles.createModal.showPassword")
                    }
                    aria-pressed={showInitialPassword}
                    onClick={() => setShowInitialPassword((prev) => !prev)}
                    className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded p-1 text-muted-foreground hover:text-foreground"
                  >
                    {showInitialPassword ? (
                      <svg viewBox="0 0 24 24" className="size-4" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
                        <path d="M17.94 17.94A10.94 10.94 0 0 1 12 20c-7 0-11-8-11-8a21.77 21.77 0 0 1 5.06-5.94" />
                        <path d="M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a21.8 21.8 0 0 1-2.16 3.19" />
                        <path d="M14.12 14.12a3 3 0 1 1-4.24-4.24" />
                        <path d="M1 1l22 22" />
                      </svg>
                    ) : (
                      <svg viewBox="0 0 24 24" className="size-4" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
                        <path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8S1 12 1 12Z" />
                        <circle cx="12" cy="12" r="3" />
                      </svg>
                    )}
                  </button>
                </div>
              </div>
            ) : (
              <p className="rounded-md border border-border bg-[#fbfbf9] px-3 py-2 text-xs text-muted-foreground">
                {t("roles.createModal.groupNotice1")}
                <code className="font-mono">NOLOGIN</code>
                {t("roles.createModal.groupNotice2")}
                <code className="font-mono">LOGIN</code>
                {t("roles.createModal.groupNotice3")}
              </p>
            )}

            {createError && (
              <p
                className="rounded-r border-l-[3px] border-destructive bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]"
                role="alert"
              >
                {createError}
              </p>
            )}

            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>{t("common.cancel")}</DialogClose>
              <Button type="submit" disabled={creating}>
                {creating ? t("common.creating") : t("roles.createRole")}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* Reset Role Password Modal */}
      <Dialog open={resetOpen} onOpenChange={setResetOpen}>
        <DialogContent>
          <div>
            <DialogTitle>
              {t("roles.resetModal.titlePrefix")}
              <span className="font-mono">{selectedRole?.name}</span>
            </DialogTitle>
            <DialogDescription className="mt-1">
              {t("roles.resetModal.description")}
            </DialogDescription>
          </div>
          <form onSubmit={(e) => void handleResetPassword(e)} className="grid gap-4">
            <div className="field">
              <Label htmlFor="reset-role-pass">{t("roles.resetModal.newPasswordLabel")}</Label>
              <Input
                id="reset-role-pass"
                type="password"
                value={customResetPassword}
                onChange={(e) => setCustomResetPassword(e.target.value)}
                placeholder={t("roles.resetModal.placeholder")}
                autoComplete="new-password"
              />
            </div>

            {resetError && (
              <p
                className="rounded-r border-l-[3px] border-destructive bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]"
                role="alert"
              >
                {resetError}
              </p>
            )}

            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>{t("common.cancel")}</DialogClose>
              <Button type="submit" disabled={resetting}>
                {resetting
                  ? t("roles.resetModal.resetting")
                  : customResetPassword.trim()
                    ? t("roles.resetModal.setPassword")
                    : t("roles.resetModal.generateAndReset")}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* Grant Template Modal (3 Templates: app_owner / app_rw / app_ro + Single Schema vs Whole DB) */}
      <Dialog open={grantOpen} onOpenChange={setGrantOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>
              {t("roles.grantModal.titlePrefix")}
              <span className="font-mono">{selectedRole?.name}</span>
            </DialogTitle>
            <DialogDescription className="mt-1">
              {t("roles.grantModal.description")}
            </DialogDescription>
          </div>

          <form onSubmit={(e) => void handleApplyGrant(e)} className="grid gap-4">
            {/* Step 1: Role Template Selection (3 Cards) */}
            <div className="grid gap-2">
              <span className="text-xs font-semibold text-muted-foreground">{t("roles.grantModal.step1")}</span>
              <div className="grid gap-2.5 sm:grid-cols-3">
                <button
                  type="button"
                  onClick={() => setGrantTemplate("app_owner")}
                  className={`rounded-lg border p-3 text-left transition-colors ${
                    grantTemplate === "app_owner"
                      ? "border-primary bg-accent/65"
                      : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                  }`}
                >
                  <div className="flex items-center justify-between gap-1.5">
                    <span className="font-mono text-xs font-bold">app_owner</span>
                    <Badge variant={grantTemplate === "app_owner" ? "default" : "mono"}>
                      {t("roles.grantModal.ownerBadge")}
                    </Badge>
                  </div>
                  <p className="mt-1.5 text-[11px] leading-relaxed text-muted-foreground">
                    {t("roles.grantModal.ownerDesc")}
                  </p>
                </button>

                <button
                  type="button"
                  onClick={() => setGrantTemplate("app_rw")}
                  className={`rounded-lg border p-3 text-left transition-colors ${
                    grantTemplate === "app_rw"
                      ? "border-primary bg-accent/65"
                      : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                  }`}
                >
                  <div className="flex items-center justify-between gap-1.5">
                    <span className="font-mono text-xs font-bold">app_rw</span>
                    <Badge variant={grantTemplate === "app_rw" ? "default" : "mono"}>
                      {t("roles.grantModal.rwBadge")}
                    </Badge>
                  </div>
                  <p className="mt-1.5 text-[11px] leading-relaxed text-muted-foreground">
                    {t("roles.grantModal.rwDescPrefix")}
                    <strong>{t("roles.grantModal.rwDescStrong")}</strong>
                    {t("roles.grantModal.rwDescSuffix")}
                  </p>
                </button>

                <button
                  type="button"
                  onClick={() => setGrantTemplate("app_ro")}
                  className={`rounded-lg border p-3 text-left transition-colors ${
                    grantTemplate === "app_ro"
                      ? "border-primary bg-accent/65"
                      : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                  }`}
                >
                  <div className="flex items-center justify-between gap-1.5">
                    <span className="font-mono text-xs font-bold">app_ro</span>
                    <Badge variant={grantTemplate === "app_ro" ? "default" : "mono"}>
                      {t("roles.grantModal.roBadge")}
                    </Badge>
                  </div>
                  <p className="mt-1.5 text-[11px] leading-relaxed text-muted-foreground">
                    {t("roles.grantModal.roDescPrefix")}
                    <code className="font-mono">SELECT</code>
                    {t("roles.grantModal.roDescSuffix")}
                  </p>
                </button>
              </div>
            </div>

            {/* Step 2: Target Database & Scope (Single Schema vs Whole DB) */}
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="field">
                <Label htmlFor="grant-db">{t("roles.grantModal.step2Db")}</Label>
                <Select
                  value={grantDbName}
                  onValueChange={(v) => {
                    if (v) {
                      setGrantDbName(v);
                      if (grantSchemaSelection !== WHOLE_DB_VALUE) {
                        setGrantSchemaSelection("public");
                      }
                    }
                  }}
                >
                  <SelectTrigger id="grant-db">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {connectableDbs.map((d) => (
                      <SelectItem key={d.id} value={d.name}>
                        <span className="font-mono">{d.name}</span>
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>

              <div className="field">
                <Label htmlFor="grant-schema">{t("roles.grantModal.targetBoundary")}</Label>
                <Select
                  value={grantSchemaSelection}
                  onValueChange={(v) => {
                    if (v) setGrantSchemaSelection(v);
                  }}
                >
                  <SelectTrigger id="grant-schema">
                    <SelectValue>
                      {(val: string | null) => {
                        if (val === WHOLE_DB_VALUE) return t("roles.grantModal.wholeDbOption");
                        if (val === NEW_SCHEMA_VALUE) return t("roles.grantModal.newSchemaOption");
                        return val
                          ? t("roles.grantModal.singleSchemaValue", { name: val })
                          : t("roles.grantModal.selectScope");
                      }}
                    </SelectValue>
                  </SelectTrigger>
                  <SelectContent>
                    {availableSchemas.map((s) => (
                      <SelectItem key={s.name} value={s.name}>
                        <span className="font-mono">{s.name}</span>
                        <span className="text-xs text-muted-foreground">{t("roles.grantModal.singleSchemaTag")}</span>
                      </SelectItem>
                    ))}
                    {grantTemplate === "app_owner" && (
                      <SelectItem value={NEW_SCHEMA_VALUE}>
                        <span className="font-semibold text-primary">{t("roles.grantModal.newSchemaOption")}</span>
                      </SelectItem>
                    )}
                    <SelectItem value={WHOLE_DB_VALUE}>
                      <span className="font-semibold">{t("roles.grantModal.wholeDbItem")}</span>
                    </SelectItem>
                  </SelectContent>
                </Select>
              </div>
            </div>

            {isCreatingNewSchema && (
              <div className="field">
                <Label htmlFor="new-app-schema-name">{t("roles.grantModal.newSchemaLabel")}</Label>
                <Input
                  id="new-app-schema-name"
                  value={newSchemaInput}
                  onChange={(e) => setNewSchemaInput(e.target.value)}
                  placeholder="app_blog"
                  className="font-mono"
                  maxLength={63}
                  required
                />
              </div>
            )}

            {/* Step 3: Isolation, search_path & Default Privileges */}
            <div className="grid gap-2.5 rounded-md border border-border bg-[#fbfbf9] p-3.5 text-xs">
              <Label htmlFor="grant-strict-isolation" className="cursor-pointer items-start leading-relaxed">
                <Checkbox
                  id="grant-strict-isolation"
                  checked={strictIsolation}
                  onCheckedChange={(c) => setStrictIsolation(Boolean(c))}
                  className="mt-0.5"
                />
                <span>
                  <strong>{t("roles.grantModal.strictTitle")}</strong>
                  {t("roles.grantModal.strictDesc1")}
                  <code className="font-mono">PUBLIC</code>
                  {t("roles.grantModal.strictDesc2")}
                  <code className="font-mono">{grantDbName}</code>
                  {t("roles.grantModal.strictDesc3")}
                  <code className="font-mono">PUBLIC</code>
                  {t("roles.grantModal.strictDesc4")}
                  <code className="font-mono">public</code>
                  {t("roles.grantModal.strictDesc5")}
                </span>
              </Label>

              {!isWholeDbScope && (
                <Label htmlFor="grant-bind-search-path" className="cursor-pointer items-start leading-relaxed">
                  <Checkbox
                    id="grant-bind-search-path"
                    checked={bindSearchPath}
                    onCheckedChange={(c) => setBindSearchPath(Boolean(c))}
                    className="mt-0.5"
                  />
                  <span>
                    <strong>{t("roles.grantModal.searchPathTitle")}</strong>
                    {t("roles.grantModal.searchPathDesc1")}
                    <code className="font-mono">
                      search_path = &quot;{effectiveSchemaName || "schema"}&quot;, pg_catalog
                    </code>
                    {t("roles.grantModal.searchPathDesc2")}
                    <code className="font-mono">{grantDbName}</code>
                    {t("roles.grantModal.searchPathDesc3")}
                  </span>
                </Label>
              )}

              {grantTemplate !== "app_owner" && (
                <>
                  <Label htmlFor="grant-defaults" className="cursor-pointer items-start leading-relaxed">
                    <Checkbox
                      id="grant-defaults"
                      checked={includeDefaults}
                      onCheckedChange={(c) => setIncludeDefaults(Boolean(c))}
                      className="mt-0.5"
                    />
                    <span>
                      <strong>{t("roles.grantModal.defaultsTitle")}</strong>
                      {t("roles.grantModal.defaultsDesc1")}
                      <code className="font-mono">ALTER DEFAULT PRIVILEGES</code>
                      {t("roles.grantModal.defaultsDesc2")}
                    </span>
                  </Label>

                  {includeDefaults && (
                    <div className="flex flex-wrap items-center gap-2 pl-6">
                      <span className="text-muted-foreground">{t("roles.grantModal.creatorRoleLabel")}</span>
                      <Select
                        value={defaultCreatorRole}
                        onValueChange={(v) => {
                          if (v) setDefaultCreatorRole(v);
                        }}
                      >
                        <SelectTrigger
                          className="h-7 w-44 bg-card font-mono text-xs"
                          aria-label={t("roles.grantModal.creatorRoleAria")}
                        >
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {creatorRoleOptions.map((rName) => (
                            <SelectItem key={rName} value={rName}>
                              <span className="font-mono">{rName}</span>
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </div>
                  )}
                </>
              )}
            </div>

            {/* Live Expanded SQL Manifest */}
            <div className="min-w-0 rounded-md border border-border bg-[#fbfbf9] p-3.5">
              <p className="mb-2 text-xs font-semibold text-muted-foreground">
                {t("roles.grantModal.manifestTitle", {
                  target: isWholeDbScope ? `${grantDbName}.*` : `${grantDbName}.${effectiveSchemaName || "?"}`,
                })}
              </p>
              <pre className="max-h-44 overflow-auto font-mono text-[11px] leading-relaxed text-foreground">
                {previewManifestLines.join("\n")}
              </pre>
            </div>

            {grantError && (
              <p
                className="rounded-r border-l-[3px] border-destructive bg-[#fcf0f1] px-3 py-2 text-xs text-[#812231]"
                role="alert"
              >
                {grantError}
              </p>
            )}

            <div className="flex justify-end gap-2 pt-1">
              <DialogClose render={<Button type="button" variant="ghost" />}>{t("common.cancel")}</DialogClose>
              <Button
                type="submit"
                disabled={granting || !grantDbName || (!isWholeDbScope && !effectiveSchemaName)}
              >
                {granting ? t("roles.grantModal.applying") : t("roles.grantModal.executeManifest")}
              </Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>
    </section>
  );
}

/* ============================================================================
 * Effective Permissions Grouping & Database -> Schema Card Components
 * ============================================================================ */

interface MergedSchemaAccess {
  schemaName: string;
  privileges: string[];
  sources: RoleGrantItem["source"][];
  isOwner: boolean;
  directSchemaGrant?: RoleGrantItem;
  defaultPrivileges: RoleGrantItem[];
  objects: MergedObjectAccess[];
}

interface MergedObjectAccess {
  key: string;
  scope: "TABLE" | "VIEW" | "SEQUENCE";
  objectName: string;
  privileges: string[];
  sources: RoleGrantItem["source"][];
  isOwner: boolean;
  directGrant?: RoleGrantItem;
}

interface DatabaseAccessGroup {
  databaseName: string;
  dbPrivileges: string[];
  dbSources: RoleGrantItem["source"][];
  isDbOwner: boolean;
  directDbGrant?: RoleGrantItem;
  boundSettings: string[];
  dbWideDefaults: RoleGrantItem[];
  schemas: MergedSchemaAccess[];
  isPurePublicExposure: boolean;
}

const SOURCE_ORDER: Record<RoleGrantItem["source"], number> = {
  owner: 0,
  direct: 1,
  inherited: 2,
  PUBLIC: 3,
};

function sortSources(set: Set<RoleGrantItem["source"]>): RoleGrantItem["source"][] {
  return Array.from(set).sort((a, b) => SOURCE_ORDER[a] - SOURCE_ORDER[b]);
}

function buildDatabaseAccessGroups(
  grants: RoleGrantItem[],
  dbSettings: RoleDatabaseSetting[],
): DatabaseAccessGroup[] {
  const byDb = new Map<string, RoleGrantItem[]>();
  for (const g of grants) {
    const list = byDb.get(g.databaseName) ?? [];
    list.push(g);
    byDb.set(g.databaseName, list);
  }

  const result: DatabaseAccessGroup[] = [];

  for (const [databaseName, items] of byDb.entries()) {
    const dbItems = items.filter((i) => i.scope === "DATABASE");
    const dbPrivSet = new Set<string>();
    const dbSourceSet = new Set<RoleGrantItem["source"]>();
    let directDbGrant: RoleGrantItem | undefined;
    for (const d of dbItems) {
      d.privileges.forEach((p) => dbPrivSet.add(p));
      dbSourceSet.add(d.source);
      if (d.source === "direct") directDbGrant = d;
    }

    const dbWideDefaults = items.filter((i) => i.scope === "DEFAULT PRIVILEGES" && !i.schemaName);

    // Collect all schema names mentioned in SCHEMA, TABLE, VIEW, SEQUENCE, or schema-scoped DEFAULT PRIVILEGES
    const schemaNamesSet = new Set<string>();
    for (const i of items) {
      if (i.schemaName) schemaNamesSet.add(i.schemaName);
    }

    const schemas: MergedSchemaAccess[] = [];
    for (const schemaName of Array.from(schemaNamesSet).sort()) {
      const schemaItems = items.filter((i) => i.scope === "SCHEMA" && i.schemaName === schemaName);
      const schPrivSet = new Set<string>();
      const schSrcSet = new Set<RoleGrantItem["source"]>();
      let directSchemaGrant: RoleGrantItem | undefined;

      for (const s of schemaItems) {
        s.privileges.forEach((p) => schPrivSet.add(p));
        schSrcSet.add(s.source);
        if (s.source === "direct") directSchemaGrant = s;
      }

      const defaultPrivileges = items.filter(
        (i) => i.scope === "DEFAULT PRIVILEGES" && i.schemaName === schemaName,
      );

      // Merge per-object grants (TABLE / VIEW / SEQUENCE) so one object never shows duplicate rows
      const rawObjItems = items.filter(
        (i) =>
          (i.scope === "TABLE" || i.scope === "VIEW" || i.scope === "SEQUENCE") &&
          i.schemaName === schemaName &&
          Boolean(i.objectName),
      );
      const objMap = new Map<string, MergedObjectAccess>();
      for (const o of rawObjItems) {
        const key = `${o.scope}:${o.objectName}`;
        const existing = objMap.get(key);
        if (!existing) {
          objMap.set(key, {
            key,
            scope: o.scope as "TABLE" | "VIEW" | "SEQUENCE",
            objectName: o.objectName!,
            privileges: [...o.privileges],
            sources: [o.source],
            isOwner: o.source === "owner",
            directGrant: o.source === "direct" ? o : undefined,
          });
        } else {
          const pSet = new Set([...existing.privileges, ...o.privileges]);
          existing.privileges = Array.from(pSet);
          if (!existing.sources.includes(o.source)) {
            existing.sources = sortSources(new Set([...existing.sources, o.source]));
          }
          if (o.source === "owner") existing.isOwner = true;
          if (o.source === "direct") existing.directGrant = o;
        }
      }

      const objects = Array.from(objMap.values()).sort((a, b) =>
        a.scope === b.scope ? a.objectName.localeCompare(b.objectName) : a.scope.localeCompare(b.scope),
      );

      schemas.push({
        schemaName,
        privileges: Array.from(schPrivSet),
        sources: sortSources(schSrcSet),
        isOwner: schSrcSet.has("owner"),
        directSchemaGrant,
        defaultPrivileges,
        objects,
      });
    }

    // Sort schemas: owned/direct schemas first, pure PUBLIC schemas last
    schemas.sort((a, b) => {
      const aPubOnly = a.sources.length === 1 && a.sources[0] === "PUBLIC" && a.objects.length === 0 && a.defaultPrivileges.length === 0;
      const bPubOnly = b.sources.length === 1 && b.sources[0] === "PUBLIC" && b.objects.length === 0 && b.defaultPrivileges.length === 0;
      if (aPubOnly !== bPubOnly) return aPubOnly ? 1 : -1;
      return a.schemaName.localeCompare(b.schemaName);
    });

    const hasAnyNonPublic = items.some((i) => i.source !== "PUBLIC");
    const boundSettings = dbSettings
      .filter((s) => s.databaseName === databaseName)
      .map((s) => s.setting);

    result.push({
      databaseName,
      dbPrivileges: Array.from(dbPrivSet),
      dbSources: sortSources(dbSourceSet),
      isDbOwner: dbSourceSet.has("owner"),
      directDbGrant,
      boundSettings,
      dbWideDefaults,
      schemas,
      isPurePublicExposure: !hasAnyNonPublic && boundSettings.length === 0,
    });
  }

  result.sort((a, b) => {
    if (a.isPurePublicExposure !== b.isPurePublicExposure) {
      return a.isPurePublicExposure ? 1 : -1;
    }
    return a.databaseName.localeCompare(b.databaseName);
  });
  return result;
}

function summarizeSchemaPosture(
  schema: MergedSchemaAccess,
  t: (key: string) => string,
): {
  label: string;
  tone: "ok" | "default" | "neutral" | "warn";
  description: string;
} {
  if (schema.isOwner) {
    return {
      label: t("roles.accessCard.posture.ownerLabel"),
      tone: "ok",
      description: t("roles.accessCard.posture.ownerDesc"),
    };
  }
  const hasCreate = schema.privileges.includes("CREATE");
  const tablePrivs = new Set<string>();
  for (const o of schema.objects) {
    if (o.scope === "TABLE" || o.scope === "VIEW") {
      o.privileges.forEach((p) => tablePrivs.add(p));
    }
  }
  for (const d of schema.defaultPrivileges) {
    if (d.objectKind === "TABLES") {
      d.privileges.forEach((p) => tablePrivs.add(p));
    }
  }
  const hasWrite = tablePrivs.has("INSERT") || tablePrivs.has("UPDATE") || tablePrivs.has("DELETE");
  const hasRead = tablePrivs.has("SELECT");

  if (hasCreate) {
    return {
      label: t("roles.accessCard.posture.createLabel"),
      tone: "ok",
      description: hasWrite
        ? t("roles.accessCard.posture.createDescWithWrite")
        : t("roles.accessCard.posture.createDesc"),
    };
  }
  if (hasWrite) {
    return {
      label: t("roles.accessCard.posture.rwLabel"),
      tone: "default",
      description: t("roles.accessCard.posture.rwDesc"),
    };
  }
  if (hasRead) {
    return {
      label: t("roles.accessCard.posture.roLabel"),
      tone: "neutral",
      description: t("roles.accessCard.posture.roDesc"),
    };
  }
  if (schema.sources.length === 1 && schema.sources[0] === "PUBLIC") {
    return {
      label: t("roles.accessCard.posture.publicLabel"),
      tone: "warn",
      description: t("roles.accessCard.posture.publicDesc"),
    };
  }
  return {
    label: t("roles.accessCard.posture.usageLabel"),
    tone: "neutral",
    description: t("roles.accessCard.posture.usageDesc"),
  };
}

function DatabaseAccessCard({
  group,
  revokingGrantId,
  lockingPublicDb,
  expandedSchemas,
  onToggleSchemaObjects,
  onRevokeGrant,
  onLockPublicDb,
}: {
  group: DatabaseAccessGroup;
  revokingGrantId: string | null;
  lockingPublicDb: string | null;
  expandedSchemas: Record<string, boolean>;
  onToggleSchemaObjects: (key: string) => void;
  onRevokeGrant: (grant: RoleGrantItem) => void;
  onLockPublicDb: (dbName: string) => void;
}) {
  const { t } = useTranslation();
  const hasPublicConnect = group.dbSources.includes("PUBLIC");

  return (
    <section className="rounded-lg border border-border bg-card overflow-hidden">
      {/* Database Header Bar */}
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border bg-[#fbfbf9] px-4 py-3">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs font-semibold text-muted-foreground">{t("roles.accessCard.databaseLabel")}</span>
            <span className="font-mono text-base font-bold text-foreground">{group.databaseName}</span>
            {group.isDbOwner ? (
              <Badge variant="ok">{t("roles.accessCard.dbOwnerBadge")}</Badge>
            ) : (
              group.dbPrivileges.map((p) => (
                <Badge key={p} variant="mono">
                  {p}
                </Badge>
              ))
            )}
            {group.dbSources.map((src) => (
              <SourcePill key={src} source={src} />
            ))}
          </div>

          {group.boundSettings.length > 0 && (
            <p className="mt-1 font-mono text-[11px] text-primary">
              {t("roles.accessCard.defaultSessionSetting", { settings: group.boundSettings.join(" · ") })}
            </p>
          )}
        </div>

        <div className="flex items-center gap-2">
          {hasPublicConnect && !group.isDbOwner && (
            <Button
              type="button"
              variant="outline"
              size="xs"
              disabled={lockingPublicDb === group.databaseName}
              onClick={() => onLockPublicDb(group.databaseName)}
              title={t("roles.accessCard.lockPublicTitle")}
            >
              {lockingPublicDb === group.databaseName
                ? t("roles.publicExposure.locking")
                : t("roles.publicExposure.lockButton")}
            </Button>
          )}
          {group.directDbGrant && !group.isDbOwner && (
            <Button
              type="button"
              variant="ghost"
              size="xs"
              className="text-destructive hover:text-destructive"
              disabled={revokingGrantId === group.directDbGrant.id}
              onClick={() => onRevokeGrant(group.directDbGrant!)}
            >
              {revokingGrantId === group.directDbGrant.id
                ? t("roles.accessCard.revoking")
                : t("roles.accessCard.revokeDbConnect")}
            </Button>
          )}
        </div>
      </div>

      {/* Database-wide Default Privileges (when Whole-DB template is used) */}
      {group.dbWideDefaults.length > 0 && (
        <div className="border-b border-border bg-accent/25 px-4 py-2.5 text-xs">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="font-semibold text-foreground">
              {t("roles.accessCard.dbWideDefaultsPrefix")}
              <code className="font-mono">DEFAULT PRIVILEGES</code>):
            </span>
            <div className="flex flex-wrap items-center gap-2">
              {group.dbWideDefaults.map((def) => (
                <span
                  key={def.id}
                  className="inline-flex items-center gap-1.5 rounded border border-border bg-card px-2 py-0.5 font-mono text-[11px]"
                >
                  <span>
                    {t("roles.accessCard.futureBy", {
                      kind: def.objectKind?.toLowerCase() ?? "",
                      creator: def.creatorRole ?? "",
                      privileges: def.privileges.join(", "),
                    })}
                  </span>
                  {def.source === "direct" && (
                    <button
                      type="button"
                      onClick={() => onRevokeGrant(def)}
                      className="text-destructive hover:underline"
                      title={t("roles.accessCard.revokeDefaultTitle")}
                    >
                      ×
                    </button>
                  )}
                </span>
              ))}
            </div>
          </div>
        </div>
      )}

      {/* Per-Schema Capabilities inside this Database */}
      {group.schemas.length === 0 ? (
        <p className="px-4 py-3.5 text-xs text-muted-foreground">
          {t("roles.accessCard.noSchemaAccessPrefix")}
          <code className="font-mono">{group.databaseName}</code>
          {t("roles.accessCard.noSchemaAccessSuffix")}
        </p>
      ) : (
        <div className="divide-y divide-border">
          {group.schemas.map((schema) => {
            const posture = summarizeSchemaPosture(schema, t);
            const expandKey = `${group.databaseName}:${schema.schemaName}`;
            const isExpanded = Boolean(expandedSchemas[expandKey]);
            const tableCount = schema.objects.filter((o) => o.scope === "TABLE").length;
            const viewCount = schema.objects.filter((o) => o.scope === "VIEW").length;
            const seqCount = schema.objects.filter((o) => o.scope === "SEQUENCE").length;

            return (
              <div key={schema.schemaName} className="px-4 py-3.5 text-xs">
                {/* Schema Summary Row */}
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-muted-foreground">{t("roles.accessCard.schemaLabel")}</span>
                      <span className="font-mono text-sm font-bold text-foreground">{schema.schemaName}</span>
                      <Badge variant={posture.tone}>{posture.label}</Badge>
                      {!schema.isOwner &&
                        schema.privileges.map((p) => (
                          <Badge key={p} variant="mono">
                            {p}
                          </Badge>
                        ))}
                      {schema.sources.map((src) => (
                        <SourcePill key={src} source={src} />
                      ))}
                    </div>
                    <p className="mt-1 text-muted-foreground">{posture.description}</p>
                  </div>

                  {schema.directSchemaGrant && !schema.isOwner && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      className="text-destructive hover:text-destructive"
                      disabled={revokingGrantId === schema.directSchemaGrant.id}
                      onClick={() => onRevokeGrant(schema.directSchemaGrant!)}
                    >
                      {revokingGrantId === schema.directSchemaGrant.id
                        ? t("roles.accessCard.revoking")
                        : t("roles.accessCard.revokeSchema")}
                    </Button>
                  )}
                </div>

                {/* Schema-scoped Default Privileges */}
                {schema.defaultPrivileges.length > 0 && (
                  <div className="mt-2.5 flex flex-wrap items-center gap-1.5">
                    <span className="text-[11px] font-medium text-muted-foreground">
                      {t("roles.accessCard.autoInherited")}
                    </span>
                    {schema.defaultPrivileges.map((def) => (
                      <span
                        key={def.id}
                        className="inline-flex items-center gap-1.5 rounded border border-border bg-[#fbfbf9] px-2 py-0.5 font-mono text-[11px]"
                      >
                        <span>
                          {t("roles.accessCard.futureInSchema", {
                            kind: def.objectKind?.toLowerCase() ?? "",
                            creator: def.creatorRole ?? "",
                          })}{" "}
                          <strong>{def.privileges.join(", ")}</strong>
                        </span>
                        {def.source === "direct" && (
                          <button
                            type="button"
                            onClick={() => onRevokeGrant(def)}
                            disabled={revokingGrantId === def.id}
                            className="ml-0.5 text-muted-foreground hover:text-destructive"
                            aria-label={t("roles.accessCard.revokeDefaultAria", { kind: def.objectKind ?? "" })}
                          >
                            ×
                          </button>
                        )}
                      </span>
                    ))}
                  </div>
                )}

                {/* Existing Object Summary & Collapsible Per-Object Table */}
                {schema.objects.length > 0 && (
                  <div className="mt-2.5">
                    <button
                      type="button"
                      onClick={() => onToggleSchemaObjects(expandKey)}
                      className="inline-flex items-center gap-1.5 font-semibold text-primary hover:underline"
                    >
                      <span>{isExpanded ? t("roles.accessCard.hideObjects") : t("roles.accessCard.showObjects")}</span>
                      <span className="font-mono text-[11px] font-normal text-muted-foreground">
                        ({[
                          tableCount > 0 ? t("roles.accessCard.tableCount", { count: tableCount }) : null,
                          viewCount > 0 ? t("roles.accessCard.viewCount", { count: viewCount }) : null,
                          seqCount > 0 ? t("roles.accessCard.seqCount", { count: seqCount }) : null,
                        ]
                          .filter(Boolean)
                          .join(", ")}
                        )
                      </span>
                    </button>

                    {isExpanded && (
                      <div className="mt-2 overflow-x-auto rounded-md border border-border">
                        <table className="w-full border-collapse text-left text-xs">
                          <thead>
                            <tr className="border-b border-border bg-[#fbfbf9] text-muted-foreground">
                              <th className="px-3 py-2">{t("roles.accessCard.colType")}</th>
                              <th className="px-3 py-2">{t("roles.accessCard.colObject")}</th>
                              <th className="px-3 py-2">{t("roles.accessCard.colEffectivePrivileges")}</th>
                              <th className="px-3 py-2">{t("roles.accessCard.colSource")}</th>
                              <th className="px-3 py-2 text-right">{t("roles.accessCard.colAction")}</th>
                            </tr>
                          </thead>
                          <tbody className="divide-y divide-border">
                            {schema.objects.map((obj) => (
                              <tr key={obj.key} className="hover:bg-accent/25">
                                <td className="px-3 py-2 font-mono text-[11px] text-muted-foreground">{obj.scope}</td>
                                <td className="px-3 py-2 font-mono font-semibold">{obj.objectName}</td>
                                <td className="px-3 py-2">
                                  <div className="flex flex-wrap gap-1">
                                    {obj.isOwner ? (
                                      <Badge variant="ok">{t("roles.accessCard.ownerAllBadge")}</Badge>
                                    ) : (
                                      obj.privileges.map((p) => (
                                        <Badge key={p} variant="mono">
                                          {p}
                                        </Badge>
                                      ))
                                    )}
                                  </div>
                                </td>
                                <td className="px-3 py-2">
                                  <div className="flex flex-wrap gap-1">
                                    {obj.sources.map((src) => (
                                      <SourcePill key={src} source={src} />
                                    ))}
                                  </div>
                                </td>
                                <td className="px-3 py-2 text-right">
                                  {obj.directGrant && !obj.isOwner ? (
                                    <Button
                                      type="button"
                                      variant="ghost"
                                      size="xs"
                                      className="text-destructive hover:text-destructive"
                                      disabled={revokingGrantId === obj.directGrant.id}
                                      onClick={() => onRevokeGrant(obj.directGrant!)}
                                    >
                                      {revokingGrantId === obj.directGrant.id
                                        ? t("roles.accessCard.revoking")
                                        : t("roles.accessCard.revoke")}
                                    </Button>
                                  ) : (
                                    <span className="text-[11px] text-muted-foreground">
                                      {obj.isOwner
                                        ? t("roles.accessCard.viaOwnership")
                                        : t("roles.accessCard.viaSources", { sources: obj.sources.join(", ") })}
                                    </span>
                                  )}
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}

function SourcePill({ source }: { source: RoleGrantItem["source"] }) {
  const { t } = useTranslation();
  switch (source) {
    case "owner":
      return <Badge variant="ok">{t("roles.accessCard.sourceOwner")}</Badge>;
    case "direct":
      return <Badge variant="default">{t("roles.accessCard.sourceDirect")}</Badge>;
    case "inherited":
      return <Badge variant="neutral">{t("roles.accessCard.sourceInherited")}</Badge>;
    case "PUBLIC":
      return <Badge variant="warn">{t("roles.accessCard.sourcePublic")}</Badge>;
  }
}
