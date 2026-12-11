import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter } from "react-router";
import { WorkspaceDraftProvider } from "../features/workspace/draftContext";
import { AppRouter } from "./router";

const queryClient = new QueryClient();

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <WorkspaceDraftProvider>
        <BrowserRouter>
          <AppRouter />
        </BrowserRouter>
      </WorkspaceDraftProvider>
    </QueryClientProvider>
  );
}
