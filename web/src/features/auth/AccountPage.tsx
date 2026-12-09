import { useState, type FormEvent } from "react";
import { Button } from "@/shared/ui/button";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { APIError, errorMessage } from "../../shared/api/client";
import { Panel } from "../../shared/ui/Panel";
import { changePassword, signOut } from "./api";
import { useUpdateSession } from "./session";

export function AccountPage({ username }: { username: string }) {
  const updateSession = useUpdateSession();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");

  async function endSession(action: () => Promise<void>) {
    setPending(true);
    setError("");
    try {
      await action();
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

  function submitPassword(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const currentPassword = String(form.get("currentPassword") ?? "");
    const newPassword = String(form.get("newPassword") ?? "");
    void endSession(() => changePassword(currentPassword, newPassword));
  }

  return (
    <Panel title="Your account">
      <p>Signed in as <strong>{username}</strong>.</p>
      <form className="form" onSubmit={submitPassword} aria-busy={pending}>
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
            minLength={12}
            maxLength={1024}
            required
          />
          <small id="change-password-hint">Changing your password signs you out of all sessions.</small>
        </div>
        {error && <p className="error" role="alert">{error}</p>}
        <div className="actions">
          <Button className="min-h-11" disabled={pending} type="submit">Change password</Button>
          <Button variant="outline" className="min-h-11" disabled={pending} type="button" onClick={() => void endSession(signOut)}>
            Sign out
          </Button>
        </div>
      </form>
    </Panel>
  );
}
