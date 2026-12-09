import type { ReactNode } from "react";
import { Link } from "react-router";
import { BrandLogo } from "@/shared/ui/BrandLogo";

export function Shell({ authenticated, children }: { authenticated: boolean; children: ReactNode }) {
  return (
    <div className="shell">
      <header className="topbar">
        <Link className="brand" to="/" aria-label="PGOne home">
          <BrandLogo size={31} />
        </Link>
        {authenticated && <Link className="text-link" to="/account">Account</Link>}
      </header>
      <main className="main">{children}</main>
    </div>
  );
}
