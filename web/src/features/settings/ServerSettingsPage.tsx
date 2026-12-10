import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Checkbox } from "@/shared/ui/checkbox";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/shared/ui/select";
import {
  TLS_MODES,
  formatServerAddress,
  retireServerConnection,
  updateServerConfig,
  type ManagedServer,
  type TlsMode,
} from "../servers/api";
import { useMockWorkspace } from "../workspace/mockWorkspace";

export function ServerSettingsPage({
  server,
  onUpdated,
  onRetired,
}: {
  server: ManagedServer;
  onUpdated: (server: ManagedServer) => void;
  onRetired: (id: string) => void;
}) {
  const navigate = useNavigate();
  const { getWorkspace, recordAudit } = useMockWorkspace();
  const ws = getWorkspace(server);

  const [displayName, setDisplayName] = useState(server.name);
  const [tlsMode, setTlsMode] = useState<TlsMode>(server.tlsMode);
  const [caCertRef, setCaCertRef] = useState(server.caCertRef ?? "");
  const [adminUsername, setAdminUsername] = useState(server.adminUsername);
  const [newAdminPassword, setNewAdminPassword] = useState("");
  const [queryEnabled, setQueryEnabled] = useState(server.queryConnectionEnabled);
  const [queryUsername, setQueryUsername] = useState(server.queryUsername ?? "pgone_reader");
  const [newQueryPassword, setNewQueryPassword] = useState("");
  const [saving, setSaving] = useState(false);
  const [retiring, setRetiring] = useState(false);
  const [savedNotice, setSavedNotice] = useState("");
  const [errorNotice, setErrorNotice] = useState("");
  const [confirmRetire, setConfirmRetire] = useState(false);

  const needsCa = tlsMode === "verify-ca" || tlsMode === "verify-full";

  async function handleSave(e: FormEvent) {
    e.preventDefault();
    if (!displayName.trim()) return;
    setErrorNotice("");
    setSavedNotice("");
    setSaving(true);

    try {
      const updated = await updateServerConfig(server.id, {
        name: displayName.trim(),
        tlsMode,
        caCertRef: needsCa ? caCertRef.trim() : "",
        adminUsername: adminUsername.trim() || server.adminUsername,
        adminPassword: newAdminPassword || undefined,
        queryConnectionEnabled: queryEnabled,
        queryUsername: queryEnabled ? queryUsername.trim() : undefined,
        queryPassword: queryEnabled && newQueryPassword ? newQueryPassword : undefined,
      });

      onUpdated(updated);

      const rotatedParts = [
        newAdminPassword ? `admin (${updated.adminUsername})` : null,
        queryEnabled && newQueryPassword ? `query (${updated.queryUsername})` : null,
      ].filter(Boolean);

      recordAudit(
        updated,
        "server.settings.updated",
        updated.name,
        rotatedParts.length > 0
          ? `Updated settings and rotated credentials for ${rotatedParts.join(" & ")} (old pools closed)`
          : `Updated display name / TLS / query pool settings`
      );

      setNewAdminPassword("");
      setNewQueryPassword("");
      setSavedNotice("Settings saved and connection pool revision incremented.");
      window.setTimeout(() => setSavedNotice(""), 3000);
    } catch (cause) {
      setErrorNotice(errorMessage(cause));
    } finally {
      setSaving(false);
    }
  }

  async function handleRetire() {
    setErrorNotice("");
    setRetiring(true);
    try {
      await retireServerConnection(server.id);
      onRetired(server.id);
      navigate("/servers", { replace: true });
    } catch (cause) {
      setErrorNotice(errorMessage(cause));
      setRetiring(false);
    }
  }

  return (
    <section className="mx-auto w-full max-w-6xl" aria-labelledby="settings-heading">
      <div className="mb-6">
        <h1 id="settings-heading" className="text-3xl font-bold tracking-tight">
          Server settings
        </h1>
        <p className="mt-1 text-sm text-muted-foreground">
          Update display name, rotate admin / read-only query credentials, review audit events, or retire this server
          connection.
        </p>
      </div>

      {savedNotice && (
        <div className="mb-5 rounded-md border border-[#a9d5ba] bg-[#edf8f1] px-4 py-3 text-xs font-medium text-[#1b6539]">
          {savedNotice}
        </div>
      )}

      {errorNotice && (
        <div
          className="mb-5 rounded-r-md border-l-[3px] border-destructive bg-[#fcf0f1] px-4 py-3 text-xs text-[#812231]"
          role="alert"
        >
          {errorNotice}
        </div>
      )}

      <div className="grid gap-6 lg:grid-cols-[1.15fr_1fr]">
        {/* Connection & Credential Rotation */}
        <form onSubmit={handleSave} className="grid content-start gap-5 rounded-lg border border-border bg-card p-6">
          <div>
            <h2 className="text-base font-semibold">Connection &amp; credential rotation</h2>
            <p className="mt-0.5 font-mono text-xs text-muted-foreground">
              Bound endpoint: {formatServerAddress(server)}/{server.maintenanceDatabase}
            </p>
          </div>

          <div className="field">
            <Label htmlFor="set-name">Display name</Label>
            <Input id="set-name" value={displayName} onChange={(e) => setDisplayName(e.target.value)} required />
          </div>

          <div className="field">
            <Label htmlFor="set-tls">TLS policy</Label>
            <Select
              value={tlsMode}
              onValueChange={(v) => {
                if (v) setTlsMode(v as TlsMode);
              }}
            >
              <SelectTrigger id="set-tls">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {TLS_MODES.map((m) => (
                  <SelectItem key={m.value} value={m.value}>
                    <span className="font-mono font-semibold">{m.label}</span>
                    <span className="text-xs text-muted-foreground">{m.description}</span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          {needsCa && (
            <div className="field">
              <Label htmlFor="set-ca-ref">Root CA certificate reference</Label>
              <Input
                id="set-ca-ref"
                value={caCertRef}
                onChange={(e) => setCaCertRef(e.target.value)}
                placeholder="/etc/pg-one/certs/root-ca.pem"
                className="font-mono"
              />
            </div>
          )}

          <hr className="border-0 border-t border-border" />

          <div className="grid gap-3 sm:grid-cols-2">
            <div className="field">
              <Label htmlFor="set-admin-user">Admin role</Label>
              <Input
                id="set-admin-user"
                value={adminUsername}
                onChange={(e) => setAdminUsername(e.target.value)}
                className="font-mono"
              />
            </div>
            <div className="field">
              <Label htmlFor="set-admin-pass">Rotate admin password</Label>
              <Input
                id="set-admin-pass"
                type="password"
                value={newAdminPassword}
                onChange={(e) => setNewAdminPassword(e.target.value)}
                placeholder="Leave blank to keep stored secret"
              />
            </div>
          </div>

          <div className="grid gap-3">
            <Label htmlFor="set-query-toggle" className="cursor-pointer">
              <Checkbox
                id="set-query-toggle"
                checked={queryEnabled}
                onCheckedChange={(c) => setQueryEnabled(Boolean(c))}
              />
              Enable dedicated read-only query connection pool
            </Label>

            {queryEnabled && (
              <div className="grid gap-3 sm:grid-cols-2">
                <div className="field">
                  <Label htmlFor="set-query-user">Query role</Label>
                  <Input
                    id="set-query-user"
                    value={queryUsername}
                    onChange={(e) => setQueryUsername(e.target.value)}
                    className="font-mono"
                  />
                </div>
                <div className="field">
                  <Label htmlFor="set-query-pass">Rotate query password</Label>
                  <Input
                    id="set-query-pass"
                    type="password"
                    value={newQueryPassword}
                    onChange={(e) => setNewQueryPassword(e.target.value)}
                    placeholder="Leave blank to keep stored secret"
                  />
                </div>
              </div>
            )}
          </div>

          <div className="flex justify-end border-t border-border pt-4">
            <Button type="submit" className="min-h-10 px-5" disabled={saving}>
              {saving ? "Saving…" : "Save & rotate pools"}
            </Button>
          </div>
        </form>

        {/* Right column: Audit Trail + Retire Instance */}
        <div className="grid content-start gap-6">
          <section className="rounded-lg border border-border bg-card" aria-labelledby="audit-log-heading">
            <div className="border-b border-border px-5 py-3.5">
              <h2 id="audit-log-heading" className="font-semibold">
                Server operation events ({ws.auditEvents.length})
              </h2>
              <p className="text-xs text-muted-foreground">Append-only audit log with credential redaction</p>
            </div>
            <ul className="max-h-80 divide-y divide-border overflow-y-auto text-xs">
              {ws.auditEvents.map((evt) => (
                <li key={evt.id} className="px-5 py-3">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono font-semibold">{evt.action}</span>
                    <Badge variant="mono">{evt.actor}</Badge>
                  </div>
                  <p className="mt-1 text-muted-foreground">{evt.detail}</p>
                  <p className="mt-0.5 font-mono text-[10px] text-muted-foreground">
                    {evt.target} · {new Date(evt.createdAt).toLocaleString()}
                  </p>
                </li>
              ))}
            </ul>
          </section>

          <section className="rounded-lg border border-[#e3b2b9] bg-card p-5">
            <h2 className="text-sm font-semibold text-[#812231]">Retire server connection</h2>
            <p className="mt-1 text-xs text-muted-foreground">
              Stops future scheduled backups and removes <strong>{server.name}</strong> from active navigation. Database
              objects, roles, and existing pgBackRest repositories remain untouched on their hosts.
            </p>
            <div className="mt-4 flex flex-wrap items-center justify-between gap-3">
              <Label htmlFor="confirm-retire" className="cursor-pointer text-xs">
                <Checkbox
                  id="confirm-retire"
                  checked={confirmRetire}
                  onCheckedChange={(c) => setConfirmRetire(Boolean(c))}
                />
                Confirm no active jobs are running
              </Label>
              <Button
                type="button"
                variant="destructive"
                size="sm"
                disabled={!confirmRetire || retiring}
                onClick={() => void handleRetire()}
              >
                {retiring ? "Retiring…" : "Retire server"}
              </Button>
            </div>
          </section>
        </div>
      </div>
    </section>
  );
}
