import { Navigate, Outlet, Route, Routes } from "react-router";
import { Button } from "@/shared/ui/button";
import { AccountPage } from "../features/auth/AccountPage";
import { AuthPage } from "../features/auth/AuthPage";
import { useSession } from "../features/auth/session";
import { ServersPage } from "../features/servers/ServersPage";
import { errorMessage } from "../shared/api/client";
import { Panel } from "../shared/ui/Panel";
import { Shell } from "./Shell";

export function AppRouter() {
  const session = useSession();
  const current = session.data;

  if (!current) {
    return (
      <Shell authenticated={false}>
        <Panel title={session.isError ? "Could not connect" : "Loading pg-one"}>
          {session.isError ? (
            <>
              <p className="error" role="alert">{errorMessage(session.error)}</p>
              <Button type="button" className="min-h-11" disabled={session.isFetching} onClick={() => void session.refetch()}>
                {session.isFetching ? "Connecting…" : "Try again"}
              </Button>
            </>
          ) : (
            <p role="status">Checking the application session.</p>
          )}
        </Panel>
      </Shell>
    );
  }

  const home = current.authenticated ? "/" : current.initialized ? "/login" : "/setup";

  return (
    <Shell authenticated={current.authenticated}>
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
          <Route index element={<ServersPage />} />
          <Route path="/account" element={<AccountPage username={current.username ?? ""} />} />
        </Route>
        <Route path="*" element={<Navigate to={home} replace />} />
      </Routes>
    </Shell>
  );
}
