#!/usr/bin/env bash
# Validates deploy/Caddyfile with the pinned Caddy release: the release is
# downloaded once, checked against the SHA-512 pinned below, and cached.
#
#   deploy/validate-caddy.sh          check formatting, then `caddy validate`
#   deploy/validate-caddy.sh --bin    print the verified binary's path only
#
# Bump CADDY_VERSION and every checksum together, from the release's
# caddy_<version>_checksums.txt, and install the same release on the host.
set -euo pipefail

CADDY_VERSION=2.11.9

case "$(uname -s)/$(uname -m)" in
Darwin/arm64)
	asset=mac_arm64
	sha512=166a8fdd183dc597ebe3a12d71e2e8eb313ab673ae8d3e286cb92bb0078d04233c23347543f7d7e8285b44136416e6718b0d106afe973de8ede4d81b6809c6bb
	;;
Linux/x86_64)
	asset=linux_amd64
	sha512=0e85544340290a16ce4bfb76fe7d65e9de1bf3a6e67f5ccfff30b30d27ea4c73e078077b7bf3e58ae60b6b12e44327705287059c775bca5782e8ee85ea7edd75
	;;
Linux/aarch64 | Linux/arm64)
	asset=linux_arm64
	sha512=9e5e76d7888542924de2c25353ae87c5f77e2a22c5b1198633cae13688922282e05383d142599205c88d8d80eee5e967d291214d7abce4835329a191b20dd6e0
	;;
*)
	echo "validate-caddy: no pinned Caddy $CADDY_VERSION checksum for $(uname -s)/$(uname -m)" >&2
	exit 1
	;;
esac

here="$(cd "$(dirname "$0")" && pwd)"
cache="${XDG_CACHE_HOME:-$HOME/.cache}/flip-caddy/$CADDY_VERSION-$asset"
caddy="$cache/caddy"

if [[ ! -x "$caddy" ]]; then
	mkdir -p "$cache"
	tarball="$cache/caddy.tar.gz"
	curl --fail --silent --show-error --location --retry 3 --output "$tarball" \
		"https://github.com/caddyserver/caddy/releases/download/v$CADDY_VERSION/caddy_${CADDY_VERSION}_$asset.tar.gz"
	if command -v sha512sum >/dev/null; then
		actual="$(sha512sum "$tarball" | cut -d' ' -f1)"
	else
		actual="$(shasum -a 512 "$tarball" | cut -d' ' -f1)"
	fi
	if [[ "$actual" != "$sha512" ]]; then
		rm -f "$tarball"
		echo "validate-caddy: caddy_${CADDY_VERSION}_$asset.tar.gz does not match its pinned SHA-512" >&2
		exit 1
	fi
	tar -xzf "$tarball" -C "$cache" caddy
	rm -f "$tarball"
fi

if [[ "${1:-}" == "--bin" ]]; then
	echo "$caddy"
	exit 0
fi

# validate provisions every module, so the access log and the upstream CA
# must exist; point them at a scratch directory instead of /var/log and /etc.
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
"$caddy" fmt "$here/Caddyfile" > "$scratch/Caddyfile.formatted"
if ! diff -u "$here/Caddyfile" "$scratch/Caddyfile.formatted"; then
	echo "validate-caddy: format deploy/Caddyfile with caddy fmt --overwrite" >&2
	exit 1
fi
# LibreSSL (macOS's openssl) writes explicit curve parameters unless told
# otherwise, and Go's x509 rejects them.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 \
	-pkeyopt ec_param_enc:named_curve -nodes -days 1 \
	-subj "/CN=flip validate-caddy" -keyout "$scratch/ca.key" -out "$scratch/ca.pem" 2>/dev/null
FLIP_HOST=flip.example.com ACME_EMAIL=ops@example.com \
	FLIP_UPSTREAM_CA="$scratch/ca.pem" FLIP_ACCESS_LOG="$scratch/access.log" \
	HOME="$scratch" XDG_DATA_HOME="$scratch" XDG_CONFIG_HOME="$scratch" \
	"$caddy" validate --config "$here/Caddyfile" --adapter caddyfile
