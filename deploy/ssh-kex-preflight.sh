#!/usr/bin/env bash
# Checks that this machine's OpenSSH client and the host complete a hybrid
# post-quantum key exchange, offering nothing else, before DEPLOY_SSH_KEX is
# set to required (docs/deployment.md, Hybrid SSH key exchange).
#
#   deploy/ssh-kex-preflight.sh                       # the deploy's connection
#   deploy/ssh-kex-preflight.sh [SSH-OPTION...] DEST  # an operator's connection
#
# With no arguments it connects as the Deploy step does, from DEPLOY_SSH_KEY,
# DEPLOY_HOST and DEPLOY_HOST_KEY, with the pinned host key and deploy
# identity. Otherwise it runs the operator's own ssh, configuration included.
# Either way the connection authenticates and runs only `true`.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=deploy/ssh-policy.sh
. "$here/ssh-policy.sh"
export DEPLOY_SSH_KEX=required

umask 077
work="$(mktemp -d /tmp/flip-ssh.XXXXXXXX)"
trap 'rm -rf "$work"' EXIT

kex="$(deploy_ssh_kex_option)"
if [[ $# -eq 0 ]]; then
  : "${DEPLOY_SSH_KEY:?set DEPLOY_SSH_KEY, DEPLOY_HOST and DEPLOY_HOST_KEY, or name an ssh destination}"
  : "${DEPLOY_HOST:?}" "${DEPLOY_HOST_KEY:?}"
  printf '%s\n' "$DEPLOY_SSH_KEY" > "$work/key"
  printf '%s %s\n' "$DEPLOY_HOST" "$DEPLOY_HOST_KEY" > "$work/known_hosts"
  deploy_ssh_opts "$work"
  target=(-o ControlMaster=no -o ControlPath=none -o ConnectTimeout=30 "${ssh_opts[@]}" "deploy@$DEPLOY_HOST")
  peer="deploy@$DEPLOY_HOST"
else
  # A multiplexed session has already exchanged keys, so ssh prints no
  # negotiated algorithm when it reuses one. Do not mistake that session for
  # a fresh hybrid exchange, even when the operator's usual config enables it.
  target=(-o ControlMaster=no -o ControlPath=none "$kex" "$@")
  peer="${!#}"
fi

set +e
ssh -v "${target[@]}" true 2> "$work/log"
status=$?
set -e

negotiated="$(sed -n 's/^debug1: kex: algorithm: //p' "$work/log" | head -n 1)"
negotiated="${negotiated%$'\r'}"
hybrid=false
for algorithm in "${DEPLOY_SSH_HYBRID_KEX[@]}"; do
  if [[ "$negotiated" == "$algorithm" ]]; then
    hybrid=true
    break
  fi
done
if [[ $status -eq 0 && $hybrid == true ]]; then
  printf 'ok   %s negotiated hybrid key exchange %s\n' "$peer" "$negotiated"
  exit 0
elif [[ $status -eq 0 ]]; then
  printf 'FAIL %s completed without a negotiated hybrid key exchange; key exchange: %s\n' "$peer" "${negotiated:-unknown}"
  printf '     The preflight requires a fresh connection, not a reused ControlMaster session.\n'
  exit 1
fi

offer="$(sed -n 's/.*no matching key exchange method found\. Their offer: //p' "$work/log")"
if [[ -n "$offer" ]]; then
  printf 'FAIL %s offers no hybrid key exchange; its offer: %s\n' "$peer" "$offer"
  printf '     This client offered: %s\n' "${kex#-oKexAlgorithms=}"
  printf '     Keep DEPLOY_SSH_KEX=preferred. On the host, run sshd -T | grep kexalgorithms;\n'
  printf '     upgrade OpenSSH to 9.9 or later or remove the KexAlgorithms restriction, then rerun.\n'
elif grep -q 'Host key verification failed' "$work/log"; then
  printf 'FAIL %s did not present the pinned host key; key exchange: %s\n' "$peer" "${negotiated:-unknown}"
  printf '     Read the host key on the host itself and compare it with DEPLOY_HOST_KEY\n'
  printf '     or known_hosts before trusting this connection.\n'
elif grep -q 'Permission denied' "$work/log"; then
  printf 'FAIL %s negotiated %s but refused this identity\n' "$peer" "${negotiated:-unknown}"
else
  printf 'FAIL ssh to %s exited %s:\n' "$peer" "$status"
  grep -v '^debug' "$work/log" | tail -n 5 | sed 's/^/     /'
fi
exit 1
