import { Navigate, Route, Routes, useMatch, useNavigate } from "react-router";
import { NewServerPage } from "../features/servers/NewServerPage";
import { ServerHomePage } from "../features/servers/ServerHomePage";
import { ServersPage } from "../features/servers/ServersPage";
import { serverPath, useMockServers, type ServerDetails } from "../features/servers/mockServers";
import { Shell } from "./Shell";

export function AppRouter() {
  const serverRoute = useMatch("/servers/:serverId");
  const navigate = useNavigate();
  const { servers, routeServer, currentServer, addServer } = useMockServers(serverRoute?.params.serverId);
  const home = currentServer ? serverPath(currentServer.id) : "/servers";

  function createServer(details: ServerDetails) {
    const server = addServer(details);
    navigate(serverPath(server.id), { replace: true });
  }

  return (
    <Shell serverName={currentServer?.name}>
      <Routes>
        <Route index element={<Navigate to={home} replace />} />
        <Route path="/servers" element={<ServersPage servers={servers} currentServerId={currentServer?.id} />} />
        <Route path="/servers/new" element={<NewServerPage onAdd={createServer} />} />
        <Route
          path="/servers/:serverId"
          element={routeServer ? <ServerHomePage server={routeServer} /> : <Navigate to="/servers" replace />}
        />
        <Route path="*" element={<Navigate to={home} replace />} />
      </Routes>
    </Shell>
  );
}
