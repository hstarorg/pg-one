import { useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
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
  const { t } = useTranslation();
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
      setError(t("account.passwordMismatch"));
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
    <Panel title={t("account.title")}>
      <div className="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-md border border-border bg-[#fbfbf9] px-3.5 py-2.5 text-xs">
        <div>
          <span className="text-muted-foreground">{t("account.administratorLabel")} </span>
          <strong className="font-mono text-sm text-foreground">{username}</strong>
        </div>
        <Badge variant="ok">{t("account.activeSession")}</Badge>
      </div>

      <form className="form" onSubmit={(e) => void submitPassword(e)} aria-busy={pending}>
        <div className="field">
          <Label htmlFor="current-password">{t("account.currentPassword")}</Label>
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
          <Label htmlFor="new-password">{t("account.newPassword")}</Label>
          <Input
            id="new-password"
            name="newPassword"
            type="password"
            autoComplete="new-password"
            aria-describedby="change-password-hint"
            minLength={8}
            maxLength={1024}
            placeholder={t("account.newPasswordPlaceholder")}
            required
          />
        </div>
        <div className="field">
          <Label htmlFor="confirm-password">{t("account.confirmNewPassword")}</Label>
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
            {t("account.passwordChangeHint")}
          </small>
        </div>

        {error && (
          <p className="error" role="alert">
            {error}
          </p>
        )}

        <div className="actions">
          <Button className="min-h-11" disabled={pending} type="submit">
            {pending ? t("account.updatingPassword") : t("account.updatePassword")}
          </Button>
          <Button render={<Link to="/" />} variant="outline" className="min-h-11">
            {t("common.cancel")}
          </Button>
        </div>
      </form>
    </Panel>
  );
}
