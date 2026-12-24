#!/usr/bin/env bash
# Runs edge-proof.sh against the built Caddy image and the real Caddyfile, over TLS with Caddy's
# local certificate and a stub in place of the web app. Creates and removes only its own containers.
#   docker build -f docker/Dockerfile --target caddy -t leadkart-go-caddy:edge-test .
#   scripts/ops/edge-test.sh leadkart-go-caddy:edge-test
set -euo pipefail
image=${1:?usage: edge-test.sh <caddy image>}
root=$(cd "$(dirname "$0")/../.." && pwd)
name=leadkart-edgetest-$$
export MSYS_NO_PATHCONV=1 # Git Bash: leave the container paths alone
command -v cygpath >/dev/null && root=$(cygpath -m "$root")

cleanup() {
	docker rm -f "$name-web" "$name-caddy" >/dev/null 2>&1 || true
	docker network rm "$name" >/dev/null 2>&1 || true
}
trap cleanup EXIT

docker network create "$name" >/dev/null
# The stub answers with the client address the edge told it.
docker run -d --name "$name-web" --network "$name" --network-alias web "$image" \
	caddy respond --listen :3000 --body 'xff={http.request.header.X-Forwarded-For}' >/dev/null
run=(-e PUBLIC_HOST=localhost -e ACME_EMAIL=edge@example.com -v "$root/docker/caddy/Caddyfile:/etc/caddy/Caddyfile:ro")
docker run --rm "${run[@]}" "$image" caddy validate --config /etc/caddy/Caddyfile
docker run -d --name "$name-caddy" --network "$name" -p 127.0.0.1::443 "${run[@]}" "$image" >/dev/null
port=$(docker port "$name-caddy" 443/tcp | head -n 1)
origin=https://localhost:${port##*:}

for _ in $(seq 30); do
	curl -skf "$origin/healthz" >/dev/null && break
	sleep 1
done
body=$(curl -sk -H 'X-Forwarded-For: 203.0.113.9' "$origin/healthz")
case $body in
xff=*203.0.113.9* | xff=) echo "FAIL: the client chose its own address: $body" >&2; exit 1 ;;
xff=*) echo "client address ok" ;;
*) echo "FAIL: unexpected answer: $body" >&2; docker logs "$name-caddy" >&2; exit 1 ;;
esac

unset MSYS_NO_PATHCONV
CURL_OPTS=-k "$root/scripts/ops/edge-proof.sh" "$origin"
