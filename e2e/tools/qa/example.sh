#!/usr/bin/env bash
# Worked example for `qa -json`: boot, register over HTTPS, read the
# verification link from a mail event, verify, sign in, approve the Plugin's
# request, exchange the code. Run it from anywhere; it needs bash, curl, jq,
# and a built bin/flip + web/dist (e2e/setup.sh).
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
QA=
trap '[ -z "$QA" ] || { kill -TERM $QA 2>/dev/null; wait $QA 2>/dev/null; }; rm -rf "$work"' EXIT
QA_BIN=${QA_BIN:-$work/qa}
[ -x "$QA_BIN" ] || (cd "$here" && go build -o "$QA_BIN" .)
export FLIP_BIN=${FLIP_BIN:-$here/../../../bin/flip}

# Boot on a free port. stderr is kept: it is where a failed start says why.
"$QA_BIN" -json -addr 127.0.0.1:0 >"$work/events" 2>"$work/stderr" &
QA=$!

# The first line is `ready`. If the launcher dies first it never prints one,
# so wait on the process too, or a failed start would hang this loop forever.
until [ -s "$work/events" ] || ! kill -0 $QA 2>/dev/null; do sleep 0.2; done
if [ ! -s "$work/events" ]; then
  echo "the QA launcher never came up:" >&2; cat "$work/stderr" >&2; exit 1
fi
READY=$(head -1 "$work/events")                # {"event":"ready",...}
BASE=$(jq -r .base_url <<<"$READY"); CERT=$(jq -r .cert_file <<<"$READY")

# -f: a refused request fails the script here, not as a hang waiting for mail.
curl_() { curl -fsS --cacert "$CERT" -b "$work/jar" -c "$work/jar" -H "Referer: $BASE/" "$@"; }
csrf()  { curl_ "$BASE/api/auth/csrf" | jq -r .csrf_token; }
post()  { local path=$1 body=$2; shift 2
          curl_ -X POST -H "X-CSRF-Token: $(csrf)" -H 'Content-Type: application/json' \
                -d "$body" "$@" "$BASE$path"; }

post /api/auth/register \
  '{"email":"agent@example.com","password":"correct horse battery staple","display_name":"Agent"}' >/dev/null

# The verification link is a structured field of the mail event.
until LINK=$(jq -r 'select(.event=="mail") | .links[0] // empty' "$work/events" | head -1) && [ -n "$LINK" ]; do
  kill -0 $QA 2>/dev/null || { echo "the QA launcher exited:" >&2; cat "$work/stderr" >&2; exit 1; }
  sleep 0.2
done
post /api/auth/email/verify "$(jq -nc --arg t "${LINK#*#}" '{token:$t,new_password:"a verified QA password"}')" >/dev/null
post /api/auth/login '{"email":"agent@example.com","password":"a verified QA password"}' >/dev/null

# Approve the Plugin's pending request; the code lands in the redirect.
AUTH=$(jq -r .plugin.authorization_url <<<"$READY")
RID=$(curl_ -H 'Accept: application/json' "$AUTH" | jq -r .request_id)
CALLBACK=$(post /api/auth/authorize/approve "$(jq -nc --arg r "$RID" '{request_id:$r}')" \
           -o /dev/null -w '%{redirect_url}')
CODE=$(sed -n 's/.*[?&]code=\([^&]*\).*/\1/p' <<<"$CALLBACK")
STATE=$(sed -n 's/.*[?&]state=\([^&]*\).*/\1/p' <<<"$CALLBACK")
[ "$STATE" = "$(jq -r .plugin.state <<<"$READY")" ] || { echo "callback state mismatch" >&2; exit 1; }

TOKEN=$(curl -fsS --cacert "$CERT" -d grant_type=authorization_code \
  -d client_id="$(jq -r .plugin.client_id <<<"$READY")" \
  --data-urlencode code="$CODE" \
  --data-urlencode redirect_uri="$(jq -r .plugin.redirect_uri <<<"$READY")" \
  --data-urlencode code_verifier="$(jq -r .plugin.code_verifier <<<"$READY")" \
  "$BASE/api/auth/token" | jq -r .access_token)

# The credential authenticates a Plugin request.
curl -fsS --cacert "$CERT" -H "Authorization: Bearer $TOKEN" "$BASE/api/me"; echo
