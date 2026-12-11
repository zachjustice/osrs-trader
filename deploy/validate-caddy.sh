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

CADDY_VERSION=2.11.7

case "$(uname -s)/$(uname -m)" in
Darwin/arm64)
	asset=mac_arm64
	sha512=68f592df8f0ec058fbdb9b137b64e9a0aa792d28c06e1e3b9ec12d0e7fb371683a54e73ef6d8e6d0dd70dc6b941a5b5d5b73faedd3f89de119ad2eb78bdc668e
	;;
Linux/x86_64)
	asset=linux_amd64
	sha512=a7a433a1b133efc3c8d10eb0b99d52a24b5ef5c322dc77f5282182b1c0402139ab83f3a99f0c52409df77d20123fb0b523edad8a66d8f5e49136197bf61ef0e7
	;;
Linux/aarch64 | Linux/arm64)
	asset=linux_arm64
	sha512=3db36ba90c7a6e8dda40ee3dd71fa08844c76b5fb08f61b31e5e78d2ed38e71c51dc7baed875e50d1ca1279196e84302967237386ae87c91ae9f2aaceada682e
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
