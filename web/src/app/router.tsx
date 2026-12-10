import { lazy, Suspense } from "react";
import { Navigate, Outlet, Route, Routes, useMatch, useNavigate } from "react-router";
import { Button } from "@/shared/ui/button";
import { AccountPage } from "../features/auth/AccountPage";
import { AuthPage } from "../features/auth/AuthPage";
import { signOut } from "../features/auth/api";
import { useSession, useUpdateSession } from "../features/auth/session";
import { NewServerPage } from "../features/servers/NewServerPage";
import { ServerHomePage } from "../features/servers/ServerHomePage";
import { ServersPage } from "../features/servers/ServersPage";
import { serverPath, useMockServers, type ServerDetails } from "../features/servers/mockServers";
import { APIError, errorMessage } from "../shared/api/client";
import { Panel } from "../shared/ui/Panel";
import { Shell } from "./Shell";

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

export function AppRouter() {
  const session = useSession();
  const updateSession = useUpdateSession();
  const current = session.data;

  const serverPrefixMatch = useMatch("/servers/:serverId/*");
  const isNewServerPage = Boolean(useMatch("/servers/new"));
  const matchedServerId = isNewServerPage ? undefined : serverPrefixMatch?.params.serverId;

  const navigate = useNavigate();
  const { servers, routeServer, currentServer, addServer, updateServer, removeServer } =
    useMockServers(matchedServerId);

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

  const defaultSignedInHome = currentServer ? serverPath(currentServer.id) : "/servers";
  const home = current.authenticated ? defaultSignedInHome : current.initialized ? "/login" : "/setup";

  async function handleSignOut() {
    try {
      await signOut();
    } catch (cause) {
      if (!(cause instanceof APIError && cause.status === 401)) {
        // Still clear local session cache if session expired on backend
      }
    }
    await updateSession({ initialized: true, authenticated: false });
  }

  function createServer(details: ServerDetails) {
    const server = addServer(details);
    navigate(serverPath(server.id), { replace: true });
  }

  return (
    <Shell
      authenticated={current.authenticated}
      username={current.username}
      onSignOut={() => void handleSignOut()}
      activeServer={currentServer}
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

          <Route element={current.authenticated ? <Outlet /> : <Navigate to={home} replace />}>
            <Route index element={<Navigate to={defaultSignedInHome} replace />} />
            <Route path="/account" element={<AccountPage username={current.username ?? ""} />} />
            <Route path="/servers" element={<ServersPage servers={servers} currentServerId={currentServer?.id} />} />
            <Route path="/servers/new" element={<NewServerPage onAdd={createServer} />} />

            {/* Server-scoped module routes */}
            <Route
              path="/servers/:serverId"
              element={routeServer ? <ServerHomePage server={routeServer} /> : <Navigate to="/servers" replace />}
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
              element={routeServer ? <SqlWorkbenchPage server={routeServer} /> : <Navigate to="/servers" replace />}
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
                  <ServerSettingsPage server={routeServer} onUpdate={updateServer} onRetire={removeServer} />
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
