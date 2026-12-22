import type { ReactNode } from "react";
import { Link, NavLink, useNavigate } from "react-router";
import { BrandLogo } from "@/shared/ui/BrandLogo";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/shared/ui/dropdown-menu";
import { serverPath, type ManagedServer } from "../features/servers/api";

interface NavItem {
  label: string;
  to: (base: string) => string;
  end?: boolean;
}

const SERVER_NAV_ITEMS: NavItem[] = [
  { label: "Overview", to: (base) => base, end: true },
  { label: "Databases", to: (base) => `${base}/databases` },
  { label: "Roles & Grants", to: (base) => `${base}/roles` },
  { label: "SQL Workbench", to: (base) => `${base}/sql` },
  { label: "Tickets", to: (base) => `${base}/tickets` },
  { label: "Backups", to: (base) => `${base}/backups` },
  { label: "Settings", to: (base) => `${base}/settings` },
];

export function Shell({
  authenticated = true,
  username,
  onSignOut,
  activeServer,
  serverCount = 0,
  showServerNav = false,
  children,
}: {
  authenticated?: boolean;
  username?: string;
  onSignOut?: () => void;
  activeServer?: ManagedServer;
  serverCount?: number;
  showServerNav?: boolean;
  children: ReactNode;
}) {
  const navigate = useNavigate();
  const base = activeServer ? serverPath(activeServer.id) : "";
  const displayName = username ?? "admin";
  const showSwitchControl = serverCount > 1;
  const serverDotClass =
    activeServer?.probe?.overall === "error"
      ? "bg-destructive"
      : activeServer?.probe?.overall === "ok"
        ? "bg-[#1b6539]"
        : "bg-[#b45309]";
  const serverStatusTitle =
    activeServer?.probe?.overall === "error"
      ? "Last connection check failed"
      : activeServer?.probe?.overall === "ok"
        ? "Connection verified"
        : "Connection not verified yet";

  return (
    <div className="shell">
      <header className="topbar-wrap">
        <div className="topbar">
          <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 py-2">
            <Link className="brand" to="/" aria-label="PGOne home">
              <BrandLogo size={31} />
            </Link>
            {authenticated && activeServer && (
              <Link
                className="flex min-h-9 min-w-0 max-w-full items-center gap-3 rounded-md border border-border bg-card px-3 text-sm hover:bg-accent"
                to="/servers"
                title={serverStatusTitle}
                aria-label={
                  showSwitchControl
                    ? `Switch server, current server ${activeServer.name}`
                    : `Current server ${activeServer.name}`
                }
              >
                <span className={`size-2 shrink-0 rounded-full ${serverDotClass}`} aria-hidden="true" />
                <span className="min-w-0 truncate font-semibold">{activeServer.name}</span>
                {showSwitchControl && (
                  <span className="shrink-0 border-l border-border pl-3 text-primary">Switch</span>
                )}
              </Link>
            )}
          </div>

          {authenticated && (
            <div className="flex items-center">
              <DropdownMenu>
                <DropdownMenuTrigger
                  aria-label={`Account menu for ${displayName}`}
                  className="inline-flex min-h-9 cursor-pointer items-center gap-2 rounded-md border border-border bg-card px-3 text-xs font-semibold text-foreground transition-colors outline-none select-none hover:bg-accent focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50"
                >
                  <span className="flex size-5 items-center justify-center rounded-full bg-primary text-[11px] font-bold text-primary-foreground">
                    {displayName[0]?.toUpperCase() ?? "A"}
                  </span>
                  <span className="font-mono">{displayName}</span>
                  <svg
                    width="13"
                    height="13"
                    viewBox="0 0 24 24"
                    fill="none"
                    stroke="currentColor"
                    strokeWidth="2"
                    strokeLinecap="round"
                    strokeLinejoin="round"
                    className="text-muted-foreground"
                    aria-hidden="true"
                  >
                    <path d="m6 9 6 6 6-6" />
                  </svg>
                </DropdownMenuTrigger>

                <DropdownMenuContent align="end" className="w-52">
                  <DropdownMenuGroup>
                    <DropdownMenuLabel className="font-normal">
                      <span className="block text-[11px] text-muted-foreground">Signed in as</span>
                      <span className="mt-0.5 block truncate font-mono font-semibold text-foreground">
                        {displayName}
                      </span>
                    </DropdownMenuLabel>
                  </DropdownMenuGroup>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem onClick={() => navigate("/servers")}>
                    PostgreSQL servers
                  </DropdownMenuItem>
                  <DropdownMenuItem onClick={() => navigate("/account")}>
                    Account settings
                  </DropdownMenuItem>
                  {onSignOut && (
                    <>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem variant="destructive" onClick={onSignOut}>
                        Sign out
                      </DropdownMenuItem>
                    </>
                  )}
                </DropdownMenuContent>
              </DropdownMenu>
            </div>
          )}
        </div>

        {authenticated && activeServer && showServerNav && (
          <nav aria-label="Server modules" className="subnav">
            <div className="subnav-list">
              {SERVER_NAV_ITEMS.map((item) => (
                <NavLink
                  key={item.label}
                  to={item.to(base)}
                  end={item.end}
                  className={({ isActive }) => `subnav-link ${isActive ? "subnav-link-active" : ""}`}
                >
                  {item.label}
                </NavLink>
              ))}
            </div>
          </nav>
        )}
      </header>
      <main className="main">{children}</main>
    </div>
  );
}
