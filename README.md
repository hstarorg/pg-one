# PGOne

Self-hosted PostgreSQL management for individual developers.

## Development

Requires Go 1.27.4, Node.js 26, and pnpm 12.28.0.

Run the backend and frontend in separate terminals:

```sh
go run ./cmd/pg-one
```

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web dev
```

Open `http://localhost:5001`. On first use, create an administrator.

## Testing

Tests live in `tests/integration/` and `tests/e2e/`.

```sh
# Backend integration with SQLite and PostgreSQL
go test ./tests/integration/...

# Full-stack browser E2E tests (builds embedded binary + runs Playwright)
pnpm --dir tests/e2e install
pnpm --dir tests/e2e test
```

## Production Build

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build -tags embedweb -o pg-one ./cmd/pg-one
./pg-one
```

Open `http://127.0.0.1:5000`.

[Docker deployment, pgBackRest setup, and recovery](docs/spec.md#12-部署-agent-与验证恢复)
