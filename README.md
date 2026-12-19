# PGOne

Self-hosted PostgreSQL management for individual developers.

[Changelog](CHANGELOG.md)

## Quick Start

```sh
docker run -d --name pg-one --restart unless-stopped \
  -p 127.0.0.1:5000:8080 -v pg-one-data:/data \
  ghcr.io/hstarorg/pg-one:latest
```

Open `http://localhost:5000`, create an administrator, and connect a PostgreSQL server.

For deployment and backups, see the [technical specification](docs/spec.md#11-部署控制面和保存应用数据).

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
