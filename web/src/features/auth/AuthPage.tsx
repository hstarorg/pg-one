import { useState, type FormEvent } from "react";
import { Button } from "@/shared/ui/button";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { errorMessage } from "../../shared/api/client";
import { Panel } from "../../shared/ui/Panel";
import { setupAdministrator, signIn } from "./api";
import { useUpdateSession } from "./session";

export function AuthPage({ mode }: { mode: "setup" | "login" }) {
  const setup = mode === "setup";
  const updateSession = useUpdateSession();
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const credentials = {
      username: String(form.get("username") ?? ""),
      password: String(form.get("password") ?? ""),
    };

    setPending(true);
    setError("");
    try {
      const session = setup
        ? await setupAdministrator({ ...credentials, setupToken: String(form.get("setupToken") ?? "") })
        : await signIn(credentials);
      await updateSession(session);
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setPending(false);
    }
  }

  return (
    <Panel title={setup ? "Set up pg-one" : "Sign in to pg-one"}>
      {setup && <p>Create the administrator account for this installation.</p>}
      <form className="form" onSubmit={submit} aria-busy={pending}>
        {setup && (
          <div className="field">
            <Label htmlFor="setup-token">Setup token</Label>
            <Input
              id="setup-token"
              name="setupToken"
              type="password"
              autoComplete="off"
              aria-describedby="setup-hint"
              required
            />
            <small id="setup-hint">Use the token set when starting pg-one.</small>
          </div>
        )}
        <div className="field">
          <Label htmlFor="username">Username</Label>
          <Input id="username" autoComplete="username" name="username" maxLength={64} required />
        </div>
        <div className="field">
          <Label htmlFor="password">Password</Label>
          <Input
            id="password"
            name="password"
            type="password"
            autoComplete={setup ? "new-password" : "current-password"}
            aria-describedby={setup ? "password-hint" : undefined}
            minLength={setup ? 12 : undefined}
            maxLength={1024}
            required
          />
          {setup && <small id="password-hint">At least 12 characters.</small>}
        </div>
        {error && <p className="error" role="alert">{error}</p>}
        <Button className="min-h-11" disabled={pending} type="submit">
          {pending ? (setup ? "Creating account…" : "Signing in…") : (setup ? "Create account" : "Sign in")}
        </Button>
      </form>
    </Panel>
  );
}
