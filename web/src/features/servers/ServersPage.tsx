import { Link } from "react-router";
import { Button } from "@/shared/ui/button";
import { formatServerAddress, serverPath, useRetiredServers, type ManagedServer } from "./api";

export function ServersPage({ servers, currentServerId }: { servers: ManagedServer[]; currentServerId?: string }) {
  const retired = useRetiredServers();
  return (
    <section className="mx-auto w-full max-w-5xl" aria-labelledby="servers-heading">
      <div className="mb-5 flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 id="servers-heading" className="text-3xl font-bold tracking-tight">
            Servers
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            Select a registered PostgreSQL cluster or register a new instance.
          </p>
        </div>
        <Button render={<Link to="/servers/new" />} className="min-h-11 px-4">
          Add server
        </Button>
      </div>
      {servers.length === 0 ? (
        <div className="rounded-lg border border-border border-t-[3px] border-t-primary bg-card px-6 py-8">
          <h2 className="text-lg font-semibold">No PostgreSQL servers registered yet</h2>
          <p className="mt-1.5 max-w-xl text-sm text-muted-foreground">
            Register your first PostgreSQL instance with its maintenance database, TLS policy, and admin / read-only
            query roles to open its cluster overview.
          </p>
          <div className="mt-5">
            <Button render={<Link to="/servers/new" />} className="min-h-11 px-5">
              Add first server
            </Button>
          </div>
        </div>
      ) : (
        <ul className="rounded-lg border border-border bg-card">
          {servers.map((server) => {
            const isCurrent = server.id === currentServerId;
            return (
              <li key={server.id} className="group border-b border-border last:border-b-0">
                <Link
                  to={serverPath(server.id)}
                  className="flex flex-wrap items-center justify-between gap-4 px-5 py-4 hover:bg-accent group-first:rounded-t-lg group-last:rounded-b-lg"
                >
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-semibold wrap-anywhere">{server.name}</span>
                      {server.probe?.pgVersion && (
                        <span className="rounded border border-border bg-[#fbfbf9] px-2 py-0.5 font-mono text-xs text-muted-foreground">
                          {server.probe.pgVersion}
                        </span>
                      )}
                      {server.probe?.overall === "error" ? (
                        <span className="rounded border border-[#e3b2b9] bg-[#fcf0f1] px-2 py-0.5 text-xs font-medium text-[#812231]">
                          Connection issue
                        </span>
                      ) : server.probe?.overall === "ok" ? (
                        <span className="rounded border border-[#a9d5ba] bg-[#edf8f1] px-2 py-0.5 text-xs font-medium text-[#1b6539]">
                          Connected
                        </span>
                      ) : (
                        <span className="rounded border border-border bg-muted px-2 py-0.5 text-xs font-medium text-muted-foreground">
                          Registered
                        </span>
                      )}
                    </div>
                    <div className="mt-1.5 flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-xs text-muted-foreground">
                      <span>
                        {formatServerAddress(server)}/{server.maintenanceDatabase}
                      </span>
                      <span>tls={server.tlsMode}</span>
                      <span>admin={server.adminUsername}</span>
                      <span>
                        query={server.queryConnectionEnabled && server.queryUsername ? server.queryUsername : "unset"}
                      </span>
                    </div>
                  </div>
                  <span
                    className={`shrink-0 rounded-md px-2.5 py-1 text-sm font-semibold ${
                      isCurrent ? "bg-accent text-primary" : "text-primary"
                    }`}
                  >
                    {isCurrent ? "Current" : "Switch to server"}
                  </span>
                </Link>
              </li>
            );
          })}
        </ul>
      )}
      {retired.isError && (
        <Button type="button" variant="outline" className="mt-5" onClick={() => void retired.refetch()}>
          Retry loading retired servers
        </Button>
      )}
      {Boolean(retired.data?.length) && (
        <section className="mt-8" aria-labelledby="retired-heading">
          <h2 id="retired-heading" className="mb-3 text-base font-semibold">Retired servers</h2>
          <ul className="divide-y divide-border rounded-lg border border-border bg-card">
            {retired.data?.map((server) => (
              <li key={server.id}>
                <Link to={serverPath(server.id) + "/history"} className="flex flex-wrap items-center justify-between gap-2 px-5 py-3 hover:bg-accent">
                  <span className="font-semibold">{server.name}</span>
                  <span className="text-sm text-primary">View history</span>
                </Link>
              </li>
            ))}
          </ul>
        </section>
      )}
    </section>
  );
}
