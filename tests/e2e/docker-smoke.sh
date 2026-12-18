#!/usr/bin/env bash
set -euo pipefail

image=${1:?Usage: docker-smoke.sh IMAGE}
volume=$(docker volume create)
container=

cleanup() {
    local status=$?
    if [[ -n "$container" ]]; then
        if (( status != 0 )); then
            docker logs "$container" >&2 || true
        fi
        docker rm -fv "$container" >/dev/null || true
    fi
    docker volume rm "$volume" >/dev/null || true
}
trap cleanup EXIT

start_container() {
    container=$(docker run -d -p 127.0.0.1::8080 -v "$volume:/data" "$image")
    origin="http://$(docker port "$container" 8080/tcp)"
    curl -fsS --retry 15 --retry-all-errors --retry-delay 1 --max-time 3 "$origin/healthz"
}

start_container
session=$(curl -fsS "$origin/api/v1/session")
[[ "$session" == *'"initialized":false'* ]]
html=$(curl -fsS -H 'Accept: text/html' "$origin/setup")
[[ "$html" == *'type="module"'* ]]

credentials='{"username":"smoke","password":"isolated-smoke-test-password"}'
curl -fsS -H "Origin: $origin" -H 'Content-Type: application/json' \
    --data "$credentials" "$origin/api/v1/setup"

docker stop "$container" >/dev/null
docker rm "$container" >/dev/null
container=

start_container
session=$(curl -fsS "$origin/api/v1/session")
[[ "$session" == *'"initialized":true'* ]]
session=$(curl -fsS -H "Origin: $origin" -H 'Content-Type: application/json' \
    --data "$credentials" "$origin/api/v1/session")
[[ "$session" == *'"authenticated":true'* ]]
printf '\nContainer startup, setup and persistence verified.\n'
