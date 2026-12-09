import type { ReactNode } from "react";
import { Link } from "react-router";
import { BrandLogo } from "@/shared/ui/BrandLogo";

export function Shell({ serverName, children }: { serverName?: string; children: ReactNode }) {
  return (
    <div className="shell">
      <header className="topbar">
        <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 py-2">
          <Link className="brand" to="/" aria-label="PGOne home">
            <BrandLogo size={31} />
          </Link>
          {serverName && (
            <Link
              className="flex min-h-11 min-w-0 max-w-full items-center gap-3 rounded-md border border-border bg-card px-3 text-sm hover:bg-accent"
              to="/servers"
              aria-label={`Switch server, current server ${serverName}`}
            >
              <span className="min-w-0 truncate font-semibold">{serverName}</span>
              <span className="shrink-0 border-l border-border pl-3 text-primary">Switch</span>
            </Link>
          )}
        </div>
      </header>
      <main className="main">{children}</main>
    </div>
  );
}
