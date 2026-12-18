FROM --platform=$BUILDPLATFORM ghcr.io/pnpm/pnpm:12.28.0 AS pnpm

FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS frontend
COPY --from=pnpm /opt/pnpm/ /opt/pnpm/
ENV PATH="/opt/pnpm:${PATH}"
WORKDIR /app/web
COPY web/package.json web/pnpm-lock.yaml ./
RUN --mount=type=cache,id=pg-one-pnpm,target=/pnpm/store \
    pnpm install --frozen-lockfile --store-dir=/pnpm/store
COPY web/ ./
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm AS backend
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/*.go ./web/
COPY --from=frontend /app/web/dist ./web/dist
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,id=pg-one-go-build,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -tags embedweb -o /out/pg-one ./cmd/pg-one

FROM ubuntu:26.04
# ca-certificates and its dependencies are in main. Restore the default sources after installing.
RUN --mount=type=cache,id=pg-one-ubuntu-26.04-apt-lists,target=/var/lib/apt/lists,sharing=locked \
    sed -i.bak 's/^Components:.*/Components: main/' /etc/apt/sources.list.d/ubuntu.sources \
    && apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends ca-certificates \
    && mv /etc/apt/sources.list.d/ubuntu.sources.bak /etc/apt/sources.list.d/ubuntu.sources
RUN groupadd --gid 10001 pgone \
    && useradd --uid 10001 --gid pgone --no-create-home --shell /usr/sbin/nologin pgone \
    && install -d -o pgone -g pgone -m 0700 /data
COPY --from=backend /out/pg-one /usr/local/bin/pg-one
USER 10001:10001
ENV PGONE_ADDR=0.0.0.0:8080 PGONE_DATA_DIR=/data
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/pg-one"]
