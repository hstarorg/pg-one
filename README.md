# pg-one

Self-hosted PostgreSQL management for individual developers.

## Development

Requires Go 1.27.4, Node.js 24, and pnpm 12.28.0.

Run the backend and frontend in separate terminals.

```sh
go run ./cmd/pg-one
```

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web dev
```

Open `http://localhost:5001`. On first use, create an administrator.

## Build

```sh
pnpm --dir web install --frozen-lockfile
pnpm --dir web build
go build -tags embedweb -o pg-one ./cmd/pg-one
./pg-one
```

Open `http://127.0.0.1:5000`.
