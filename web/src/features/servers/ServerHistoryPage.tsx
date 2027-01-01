import { useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { Link, useParams } from "react-router";
import { formatDateTime } from "@/i18n";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/shared/ui/tabs";
import { getServerBackupOverview } from "../backups/api";
import { listServerQueryHistory } from "../sql/api";
import { listServerTicketsPage } from "../tickets/api";
import { listServerAuditEvents, useRetiredServers } from "./api";

export function ServerHistoryPage() {
  const { t, i18n } = useTranslation();
  const { serverId } = useParams();
  const retired = useRetiredServers();
  const server = retired.data?.find((item) => item.id === serverId);

  return (
    <section className="mx-auto max-w-5xl" aria-labelledby="history-heading">
      <Link to="/servers" className="text-sm font-medium text-primary hover:underline">
        {t("servers.history.backToServers")}
      </Link>
      <header className="mb-5 mt-3 border-b border-border pb-4">
        <h1 id="history-heading" className="text-2xl font-bold">
          {server?.name ?? t("servers.history.defaultTitle")}
        </h1>
        {server && (
          <p className="mt-1 text-sm text-muted-foreground">
            {t("servers.history.retiredAt", { date: formatDateTime(server.retiredAt, i18n.language) })}
          </p>
        )}
      </header>
      {retired.isPending && <p role="status">{t("servers.history.loadingHistory")}</p>}
      {retired.isError && <p role="alert">{errorMessage(retired.error)}</p>}
      {!server && retired.isSuccess && <p>{t("servers.history.notFound")}</p>}
      {server && (
        <Tabs key={server.id} defaultValue="tickets">
          <TabsList aria-label={t("servers.history.categoriesAria")} className="max-w-full flex-wrap">
            <TabsTrigger value="tickets">{t("servers.history.tabTickets")}</TabsTrigger>
            <TabsTrigger value="audit">{t("servers.history.tabAudit")}</TabsTrigger>
            <TabsTrigger value="backups">{t("servers.history.tabBackups")}</TabsTrigger>
            <TabsTrigger value="queries">{t("servers.history.tabQueries")}</TabsTrigger>
          </TabsList>
          <TabsContent value="tickets"><TicketHistory serverId={server.id} /></TabsContent>
          <TabsContent value="audit"><AuditHistory serverId={server.id} /></TabsContent>
          <TabsContent value="backups"><BackupHistory serverId={server.id} /></TabsContent>
          <TabsContent value="queries"><QueryHistory serverId={server.id} /></TabsContent>
        </Tabs>
      )}
    </section>
  );
}

function HistoryList({ pending, error, children, empty }: {
  pending: boolean;
  error: Error | null;
  children?: ReactNode[];
  empty: string;
}) {
  const { t } = useTranslation();
  if (pending) return <p role="status">{t("servers.history.loadingRecords")}</p>;
  if (error) return <p role="alert">{errorMessage(error)}</p>;
  if (!children?.length) return <p className="text-sm text-muted-foreground">{empty}</p>;
  return <ul className="divide-y divide-border rounded-lg border border-border bg-card">{children}</ul>;
}

function HistoryEntry({ title, status, date, children }: {
  title: string;
  status: string;
  date: string;
  children: ReactNode;
}) {
  const { i18n } = useTranslation();
  return (
    <li>
      <details>
        <summary className="cursor-pointer rounded-sm px-4 py-3 text-sm focus-visible:outline-ring">
          <span className="ml-1 break-all font-medium">{title}</span>
          <Badge variant="neutral" className="mx-2">{status.replaceAll("_", " ")}</Badge>
          <time dateTime={date} className="text-xs text-muted-foreground">{formatDateTime(date, i18n.language)}</time>
        </summary>
        <div className="space-y-2 px-5 pb-4 text-sm">{children}</div>
      </details>
    </li>
  );
}

function TicketHistory({ serverId }: { serverId: string }) {
  const { t } = useTranslation();
  const [cursor, setCursor] = useState<string>();
  const tickets = useQuery({
    queryKey: ["tickets", serverId, "archive", cursor],
    queryFn: ({ signal }) => listServerTicketsPage(serverId, { cursor, limit: 20 }, signal),
  });
  return (
    <>
      <HistoryList pending={tickets.isPending} error={tickets.error} empty={t("servers.history.emptyTickets")}>
        {tickets.data?.tickets.map((ticket) => (
          <HistoryEntry key={ticket.id} title={"#" + ticket.number + " " + ticket.title}
            status={ticket.status} date={ticket.createdAt}>
            <p>{ticket.databaseName} / {ticket.executionRole}</p>
            <p>{ticket.reason}</p>
            <pre className="max-h-60 overflow-auto rounded border border-border bg-muted/50 p-3 text-xs">{ticket.sqlText}</pre>
            {ticket.errorMessage && <p>{ticket.errorMessage}</p>}
          </HistoryEntry>
        ))}
      </HistoryList>
      <div className="mt-3 flex gap-2">
        {cursor && (
          <Button type="button" variant="outline" onClick={() => setCursor(undefined)}>
            {t("servers.history.latestTickets")}
          </Button>
        )}
        {tickets.data?.hasMore && (
          <Button type="button" variant="outline" onClick={() => setCursor(tickets.data?.nextCursor)}>
            {t("servers.history.olderTickets")}
          </Button>
        )}
      </div>
    </>
  );
}

function AuditHistory({ serverId }: { serverId: string }) {
  const { t } = useTranslation();
  const events = useQuery({
    queryKey: ["servers", serverId, "archived-audit"],
    queryFn: ({ signal }) => listServerAuditEvents(serverId, 100, signal),
  });
  return (
    <HistoryList pending={events.isPending} error={events.error} empty={t("servers.history.emptyAudit")}>
      {events.data?.map((event) => (
        <HistoryEntry key={event.id} title={event.action} status={event.outcome} date={event.createdAt}>
          <p>{event.actor} / {event.target}</p>
          <p className="whitespace-pre-wrap">{event.detail}</p>
        </HistoryEntry>
      ))}
    </HistoryList>
  );
}

function BackupHistory({ serverId }: { serverId: string }) {
  const { t } = useTranslation();
  const backup = useQuery({
    queryKey: ["backups", serverId, "archive"],
    queryFn: ({ signal }) => getServerBackupOverview(serverId, signal),
  });
  return (
    <>
      <h2 className="mb-2 font-semibold">{t("servers.history.backupSets")}</h2>
      <HistoryList pending={backup.isPending} error={backup.error} empty={t("servers.history.emptyBackupSets")}>
        {backup.data?.sets.map((set) => (
          <HistoryEntry key={set.id} title={set.label} status={set.availability} date={set.startedAt}>
            <p>{set.restoreGuide.repositorySummary}</p>
            {set.latestDrill && <p>{set.latestDrill.notes}</p>}
            <pre className="overflow-auto bg-muted/50 p-3 text-xs">{set.restoreGuide.commandSnippet}</pre>
          </HistoryEntry>
        ))}
      </HistoryList>
      <h2 className="mb-2 mt-5 font-semibold">{t("servers.history.backupRuns")}</h2>
      <HistoryList pending={backup.isPending} error={backup.error} empty={t("servers.history.emptyBackupRuns")}>
        {backup.data?.runs.map((run) => (
          <HistoryEntry key={run.id} title={run.backupSetLabel ?? run.action.replaceAll("_", " ")}
            status={run.status} date={run.createdAt}>
            <p>{run.errorMessage || run.skipReason || run.source}</p>
          </HistoryEntry>
        ))}
      </HistoryList>
    </>
  );
}

function QueryHistory({ serverId }: { serverId: string }) {
  const { t } = useTranslation();
  const queries = useQuery({
    queryKey: ["queries", serverId, "archive"],
    queryFn: ({ signal }) => listServerQueryHistory(serverId, { limit: 100 }, signal),
  });
  return (
    <HistoryList pending={queries.isPending} error={queries.error} empty={t("servers.history.emptyQueries")}>
      {queries.data?.map((query) => (
        <HistoryEntry key={query.id} title={query.databaseName} status={query.status} date={query.createdAt}>
          <pre className="max-h-60 overflow-auto bg-muted/50 p-3 text-xs">{query.sqlText}</pre>
        </HistoryEntry>
      ))}
    </HistoryList>
  );
}
