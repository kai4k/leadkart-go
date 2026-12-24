#!/usr/bin/env bash
# Proves the edge limits of docs/deploy/production-checklist.md L1 against a running origin:
#   scripts/ops/edge-proof.sh https://leadkart.example   (CURL_OPTS=-k for a local certificate)
# It sends about 700 requests from this address, which stays limited for a minute afterwards:
# run it once, a minute or more after any other sign-in traffic from here.
set -euo pipefail
origin=${1:?usage: edge-proof.sh <origin>}

# codes METHOD PATH COUNT [curl options]: one HTTP status per request, in one curl run.
codes() {
	local method=$1 path=$2 count=$3
	shift 3
	# shellcheck disable=SC2086 # CURL_OPTS is a word list
	curl -s ${CURL_OPTS:-} "$@" -X "$method" -o /dev/null -w '%{http_code}\n' "$origin$path?[1-$count]"
}
fail() { echo "FAIL: $*" >&2; exit 1; }
# passed CODES: none was refused by the edge (the app itself may answer 403 or 303).
passed() { ! grep -qE '^(429|000|502|503)$' <<<"$1"; }

[ "$(codes GET /healthz 1)" = 200 ] || fail "/healthz is not 200"
echo "healthz ok"

out=$(codes POST /signin 40 --parallel --parallel-immediate --parallel-max 40)
passed "$out" || fail "40 sign-ins at once from one address were not all let through"
echo "R1-office ok"

out=$(codes POST /signin 10)
passed "$out" || fail "refused before the 51st sign-in in 10 s"
[ "$(codes POST /signin 1)" = 429 ] || fail "the 51st sign-in in 10 s was not refused"
echo "R5 ok"

sleep 11
out=$(codes POST /signin 10)
passed "$out" || fail "refused before the 61st sign-in in a minute"
[ "$(codes POST /signin 1)" = 429 ] || fail "the 61st sign-in in a minute was not refused"
echo "R1 ok"

sleep 11
out=$(codes POST /must-change-password 20)
passed "$out" || fail "refused before the 21st password change in a minute"
[ "$(codes POST /must-change-password 1)" = 429 ] || fail "the 21st password change in a minute was not refused"
# The same change through the web's API proxy shares the count.
[ "$(codes POST /api/v1/auth/change-password 1)" = 429 ] || fail "the API password change is not counted"
echo "R3 ok"

out=$(codes GET /healthz 601)
grep -q '^429$' <<<"$out" || fail "601 requests in a minute were all let through"
passed "$(head -n 400 <<<"$out")" || fail "refused long before 600 requests in a minute"
echo "R6 ok"
