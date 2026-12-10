import { useState, type FormEvent } from "react";
import { Link } from "react-router";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { APIError, errorMessage } from "../../shared/api/client";
import { Panel } from "../../shared/ui/Panel";
import { changePassword } from "./api";
import { useUpdateSession } from "./session";

export function AccountPage({ username }: { username: string }) {
  const updateSession = useUpdateSession();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");

  async function submitPassword(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const currentPassword = String(form.get("currentPassword") ?? "");
    const newPassword = String(form.get("newPassword") ?? "");
    const confirmPassword = String(form.get("confirmPassword") ?? "");

    if (newPassword !== confirmPassword) {
      setError("New password confirmation does not match.");
      return;
    }

    setPending(true);
    setError("");
    try {
      await changePassword(currentPassword, newPassword);
      await updateSession({ initialized: true, authenticated: false });
    } catch (cause) {
      if (cause instanceof APIError && cause.status === 401) {
        await updateSession({ initialized: true, authenticated: false });
      } else {
        setError(errorMessage(cause));
      }
    } finally {
      setPending(false);
    }
  }

  return (
    <Panel title="Account settings">
      <div className="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-[#fbfbf9] px-3.5 py-2.5 text-xs">
        <div>
          <span className="text-muted-foreground">Administrator </span>
          <strong className="font-mono text-sm text-foreground">{username}</strong>
        </div>
        <Badge variant="ok">Active session</Badge>
      </div>

      <form className="form" onSubmit={(e) => void submitPassword(e)} aria-busy={pending}>
        <div className="field">
          <Label htmlFor="current-password">Current password</Label>
          <Input
            id="current-password"
            autoComplete="current-password"
            name="currentPassword"
            type="password"
            maxLength={1024}
            required
          />
        </div>
        <div className="field">
          <Label htmlFor="new-password">New password</Label>
          <Input
            id="new-password"
            name="newPassword"
            type="password"
            autoComplete="new-password"
            aria-describedby="change-password-hint"
            minLength={8}
            maxLength={1024}
            placeholder="At least 8 characters"
            required
          />
        </div>
        <div className="field">
          <Label htmlFor="confirm-password">Confirm new password</Label>
          <Input
            id="confirm-password"
            name="confirmPassword"
            type="password"
            autoComplete="new-password"
            minLength={8}
            maxLength={1024}
            required
          />
          <small id="change-password-hint">
            Changing your password signs you out of all active sessions.
          </small>
        </div>

        {error && (
          <p className="error" role="alert">
            {error}
          </p>
        )}

        <div className="actions">
          <Button className="min-h-11" disabled={pending} type="submit">
            {pending ? "Updating password…" : "Update password"}
          </Button>
          <Button render={<Link to="/" />} variant="outline" className="min-h-11">
            Cancel
          </Button>
        </div>
      </form>
    </Panel>
  );
}
