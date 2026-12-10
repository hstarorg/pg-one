import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter } from "react-router";
import { MockWorkspaceProvider } from "../features/workspace/mockWorkspace";
import { AppRouter } from "./router";

const queryClient = new QueryClient();

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <MockWorkspaceProvider>
        <BrowserRouter>
          <AppRouter />
        </BrowserRouter>
      </MockWorkspaceProvider>
    </QueryClientProvider>
  );
}
