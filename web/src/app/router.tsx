import { lazy, Suspense } from "react";
import { Navigate, Outlet, Route, Routes, useMatch, useNavigate } from "react-router";
import { Button } from "@/shared/ui/button";
import { AuthPage } from "../features/auth/AuthPage";
import { signOut } from "../features/auth/api";
import { useSession, useUpdateSession } from "../features/auth/session";
import { WorkspaceDraftProvider } from "../features/workspace/draftContext";
import { serverPath, useServers, type ManagedServer } from "../features/servers/api";
import { APIError, errorMessage } from "../shared/api/client";
import { Panel } from "../shared/ui/Panel";
import { Shell } from "./Shell";

const AccountPage = lazy(() =>
  import("../features/auth/AccountPage").then((m) => ({ default: m.AccountPage }))
);
const ServersPage = lazy(() =>
  import("../features/servers/ServersPage").then((m) => ({ default: m.ServersPage }))
);
const NewServerPage = lazy(() =>
  import("../features/servers/NewServerPage").then((m) => ({ default: m.NewServerPage }))
);
const ServerHomePage = lazy(() =>
  import("../features/servers/ServerHomePage").then((m) => ({ default: m.ServerHomePage }))
);
const CatalogExplorerPage = lazy(() =>
  import("../features/catalog/CatalogExplorerPage").then((m) => ({ default: m.CatalogExplorerPage }))
);
const RolesPage = lazy(() => import("../features/roles/RolesPage").then((m) => ({ default: m.RolesPage })));
const SqlWorkbenchPage = lazy(() =>
  import("../features/sql/SqlWorkbenchPage").then((m) => ({ default: m.SqlWorkbenchPage }))
);
const TicketsPage = lazy(() => import("../features/tickets/TicketsPage").then((m) => ({ default: m.TicketsPage })));
const BackupsPage = lazy(() => import("../features/backups/BackupsPage").then((m) => ({ default: m.BackupsPage })));
const ServerSettingsPage = lazy(() =>
  import("../features/settings/ServerSettingsPage").then((m) => ({ default: m.ServerSettingsPage }))
);
const ServerHistoryPage = lazy(() =>
  import("../features/servers/ServerHistoryPage").then((m) => ({ default: m.ServerHistoryPage }))
);

export function AppRouter() {
  const session = useSession();
  const updateSession = useUpdateSession();
  const current = session.data;

  const serverPrefixMatch = useMatch("/servers/:serverId/*");
  const isNewServerPage = Boolean(useMatch("/servers/new"));
  const matchedServerId = isNewServerPage ? undefined : serverPrefixMatch?.params.serverId;

  const navigate = useNavigate();
  const {
    servers,
    isLoading: serversLoading,
    isError: serversError,
    error: serversFetchError,
    refetch: refetchServers,
    routeServer,
    currentServer,
    upsertCachedServer,
    removeCachedServer,
    clearServersCache,
  } = useServers(Boolean(current?.authenticated), matchedServerId);

  if (!current) {
    return (
      <Shell authenticated={false}>
        <Panel title={session.isError ? "Could not connect" : "Loading PGOne"}>
          {session.isError ? (
            <>
              <p className="error" role="alert">
                {errorMessage(session.error)}
              </p>
              <div className="mt-5">
                <Button
                  type="button"
                  className="min-h-11"
                  disabled={session.isFetching}
                  onClick={() => void session.refetch()}
                >
                  {session.isFetching ? "Connecting…" : "Try again"}
                </Button>
              </div>
            </>
          ) : (
            <p role="status">Checking the application session.</p>
          )}
        </Panel>
      </Shell>
    );
  }

  async function handleSignOut() {
    try {
      await signOut();
    } catch (cause) {
      if (!(cause instanceof APIError && cause.status === 401)) {
        // Still clear local session cache if session expired on backend
      }
    }
    await clearServersCache();
    await updateSession({ initialized: true, authenticated: false });
  }

  if (current.authenticated && (serversLoading || serversError)) {
    return (
      <Shell authenticated={true} username={current.username} onSignOut={() => void handleSignOut()}>
        <Panel title={serversError ? "Could not load PostgreSQL servers" : "Loading servers"}>
          {serversError ? (
            <>
              <p className="error" role="alert">
                {errorMessage(serversFetchError)}
              </p>
              <div className="mt-5">
                <Button type="button" className="min-h-11" onClick={() => void refetchServers()}>
                  Retry
                </Button>
              </div>
            </>
          ) : (
            <p role="status">Loading registered PostgreSQL servers…</p>
          )}
        </Panel>
      </Shell>
    );
  }

  const defaultSignedInHome = currentServer ? serverPath(currentServer.id) : "/servers";
  const home = current.authenticated ? defaultSignedInHome : current.initialized ? "/login" : "/setup";

  function handleServerCreated(server: ManagedServer) {
    upsertCachedServer(server);
    navigate(serverPath(server.id), { replace: true });
  }

  return (
    <Shell
      authenticated={current.authenticated}
      username={current.username}
      onSignOut={() => void handleSignOut()}
      activeServer={currentServer}
      serverCount={servers.length}
      showServerNav={current.authenticated && Boolean(routeServer)}
    >
      <Suspense fallback={<div className="w-full text-sm text-muted-foreground">Loading module…</div>}>
        <Routes>
          <Route
            path="/setup"
            element={home === "/setup" ? <AuthPage mode="setup" /> : <Navigate to={home} replace />}
          />
          <Route
            path="/login"
            element={home === "/login" ? <AuthPage mode="login" /> : <Navigate to={home} replace />}
          />

          <Route element={current.authenticated ? <WorkspaceDraftProvider><Outlet /></WorkspaceDraftProvider> : <Navigate to={home} replace />}>
            <Route index element={<Navigate to={defaultSignedInHome} replace />} />
            <Route path="/account" element={<AccountPage username={current.username ?? ""} />} />
            <Route path="/servers" element={<ServersPage servers={servers} currentServerId={currentServer?.id} />} />
            <Route path="/servers/new" element={<NewServerPage onCreated={handleServerCreated} />} />
            <Route path="/servers/:serverId/history" element={<ServerHistoryPage />} />

            {/* Server-scoped module routes */}
            <Route
              path="/servers/:serverId"
              element={
                routeServer ? (
                  <ServerHomePage server={routeServer} onServerUpdated={upsertCachedServer} />
                ) : (
                  <Navigate to="/servers" replace />
                )
              }
            />
            <Route
              path="/servers/:serverId/databases"
              element={routeServer ? <CatalogExplorerPage server={routeServer} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/databases/:databaseId"
              element={routeServer ? <CatalogExplorerPage server={routeServer} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/databases/:databaseId/relations/:relationOid"
              element={routeServer ? <CatalogExplorerPage server={routeServer} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/roles"
              element={routeServer ? <RolesPage server={routeServer} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/roles/:roleOid"
              element={routeServer ? <RolesPage server={routeServer} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/sql"
              element={routeServer ? <SqlWorkbenchPage server={routeServer} servers={servers} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/tickets"
              element={routeServer ? <TicketsPage server={routeServer} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/tickets/new"
              element={
                routeServer ? <TicketsPage server={routeServer} createMode /> : <Navigate to="/servers" replace />
              }
            />
            <Route
              path="/servers/:serverId/tickets/:ticketId"
              element={routeServer ? <TicketsPage server={routeServer} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/backups"
              element={routeServer ? <BackupsPage server={routeServer} /> : <Navigate to="/servers" replace />}
            />
            <Route
              path="/servers/:serverId/settings"
              element={
                routeServer ? (
                  <ServerSettingsPage
                    server={routeServer}
                    onUpdated={upsertCachedServer}
                    onRetired={removeCachedServer}
                  />
                ) : (
                  <Navigate to="/servers" replace />
                )
              }
            />
          </Route>

          <Route path="*" element={<Navigate to={home} replace />} />
        </Routes>
      </Suspense>
    </Shell>
  );
}
