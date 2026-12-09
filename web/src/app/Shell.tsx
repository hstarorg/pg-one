import type { ReactNode } from "react";
import { Link } from "react-router";

export function Shell({ authenticated, children }: { authenticated: boolean; children: ReactNode }) {
  return (
    <div className="shell">
      <header className="topbar">
        <Link className="brand" to="/" aria-label="pg-one home">
          <span className="brand-mark" aria-hidden="true"><i /><i /><i /></span>
          pg-one
        </Link>
        {authenticated && <Link className="text-link" to="/account">Account</Link>}
      </header>
      <main className="main">{children}</main>
    </div>
  );
}
