import { useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useParams } from "react-router";
import { errorMessage } from "@/shared/api/client";
import { Badge } from "@/shared/ui/badge";
import { Button } from "@/shared/ui/button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/shared/ui/tabs";
import { getServerBackupOverview } from "../backups/api";
import { listServerQueryHistory } from "../sql/api";
import { listServerTicketsPage } from "../tickets/api";
import { listServerAuditEvents, useRetiredServers } from "./api";

export function ServerHistoryPage() {
  const { serverId } = useParams();
  const retired = useRetiredServers();
  const server = retired.data?.find((item) => item.id === serverId);

  return (
    <section className="mx-auto max-w-5xl" aria-labelledby="history-heading">
      <Link to="/servers" className="text-sm font-medium text-primary hover:underline">Servers</Link>
      <header className="mb-5 mt-3 border-b border-border pb-4">
        <h1 id="history-heading" className="text-2xl font-bold">{server?.name ?? "Server history"}</h1>
        {server && <p className="mt-1 text-sm text-muted-foreground">Retired {formatDate(server.retiredAt)}</p>}
      </header>
      {retired.isPending && <p role="status">Loading server history…</p>}
      {retired.isError && <p role="alert">{errorMessage(retired.error)}</p>}
      {!server && retired.isSuccess && <p>Retired server not found.</p>}
      {server && (
        <Tabs key={server.id} defaultValue="tickets">
          <TabsList aria-label="Server history categories" className="max-w-full flex-wrap">
            <TabsTrigger value="tickets">Tickets</TabsTrigger>
            <TabsTrigger value="audit">Audit events</TabsTrigger>
            <TabsTrigger value="backups">Backups</TabsTrigger>
            <TabsTrigger value="queries">Query history</TabsTrigger>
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

function formatDate(value: string) {
  return new Date(value).toLocaleString();
}

function HistoryList({ pending, error, children, empty }: {
  pending: boolean;
  error: Error | null;
  children?: ReactNode[];
  empty: string;
}) {
  if (pending) return <p role="status">Loading records…</p>;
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
  return (
    <li>
      <details>
        <summary className="cursor-pointer rounded-sm px-4 py-3 text-sm focus-visible:outline-ring">
          <span className="ml-1 break-all font-medium">{title}</span>
          <Badge variant="neutral" className="mx-2">{status.replaceAll("_", " ")}</Badge>
          <time dateTime={date} className="text-xs text-muted-foreground">{formatDate(date)}</time>
        </summary>
        <div className="space-y-2 px-5 pb-4 text-sm">{children}</div>
      </details>
    </li>
  );
}

function TicketHistory({ serverId }: { serverId: string }) {
  const [cursor, setCursor] = useState<string>();
  const tickets = useQuery({
    queryKey: ["tickets", serverId, "archive", cursor],
    queryFn: ({ signal }) => listServerTicketsPage(serverId, { cursor, limit: 20 }, signal),
  });
  return (
    <>
      <HistoryList pending={tickets.isPending} error={tickets.error} empty="No tickets recorded.">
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
        {cursor && <Button type="button" variant="outline" onClick={() => setCursor(undefined)}>Latest tickets</Button>}
        {tickets.data?.hasMore && (
          <Button type="button" variant="outline" onClick={() => setCursor(tickets.data?.nextCursor)}>Older tickets</Button>
        )}
      </div>
    </>
  );
}

function AuditHistory({ serverId }: { serverId: string }) {
  const events = useQuery({
    queryKey: ["servers", serverId, "archived-audit"],
    queryFn: ({ signal }) => listServerAuditEvents(serverId, 100, signal),
  });
  return (
    <HistoryList pending={events.isPending} error={events.error} empty="No audit events recorded.">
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
  const backup = useQuery({
    queryKey: ["backups", serverId, "archive"],
    queryFn: ({ signal }) => getServerBackupOverview(serverId, signal),
  });
  return (
    <>
      <h2 className="mb-2 font-semibold">Backup sets</h2>
      <HistoryList pending={backup.isPending} error={backup.error} empty="No backup sets recorded.">
        {backup.data?.sets.map((set) => (
          <HistoryEntry key={set.id} title={set.label} status={set.availability} date={set.startedAt}>
            <p>{set.restoreGuide.repositorySummary}</p>
            {set.latestDrill && <p>{set.latestDrill.notes}</p>}
            <pre className="overflow-auto bg-muted/50 p-3 text-xs">{set.restoreGuide.commandSnippet}</pre>
          </HistoryEntry>
        ))}
      </HistoryList>
      <h2 className="mb-2 mt-5 font-semibold">Backup runs</h2>
      <HistoryList pending={backup.isPending} error={backup.error} empty="No backup runs recorded.">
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
  const queries = useQuery({
    queryKey: ["queries", serverId, "archive"],
    queryFn: ({ signal }) => listServerQueryHistory(serverId, { limit: 100 }, signal),
  });
  return (
    <HistoryList pending={queries.isPending} error={queries.error} empty="No query history recorded.">
      {queries.data?.map((query) => (
        <HistoryEntry key={query.id} title={query.databaseName} status={query.status} date={query.createdAt}>
          <pre className="max-h-60 overflow-auto bg-muted/50 p-3 text-xs">{query.sqlText}</pre>
        </HistoryEntry>
      ))}
    </HistoryList>
  );
}
