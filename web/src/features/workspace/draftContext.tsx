import { createContext, useContext, useState, type Dispatch, type ReactNode, type SetStateAction } from "react";
import type { QueryColumn, QueryErrorDetail } from "../sql/api";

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
  serverId: string;
  databaseId: string;
  databaseName: string;
  sqlText: string;
}

interface SqlTabResult {
  status: "succeeded" | "rejected" | "failed" | "cancelled";
  explained?: boolean;
  columns?: QueryColumn[];
  rows?: unknown[][];
  durationMs: number;
  truncated?: boolean;
  truncatedReason?: "row_limit" | "byte_limit";
  executedRole?: string;
  error?: QueryErrorDetail;
  rejectedSql?: string;
}

export interface SqlTab {
  id: string;
  title: string;
  serverId: string;
  serverName: string;
  databaseId: string;
  databaseName: string;
  sql: string;
  result?: SqlTabResult;
}

interface RunningSqlQuery {
  tabId: string;
  serverId: string;
  databaseId: string;
  queryId: string;
  abort: AbortController;
}

interface WorkspaceDraftContextValue {
  sqlDraft: SqlWorkbenchDraft | null;
  setSqlDraft: (draft: SqlWorkbenchDraft | null) => void;
  ticketSeed: TicketDraftSeed | null;
  setTicketSeed: (seed: TicketDraftSeed | null) => void;
  tabs: SqlTab[];
  setTabs: Dispatch<SetStateAction<SqlTab[]>>;
  activeTabId: string;
  setActiveTabId: (id: string) => void;
  runningQueryInfo: RunningSqlQuery | null;
  setRunningQueryInfo: Dispatch<SetStateAction<RunningSqlQuery | null>>;
}

const WorkspaceDraftContext = createContext<WorkspaceDraftContextValue | null>(null);

export function WorkspaceDraftProvider({ children }: { children: ReactNode }) {
  const [sqlDraft, setSqlDraft] = useState<SqlWorkbenchDraft | null>(null);
  const [ticketSeed, setTicketSeed] = useState<TicketDraftSeed | null>(null);
  const [tabs, setTabs] = useState<SqlTab[]>([]);
  const [activeTabId, setActiveTabId] = useState("tab_1");
  const [runningQueryInfo, setRunningQueryInfo] = useState<RunningSqlQuery | null>(null);

  return (
    <WorkspaceDraftContext.Provider value={{
      sqlDraft, setSqlDraft, ticketSeed, setTicketSeed,
      tabs, setTabs, activeTabId, setActiveTabId, runningQueryInfo, setRunningQueryInfo,
    }}>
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
