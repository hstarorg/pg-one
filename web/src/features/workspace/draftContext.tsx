import { createContext, useContext, useState, type ReactNode } from "react";

export interface TicketDraftSeed {
  databaseId: string;
  defaultSchema?: string;
  executionRole?: string;
  kind?: "DDL" | "DML";
  title?: string;
  reason?: string;
  sqlText: string;
  rollbackSql?: string;
  parentTicketNumber?: number;
}

export interface SqlWorkbenchDraft {
  databaseId: string;
  title?: string;
  sqlText: string;
}

interface WorkspaceDraftContextValue {
  sqlDraft: SqlWorkbenchDraft | null;
  setSqlDraft: (draft: SqlWorkbenchDraft | null) => void;
  ticketSeed: TicketDraftSeed | null;
  setTicketSeed: (seed: TicketDraftSeed | null) => void;
}

const WorkspaceDraftContext = createContext<WorkspaceDraftContextValue | null>(null);

export function WorkspaceDraftProvider({ children }: { children: ReactNode }) {
  const [sqlDraft, setSqlDraft] = useState<SqlWorkbenchDraft | null>(null);
  const [ticketSeed, setTicketSeed] = useState<TicketDraftSeed | null>(null);

  return (
    <WorkspaceDraftContext.Provider value={{ sqlDraft, setSqlDraft, ticketSeed, setTicketSeed }}>
      {children}
    </WorkspaceDraftContext.Provider>
  );
}

export function useWorkspaceDrafts() {
  const context = useContext(WorkspaceDraftContext);
  if (!context) {
    throw new Error("useWorkspaceDrafts must be used inside WorkspaceDraftProvider");
  }
  return context;
}
