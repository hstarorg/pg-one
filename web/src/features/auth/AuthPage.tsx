import { useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/shared/ui/button";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { errorMessage } from "../../shared/api/client";
import { Panel } from "../../shared/ui/Panel";
import { setupAdministrator, signIn } from "./api";
import { useUpdateSession } from "./session";

export function AuthPage({ mode }: { mode: "setup" | "login" }) {
  const { t } = useTranslation();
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
      if (setup) {
        const createdState = await setupAdministrator(credentials);
        await updateSession(createdState);
        const signedInSession = await signIn(credentials);
        await updateSession(signedInSession);
      } else {
        const session = await signIn(credentials);
        await updateSession(session);
      }
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setPending(false);
    }
  }

  return (
    <Panel title={setup ? t("auth.setupTitle") : t("auth.loginTitle")}>
      <p>
        {setup ? t("auth.setupDescription") : t("auth.loginDescription")}
      </p>
      <form className="form" onSubmit={submit} aria-busy={pending}>
        <div className="field">
          <Label htmlFor="username">{t("auth.username")}</Label>
          <Input id="username" autoComplete="username" name="username" maxLength={64} required />
        </div>
        <div className="field">
          <Label htmlFor="password">{t("auth.password")}</Label>
          <Input
            id="password"
            name="password"
            type="password"
            autoComplete={setup ? "new-password" : "current-password"}
            aria-describedby={setup ? "password-hint" : undefined}
            minLength={setup ? 8 : undefined}
            maxLength={1024}
            required
          />
          {setup && <small id="password-hint">{t("auth.passwordHint")}</small>}
        </div>
        {error && (
          <p className="error" role="alert">
            {error}
          </p>
        )}
        <Button className="min-h-11" disabled={pending} type="submit">
          {pending
            ? setup
              ? t("auth.creatingAccount")
              : t("auth.signingIn")
            : setup
              ? t("auth.createAccount")
              : t("auth.signIn")}
        </Button>
      </form>
    </Panel>
  );
}
