import { useState, type FormEvent } from "react";
import { useNavigate, useParams } from "react-router";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import { serverPath, type MockServer } from "../servers/mockServers";
import { useMockWorkspace } from "../workspace/mockWorkspace";

export function RolesPage({ server }: { server: MockServer }) {
  const { roleOid } = useParams();
  const navigate = useNavigate();
  const { getWorkspace, createRole, toggleRoleLogin, rotateRolePassword, applyRoleGrantTemplate } = useMockWorkspace();
  const ws = getWorkspace(server);
  const base = serverPath(server.id);

  const selectedRole =
    (roleOid ? ws.roles.find((r) => String(r.oid) === roleOid) : undefined) ??
    ws.roles.find((r) => !r.isSuperuser) ??
    ws.roles[0];

  const [createOpen, setCreateOpen] = useState(false);
  const [roleName, setRoleName] = useState("");
  const [canLogin, setCanLogin] = useState(true);
  const [generatedPassword, setGeneratedPassword] = useState("");
  const [memberGroup, setMemberGroup] = useState<string>("__none__");

  const [grantOpen, setGrantOpen] = useState(false);
  const [grantDb, setGrantDb] = useState(ws.databases.find((d) => !d.isTemplate)?.name ?? "commerce");
  const [grantSchema, setGrantSchema] = useState("public");
  const [grantTemplate, setGrantTemplate] = useState<"readonly" | "readwrite">("readonly");
  const [includeDefaults, setIncludeDefaults] = useState(true);

  const [feedbackBanner, setFeedbackBanner] = useState("");

  function handleCreateRole(e: FormEvent) {
    e.preventDefault();
    const trimmed = roleName.trim();
    if (!trimmed) return;
    const created = createRole(server, {
      name: trimmed,
      canLogin,
      memberOf: memberGroup !== "__none__" ? memberGroup : undefined,
    });
    setCreateOpen(false);
    setRoleName("");
    setGeneratedPassword("");
    setFeedbackBanner(
      `Created role "${created.name}". Password was transmitted once and is redacted from all logs and audit history.`
    );
    navigate(`${base}/roles/${created.oid}`);
  }

  function handleRotatePassword() {
    if (!selectedRole) return;
    rotateRolePassword(server, selectedRole.oid);
    const ephemeral = `pg1_${crypto.getRandomValues(new Uint32Array(2)).join("")}`;
    setFeedbackBanner(
      `Rotated password for "${selectedRole.name}". Copy one-time secret now: ${ephemeral} (never shown again).`
    );
  }

  function handleToggleLogin() {
    if (!selectedRole) return;
    const disabling = selectedRole.canLogin;
    toggleRoleLogin(server, selectedRole.oid);
    setFeedbackBanner(
      disabling
        ? `Disabled LOGIN on "${selectedRole.name}". Note: existing active PostgreSQL connections remain open until terminated.`
        : `Re-enabled LOGIN on "${selectedRole.name}".`
    );
  }

  function handleApplyGrant(e: FormEvent) {
    e.preventDefault();
    if (!selectedRole) return;
    applyRoleGrantTemplate(server, selectedRole.oid, {
      databaseName: grantDb,
      schemaName: grantSchema,
      template: grantTemplate,
      includeDefaultPrivileges: includeDefaults,
    });
    setGrantOpen(false);
    setFeedbackBanner(
      `Applied ${grantTemplate === "readwrite" ? "Read-Write" : "Read-Only"} privilege template on ${grantDb}.${grantSchema} to "${selectedRole.name}".`
    );
  }

  const targetDatabaseObj = ws.databases.find((d) => d.name === grantDb) ?? ws.databases[0];
  const availableSchemas = targetDatabaseObj.schemas.filter((s) => !s.isSystem);

  return (
    <section className="w-full min-w-0" aria-labelledby="roles-heading">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 id="roles-heading" className="text-3xl font-bold tracking-tight">
            Roles &amp; privileges
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            Cluster-wide PostgreSQL roles, group memberships, and scoped Read-Only / Read-Write authorization templates.
          </p>
        </div>
        <Button type="button" className="min-h-10 px-4" onClick={() => setCreateOpen(true)}>
          Create role
        </Button>
      </div>

      {feedbackBanner && (
        <div
          className="mb-5 flex items-center justify-between gap-3 rounded-md border border-[#a9d5ba] bg-[#edf8f1] px-4 py-3 text-xs text-[#1b6539]"
          role="status"
        >
          <span className="font-mono wrap-anywhere">{feedbackBanner}</span>
          <button type="button" className="shrink-0 font-semibold underline" onClick={() => setFeedbackBanner("")}>
            Dismiss
          </button>
        </div>
      )}

      <div className="grid items-start gap-6 lg:grid-cols-[310px_1fr]">
        {/* Role List */}
        <aside className="rounded-lg border border-border bg-card">
          <div className="border-b border-border px-4 py-3 text-xs font-semibold text-muted-foreground">
            Cluster roles ({ws.roles.length})
          </div>
          <ul className="divide-y divide-border">
            {ws.roles.map((role) => {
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
                      <p className="mt-0.5 text-xs text-muted-foreground">
                        {role.memberOf.length > 0 ? `member of ${role.memberOf.join(", ")}` : "no group memberships"}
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
                  {selectedRole.isSuperuser && <Badge variant="warn">SUPERUSER (read-only)</Badge>}
                  {selectedRole.replication && <Badge variant="mono">REPLICATION</Badge>}
                  {selectedRole.bypassRls && <Badge variant="mono">BYPASSRLS</Badge>}
                </div>
                {selectedRole.note && <p className="mt-1.5 text-xs text-muted-foreground">{selectedRole.note}</p>}
              </div>

              {!selectedRole.isSuperuser && (
                <div className="flex flex-wrap items-center gap-2">
                  <Button type="button" variant="outline" size="sm" onClick={handleToggleLogin}>
                    {selectedRole.canLogin ? "Disable login" : "Enable login"}
                  </Button>
                  {selectedRole.canLogin && (
                    <Button type="button" variant="outline" size="sm" onClick={handleRotatePassword}>
                      Reset password
                    </Button>
                  )}
                  <Button type="button" size="sm" onClick={() => setGrantOpen(true)}>
                    Grant template
                  </Button>
                </div>
              )}
            </div>

            {/* Attributes & Inheritance Notice */}
            <div className="grid gap-3 rounded-md border border-border bg-[#fbfbf9] p-3.5 text-xs sm:grid-cols-3">
              <div>
                <span className="text-muted-foreground">Role attributes</span>
                <p className="mt-1 font-mono font-medium">
                  {[
                    selectedRole.canLogin ? "LOGIN" : "NOLOGIN",
                    selectedRole.canCreateDb ? "CREATEDB" : null,
                    selectedRole.canCreateRole ? "CREATEROLE" : null,
                  ]
                    .filter(Boolean)
                    .join(", ")}
                </p>
              </div>
              <div>
                <span className="text-muted-foreground">Group memberships</span>
                <p className="mt-1 font-mono font-medium">
                  {selectedRole.memberOf.length > 0 ? selectedRole.memberOf.join(", ") : "None"}
                </p>
              </div>
              <div>
                <span className="text-muted-foreground">Additional privilege sources</span>
                <p className="mt-1 text-muted-foreground">
                  Effective access also includes <code className="font-mono">PUBLIC</code>, object ownership, inherited
                  roles, and table RLS policies.
                </p>
              </div>
            </div>

            {/* Known Grants Table */}
            <div>
              <h3 className="mb-2.5 text-sm font-semibold">Known grants &amp; privilege sources</h3>
              {selectedRole.grants.length === 0 ? (
                <p className="rounded-md border border-border p-4 text-xs text-muted-foreground">
                  {selectedRole.isSuperuser
                    ? "Superusers bypass all PostgreSQL privilege checks automatically."
                    : "No explicit object grants recorded yet. Click Grant template to authorize access to a database and schema."}
                </p>
              ) : (
                <div className="overflow-x-auto rounded-md border border-border">
                  <table className="w-full border-collapse text-left text-xs">
                    <thead>
                      <tr className="border-b border-border bg-[#fbfbf9] text-muted-foreground">
                        <th className="px-3.5 py-2.5">Scope</th>
                        <th className="px-3.5 py-2.5">Target</th>
                        <th className="px-3.5 py-2.5">Privileges</th>
                        <th className="px-3.5 py-2.5">Source</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-border">
                      {selectedRole.grants.map((g) => (
                        <tr key={g.id}>
                          <td className="px-3.5 py-2.5 font-mono font-semibold">{g.scope}</td>
                          <td className="px-3.5 py-2.5 font-mono">{g.target}</td>
                          <td className="px-3.5 py-2.5">
                            <div className="flex flex-wrap gap-1">
                              {g.privileges.map((p) => (
                                <Badge key={p} variant="mono">
                                  {p}
                                </Badge>
                              ))}
                            </div>
                          </td>
                          <td className="px-3.5 py-2.5">
                            <Badge variant={g.source === "direct" ? "default" : "neutral"}>{g.source}</Badge>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          </div>
        )}
      </div>

      {/* Create Role Modal */}
      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent>
          <div>
            <DialogTitle>Create PostgreSQL role</DialogTitle>
            <DialogDescription className="mt-1">
              Creates a standard non-superuser role. Sensitive attributes (SUPERUSER, REPLICATION, BYPASSRLS) are never
              granted from the Web UI.
            </DialogDescription>
          </div>
          <form onSubmit={handleCreateRole} className="grid gap-4">
            <div className="field">
              <Label htmlFor="new-role-name">Role name</Label>
              <Input
                id="new-role-name"
                value={roleName}
                onChange={(e) => setRoleName(e.target.value)}
                placeholder="checkout_service"
                className="font-mono"
                required
              />
            </div>

            <Label htmlFor="new-role-login" className="cursor-pointer">
              <Checkbox id="new-role-login" checked={canLogin} onCheckedChange={(c) => setCanLogin(Boolean(c))} />
              Allow direct database login (<code className="font-mono text-xs">LOGIN</code>)
            </Label>

            {canLogin && (
              <div className="field">
                <Label htmlFor="new-role-pass">Initial password</Label>
                <Input
                  id="new-role-pass"
                  type="password"
                  value={generatedPassword}
                  onChange={(e) => setGeneratedPassword(e.target.value)}
                  placeholder="Enter password (only transmitted once)"
                  required
                />
              </div>
            )}

            <div className="field">
              <Label htmlFor="new-role-group">Add to group role (optional)</Label>
              <Select
                value={memberGroup}
                onValueChange={(v) => {
                  if (v) setMemberGroup(v);
                }}
              >
                <SelectTrigger id="new-role-group">
                  <SelectValue>{(v: string | null) => (!v || v === "__none__" ? "None" : v)}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="__none__">None</SelectItem>
                  {ws.roles
                    .filter((r) => !r.isSuperuser)
                    .map((r) => (
                      <SelectItem key={r.oid} value={r.name}>
                        <span className="font-mono">{r.name}</span>
                      </SelectItem>
                    ))}
                </SelectContent>
              </Select>
            </div>

            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
              <Button type="submit">Create role</Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>

      {/* Grant Template Modal */}
      <Dialog open={grantOpen} onOpenChange={setGrantOpen}>
        <DialogContent size="lg">
          <div>
            <DialogTitle>
              Apply authorization template to <span className="font-mono">{selectedRole?.name}</span>
            </DialogTitle>
            <DialogDescription className="mt-1">
              Expands database, schema, table, and sequence statements inside a single target-database transaction.
            </DialogDescription>
          </div>
          <form onSubmit={handleApplyGrant} className="grid gap-4">
            <div className="grid gap-4 sm:grid-cols-2">
              <div className="field">
                <Label htmlFor="grant-db">Target database</Label>
                <Select
                  value={grantDb}
                  onValueChange={(v) => {
                    if (v) {
                      setGrantDb(v);
                      setGrantSchema("public");
                    }
                  }}
                >
                  <SelectTrigger id="grant-db">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {ws.databases
                      .filter((d) => !d.isTemplate)
                      .map((d) => (
                        <SelectItem key={d.id} value={d.name}>
                          <span className="font-mono">{d.name}</span>
                        </SelectItem>
                      ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="field">
                <Label htmlFor="grant-schema">Target schema</Label>
                <Select
                  value={grantSchema}
                  onValueChange={(v) => {
                    if (v) setGrantSchema(v);
                  }}
                >
                  <SelectTrigger id="grant-schema">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {availableSchemas.map((s) => (
                      <SelectItem key={s.name} value={s.name}>
                        <span className="font-mono">{s.name}</span>
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            </div>

            <div className="grid gap-2">
              <span className="text-sm font-semibold">Privilege template</span>
              <div className="grid gap-3 sm:grid-cols-2">
                <button
                  type="button"
                  onClick={() => setGrantTemplate("readonly")}
                  className={`rounded-lg border p-3.5 text-left transition-colors ${
                    grantTemplate === "readonly"
                      ? "border-primary bg-accent/65"
                      : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-sm font-bold">Read-Only</span>
                    <Badge variant={grantTemplate === "readonly" ? "default" : "mono"}>SELECT</Badge>
                  </div>
                  <p className="mt-1 text-xs leading-relaxed text-muted-foreground">
                    Database <code className="font-mono">CONNECT</code>, schema <code className="font-mono">USAGE</code>
                    , and <code className="font-mono">SELECT</code> on all tables &amp; views.
                  </p>
                </button>

                <button
                  type="button"
                  onClick={() => setGrantTemplate("readwrite")}
                  className={`rounded-lg border p-3.5 text-left transition-colors ${
                    grantTemplate === "readwrite"
                      ? "border-primary bg-accent/65"
                      : "border-border bg-[#fbfbf9] hover:bg-muted/50"
                  }`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-sm font-bold">Read-Write</span>
                    <Badge variant={grantTemplate === "readwrite" ? "default" : "mono"}>DML + SEQ</Badge>
                  </div>
                  <p className="mt-1 text-xs leading-relaxed text-muted-foreground">
                    Schema <code className="font-mono">USAGE, CREATE</code>, table{" "}
                    <code className="font-mono">SELECT, INSERT, UPDATE, DELETE</code>, and sequence{" "}
                    <code className="font-mono">USAGE</code>.
                  </p>
                </button>
              </div>
            </div>

            <Label htmlFor="grant-defaults" className="cursor-pointer items-start text-xs leading-relaxed">
              <Checkbox
                id="grant-defaults"
                checked={includeDefaults}
                onCheckedChange={(c) => setIncludeDefaults(Boolean(c))}
                className="mt-0.5"
              />
              <span>
                Also configure <code className="font-mono">ALTER DEFAULT PRIVILEGES</code> for future tables &amp;
                sequences created in <code className="font-mono">{grantSchema}</code>
              </span>
            </Label>

            <div className="min-w-0 rounded-md border border-border bg-[#fbfbf9] p-3.5">
              <p className="mb-2 text-xs font-semibold text-muted-foreground">
                Expanded SQL manifest ({grantDb}.{grantSchema}):
              </p>
              <pre className="overflow-x-auto font-mono text-xs leading-relaxed text-foreground">
                {[
                  `GRANT CONNECT ON DATABASE "${grantDb}" TO "${selectedRole?.name}";`,
                  `GRANT ${grantTemplate === "readwrite" ? "USAGE, CREATE" : "USAGE"} ON SCHEMA "${grantSchema}" TO "${selectedRole?.name}";`,
                  `GRANT ${grantTemplate === "readwrite" ? "SELECT, INSERT, UPDATE, DELETE" : "SELECT"} ON ALL TABLES IN SCHEMA "${grantSchema}" TO "${selectedRole?.name}";`,
                  ...(grantTemplate === "readwrite"
                    ? [
                        `GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA "${grantSchema}" TO "${selectedRole?.name}";`,
                      ]
                    : []),
                  ...(includeDefaults
                    ? [
                        `ALTER DEFAULT PRIVILEGES IN SCHEMA "${grantSchema}"\n  GRANT ${grantTemplate === "readwrite" ? "SELECT, INSERT, UPDATE, DELETE" : "SELECT"} ON TABLES TO "${selectedRole?.name}";`,
                      ]
                    : []),
                ].join("\n")}
              </pre>
            </div>

            <div className="flex justify-end gap-2 pt-2">
              <DialogClose render={<Button type="button" variant="ghost" />}>Cancel</DialogClose>
              <Button type="submit">Execute grant manifest</Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>
    </section>
  );
}
