# The deploy's SSH policy, sourced by every workflow step that reaches the host
# and by deploy/ssh-kex-preflight.sh, so the read, the upload and the preflight
# negotiate alike (docs/deployment.md, Hybrid SSH key exchange).

# Hybrid post-quantum key exchanges, strongest first
# (https://www.openssh.org/pq.html).
DEPLOY_SSH_HYBRID_KEX=(mlkem768x25519-sha256 sntrup761x25519-sha512 sntrup761x25519-sha512@openssh.com)

# Prints the KexAlgorithms option for DEPLOY_SSH_KEX. preferred, the default,
# keeps OpenSSH's own order, which already puts the hybrids first and falls
# back to a classical exchange. required offers only the hybrids this client
# knows, so a classical-only peer fails the connection instead of downgrading.
deploy_ssh_kex_option() {
  local mode="${DEPLOY_SSH_KEX:-preferred}" supported kex offer=()
  case "$mode" in
    preferred) return 0 ;;
    required) ;;
    *)
      printf 'DEPLOY_SSH_KEX must be preferred or required, not %s\n' "$mode" >&2
      return 2
      ;;
  esac
  supported="$(ssh -Q kex)"
  for kex in "${DEPLOY_SSH_HYBRID_KEX[@]}"; do
    if grep -qxF "$kex" <<<"$supported"; then
      offer+=("$kex")
    fi
  done
  if [[ ${#offer[@]} -eq 0 ]]; then
    printf 'DEPLOY_SSH_KEX=required, but this OpenSSH client (%s) offers no hybrid key exchange; upgrade it to OpenSSH 9.9 or later\n' \
      "$(ssh -V 2>&1)" >&2
    return 1
  fi
  local IFS=,
  printf -- '-oKexAlgorithms=%s\n' "${offer[*]}"
}

# Sets ssh_opts to the options every deploy connection shares: the pinned host
# key, never one learned on first connection, the dedicated identity, and the
# key exchange policy. -F none keeps the runner's own ssh configuration out.
# $1 is the private directory holding key and known_hosts.
deploy_ssh_opts() {
  local kex
  kex="$(deploy_ssh_kex_option)" || return
  ssh_opts=(-F none -i "$1/key" -o IdentitiesOnly=yes -o BatchMode=yes
    -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$1/known_hosts"
    -o GlobalKnownHostsFile=/dev/null ${kex:+"$kex"})
}
