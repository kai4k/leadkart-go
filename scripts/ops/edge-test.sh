#!/usr/bin/env bash
# Runs edge-proof.sh against the built Caddy image and the real Caddyfile, over TLS with Caddy's
# local certificate and a stub in place of the web app. Creates and removes only its own containers,
# so it runs on GitHub Actions only (.github/workflows/_docker.yml).
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true ]] || {
	echo "edge-test.sh starts containers: it runs on GitHub Actions only" >&2
	exit 1
}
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

# A share token must reach no log: proxied, refused upstream (502, the error log) and percent-encoded.
marker=EdgeShareTokenMustNeverReachAnyLog_123456789
share() {
	for path in "/d/$marker" "/%64/$marker" "/api/v1/shared-documents/$marker"; do
		curl -sk -o /dev/null -H "Referer: $origin/d/$marker" "$origin$path"
	done
}
unset MSYS_NO_PATHCONV
share
docker stop "$name-web" >/dev/null
share
docker start "$name-web" >/dev/null
for _ in $(seq 30); do
	curl -skf -o /dev/null "$origin/healthz" && break
	sleep 1
done
logs=$(docker logs "$name-caddy" 2>&1)
# The 502s must be in the log, or the absence below proves nothing.
grep -q '"status":502' <<<"$logs" || { echo "FAIL: no error was logged" >&2; exit 1; }
if grep -q "$marker" <<<"$logs"; then
	echo "FAIL: a share token is in the logs" >&2
	grep -m 3 "$marker" <<<"$logs" >&2
	exit 1
fi
echo "share token not logged ok"

CURL_OPTS=-k "$root/scripts/ops/edge-proof.sh" "$origin"
