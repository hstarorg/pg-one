# PGOne Engineering & Testing Guidelines

## Testing Strategy (Strict)

1. **Dedicated `tests/` Directory**:
   - All integration and end-to-end tests MUST live in the top-level `tests/` directory (`tests/integration/` and `tests/e2e/`).
   - Do NOT scatter `*_test.go` or `*.spec.ts` files across `cmd/`, `internal/`, or `web/src/` for regular HTTP routes, business workflows, or UI components.

2. **Minimal Unit Tests (Special Utilities Only)**:
   - Avoid writing fine-grained backend unit tests or mock-heavy layer tests for standard CRUD, controllers (`httpapi`), or data stores (`data`).
   - Unit tests are reserved strictly for non-trivial, pure utility/algorithmic logic (e.g., SQL identifier escaping/AST classification edge cases, cryptographic envelope helpers, or DST schedule math).

3. **Backend Integration Tests (`tests/integration/`)**:
   - Exercise real HTTP endpoints (`httpapi` -> `biz` -> `data`) against real SQLite (and real PostgreSQL / pgBackRest targets as modules land), verifying status codes, cookies, Origin/CSRF checks, transactions, and persistence end-to-end.
   - Run via:
     ```sh
     go test ./tests/integration/...
     ```

4. **Full-Stack E2E Tests (`tests/e2e/`)**:
   - Combine the compiled React frontend (`web/dist` embedded via `-tags embedweb`) with a real `pg-one` Go server process and isolated SQLite data directory per test using Playwright.
   - Every user-facing workflow (setup, login, password rotation, server management, catalog browsing, SQL workbench, tickets, backups) must be verified through `tests/e2e/`.
   - Run via:
     ```sh
     pnpm --dir tests/e2e test
     ```
