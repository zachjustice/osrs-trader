#!/usr/bin/env bash
# Run from the repository root with the issue's account ID in FLIP_REPORT_USER.
set -euo pipefail
umask 077
: "${FLIP_REPORT_USER:?set the account from issue 587}"
archive=$(cd "$(dirname "$0")" && pwd)
revision=dba8c22f10ef8f7cb11cb6ff4d57449830a05dcc
mkdir "${1:?supply a new private output directory}"
out=$(cd "$1" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git clone -q --no-hardlinks --no-checkout . "$work/src"
cd "$work/src"
git checkout -q --detach "$revision"
go build -o "$work/flip" ./cmd/flip
cp "$archive/counts.go.txt" internal/calibrate/counts587.go
cp "$archive/main.go.txt" counts587.go
go build -o "$work/counts" counts587.go
cd "$work"
for db in market journal; do
    sqlite3 "file:$archive/originals/$db.db?immutable=1" ".backup $db.db"
    sqlite3 "$db.db" 'PRAGMA journal_mode=DELETE' | grep -qx delete
done
echo "$revision" > "$out/revision.txt"
./flip data-summary --json --market-db market.db --journal-db journal.db \
    --user "$FLIP_REPORT_USER" | python3 "$archive/coverage.py" > "$out/coverage.txt"
./counts journal.db "$FLIP_REPORT_USER" > "$out/counts.txt"
