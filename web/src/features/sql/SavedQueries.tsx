import { useState, type FormEvent } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { errorMessage } from "@/shared/api/client";
import { Button } from "@/shared/ui/button";
import { Dialog, DialogClose, DialogContent, DialogDescription, DialogTitle } from "@/shared/ui/dialog";
import { Input } from "@/shared/ui/input";
import { Label } from "@/shared/ui/label";
import { deleteSavedQuery, listSavedQueries, saveQuery, type SavedQuery } from "./api";

export function SavedQueries({ serverId, databaseId, databaseName, readSql, onOpen }: {
  serverId: string;
  databaseId?: string;
  databaseName: string;
  readSql: () => string;
  onOpen: (saved: SavedQuery) => void;
}) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const key = ["queries", serverId, "saved"] as const;
  const saved = useQuery({ queryKey: key, queryFn: ({ signal }) => listSavedQueries(serverId, signal) });
  const [draft, setDraft] = useState<{ databaseId: string; databaseName: string; sql: string }>();
  const [name, setName] = useState("");
  const create = useMutation({
    mutationFn: (data: { databaseId: string; name: string; sql: string }) => saveQuery(serverId, data),
    onSuccess: (item) => {
      queryClient.setQueryData<SavedQuery[]>(key, (entries) => [item, ...(entries ?? [])]);
      void queryClient.invalidateQueries({ queryKey: key });
      setDraft(undefined);
    },
  });
  const remove = useMutation({
    mutationFn: (id: string) => deleteSavedQuery(serverId, id),
    onSuccess: (_, id) => {
      queryClient.setQueryData<SavedQuery[]>(key, (entries) => entries?.filter((item) => item.id !== id));
      void queryClient.invalidateQueries({ queryKey: key });
    },
  });

  function submit(event: FormEvent) {
    event.preventDefault();
    if (draft && name.trim()) create.mutate({ name, databaseId: draft.databaseId, sql: draft.sql });
  }

  return (
    <section className="rounded-lg border border-border bg-card p-4" aria-labelledby="saved-queries-heading">
      <div className="flex items-center justify-between gap-2">
        <h2 id="saved-queries-heading" className="text-xs font-semibold text-muted-foreground">
          {t("sql.saved.title")}
        </h2>
        <Button type="button" variant="outline" size="xs" disabled={!databaseId}
          onClick={() => {
            if (!databaseId) return;
            create.reset();
            setName("");
            setDraft({ databaseId, databaseName, sql: readSql() });
          }}>
          {t("sql.saved.saveQuery")}
        </Button>
      </div>
      {saved.isError && <p role="alert" className="mt-2 text-xs text-destructive">{errorMessage(saved.error)}</p>}
      {remove.isError && <p role="alert" className="mt-2 text-xs text-destructive">{errorMessage(remove.error)}</p>}
      {saved.data?.length === 0 && <p className="mt-2 text-xs text-muted-foreground">{t("sql.saved.empty")}</p>}
      {Boolean(saved.data?.length) && (
        <ul className="mt-2 max-h-56 divide-y divide-border overflow-y-auto text-xs">
          {saved.data?.map((item) => (
            <li key={item.id} className="flex items-center justify-between gap-2 py-2">
              <button type="button" className="min-w-0 text-left hover:underline" onClick={() => onOpen(item)}>
                <span className="block truncate font-medium text-primary">{item.name}</span>
                <span className="block truncate font-mono text-muted-foreground">{item.databaseName}</span>
              </button>
              <Button type="button" size="xs" variant="ghost" aria-label={t("sql.saved.removeAria", { name: item.name })}
                disabled={remove.isPending} onClick={() => remove.mutate(item.id)}>
                {t("common.remove")}
              </Button>
            </li>
          ))}
        </ul>
      )}
      <Dialog open={Boolean(draft)} onOpenChange={(open) => { if (!open && !create.isPending) setDraft(undefined); }}>
        <DialogContent size="sm">
          <DialogTitle>{t("sql.saved.dialogTitle")}</DialogTitle>
          <DialogDescription>{t("sql.saved.dialogDesc", { db: draft?.databaseName ?? "" })}</DialogDescription>
          <form onSubmit={submit} className="grid gap-3">
            <div className="grid gap-1.5">
              <Label htmlFor="saved-query-name">{t("sql.saved.queryNameLabel")}</Label>
              <Input id="saved-query-name" value={name} onChange={(event) => setName(event.target.value)} required maxLength={120} />
            </div>
            {create.isError && <p role="alert" className="text-sm text-destructive">{errorMessage(create.error)}</p>}
            <div className="flex justify-end gap-2">
              <DialogClose render={<Button type="button" variant="outline" disabled={create.isPending} />}>
                {t("common.cancel")}
              </DialogClose>
              <Button type="submit" disabled={!name.trim() || create.isPending}>{t("common.save")}</Button>
            </div>
          </form>
        </DialogContent>
      </Dialog>
    </section>
  );
}
