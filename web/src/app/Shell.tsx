import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Link, NavLink, useNavigate } from "react-router";
import { changeLanguage, currentLanguage, locales } from "@/i18n";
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
  labelKey:
    | "nav.modules.overview"
    | "nav.modules.databases"
    | "nav.modules.roles"
    | "nav.modules.sql"
    | "nav.modules.tickets"
    | "nav.modules.backups"
    | "nav.modules.settings";
  to: (base: string) => string;
  end?: boolean;
}

const SERVER_NAV_ITEMS: NavItem[] = [
  { labelKey: "nav.modules.overview", to: (base) => base, end: true },
  { labelKey: "nav.modules.databases", to: (base) => `${base}/databases` },
  { labelKey: "nav.modules.roles", to: (base) => `${base}/roles` },
  { labelKey: "nav.modules.sql", to: (base) => `${base}/sql` },
  { labelKey: "nav.modules.tickets", to: (base) => `${base}/tickets` },
  { labelKey: "nav.modules.backups", to: (base) => `${base}/backups` },
  { labelKey: "nav.modules.settings", to: (base) => `${base}/settings` },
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
  const { t } = useTranslation();
  const navigate = useNavigate();
  const activeLanguage = currentLanguage();
  const activeLocale = locales.find((item) => item.code === activeLanguage) ?? locales[0];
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
      ? t("nav.serverStatusError")
      : activeServer?.probe?.overall === "ok"
        ? t("nav.serverStatusOk")
        : t("nav.serverStatusUnknown");

  return (
    <div className="shell">
      <header className="topbar-wrap">
        <div className="topbar">
          <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 py-2">
            <Link className="brand" to="/" aria-label={t("nav.brandHome")}>
              <BrandLogo size={31} />
            </Link>
            {authenticated && activeServer && (
              <Link
                className="flex min-h-9 min-w-0 max-w-full items-center gap-3 rounded-md border border-border bg-card px-3 text-sm hover:bg-accent"
                to="/servers"
                title={serverStatusTitle}
                aria-label={
                  showSwitchControl
                    ? t("nav.switchServerAria", { name: activeServer.name })
                    : t("nav.currentServerAria", { name: activeServer.name })
                }
              >
                <span className={`size-2 shrink-0 rounded-full ${serverDotClass}`} aria-hidden="true" />
                <span className="min-w-0 truncate font-semibold">{activeServer.name}</span>
                {showSwitchControl && (
                  <span className="shrink-0 border-l border-border pl-3 text-primary">{t("nav.switch")}</span>
                )}
              </Link>
            )}
          </div>

          <div className="flex items-center gap-2">
            <DropdownMenu>
              <DropdownMenuTrigger
                aria-label={t("common.language")}
                className="inline-flex min-h-9 cursor-pointer items-center gap-1.5 rounded-md border border-border bg-card px-2.5 text-xs font-medium text-foreground transition-colors outline-none select-none hover:bg-accent focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50"
              >
                <svg
                  width="14"
                  height="14"
                  viewBox="0 0 24 24"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="1.9"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                  className="text-muted-foreground"
                  aria-hidden="true"
                >
                  <circle cx="12" cy="12" r="10" />
                  <path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20" />
                  <path d="M2 12h20" />
                </svg>
                <span>{activeLocale.label}</span>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="min-w-36">
                {locales.map((locale) => {
                  const selected = locale.code === activeLanguage;
                  return (
                    <DropdownMenuItem
                      key={locale.code}
                      onClick={() => void changeLanguage(locale.code)}
                      className="justify-between"
                    >
                      <span>{locale.label}</span>
                      {selected && (
                        <span className="font-mono text-[11px] font-semibold text-primary" aria-hidden="true">
                          ✓
                        </span>
                      )}
                    </DropdownMenuItem>
                  );
                })}
              </DropdownMenuContent>
            </DropdownMenu>

            {authenticated && (
              <DropdownMenu>
                <DropdownMenuTrigger
                  aria-label={t("nav.accountMenuAria", { username: displayName })}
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
                      <span className="block text-[11px] text-muted-foreground">{t("nav.signedInAs")}</span>
                      <span className="mt-0.5 block truncate font-mono font-semibold text-foreground">
                        {displayName}
                      </span>
                    </DropdownMenuLabel>
                  </DropdownMenuGroup>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem onClick={() => navigate("/servers")}>
                    {t("nav.servers")}
                  </DropdownMenuItem>
                  <DropdownMenuItem onClick={() => navigate("/account")}>
                    {t("nav.accountSettings")}
                  </DropdownMenuItem>
                  {onSignOut && (
                    <>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem variant="destructive" onClick={onSignOut}>
                        {t("nav.signOut")}
                      </DropdownMenuItem>
                    </>
                  )}
                </DropdownMenuContent>
              </DropdownMenu>
            )}
          </div>
        </div>

        {authenticated && activeServer && showServerNav && (
          <nav aria-label={t("nav.serverModules")} className="subnav">
            <div className="subnav-list">
              {SERVER_NAV_ITEMS.map((item) => (
                <NavLink
                  key={item.labelKey}
                  to={item.to(base)}
                  end={item.end}
                  className={({ isActive }) => `subnav-link ${isActive ? "subnav-link-active" : ""}`}
                >
                  {t(item.labelKey)}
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
