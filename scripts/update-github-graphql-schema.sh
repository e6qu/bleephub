#!/usr/bin/env bash
# Refresh GitHub's official public GraphQL schema behind an explicit digest pin.
set -euo pipefail

PIN_SHA256="c0ea8ff1984019b145376bba47619f1cea236a9f669ca993107a7310a5e796cc"
# Cached docs edges can still serve the previous reviewed schema during rollout.
# The current schema documents public-preview planning statuses and adds the
# output-only UNKNOWN repository rule type.
ROLLOUT_SHA256="a70103efc655a6b81afa69cdbce8b27d90d8202270b19ea54130e95c650047b7"
SOURCE_URL="https://docs.github.com/public/fpt/schema.docs.graphql"

usage() {
  echo "usage: $0 [--sha256 <hex>] [--print-pin] [--print-accepted-sha256]" >&2
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --sha256)
      PIN_SHA256="${2:?--sha256 needs a value}"
      shift 2
      ;;
    --print-pin)
      echo "sha256=$PIN_SHA256 source=$SOURCE_URL"
      exit 0
      ;;
    --print-accepted-sha256)
      echo "$PIN_SHA256 $ROLLOUT_SHA256"
      exit 0
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "error: unknown argument $1" >&2
      usage
      exit 2
      ;;
  esac
done

if [[ ! "$PIN_SHA256" =~ ^[0-9a-f]{64}$ ]]; then
  echo "error: sha256 pin must be 64 lowercase hex characters" >&2
  exit 2
fi
read -r -a rollout_sha256 <<< "$ROLLOUT_SHA256"
for digest in "${rollout_sha256[@]}"; do
  if [[ ! "$digest" =~ ^[0-9a-f]{64}$ ]]; then
    echo "error: rollout sha256 must be 64 lowercase hex characters" >&2
    exit 2
  fi
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DEST="$ROOT/third_party/github-graphql-schema.graphql.gz"
VERSION="$ROOT/third_party/github-graphql-schema.VERSION"
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT

# Use a distinct cache key so an edge that still serves the previous schema
# under the unqualified URL can return the reviewed bytes for this pin.
curl --fail --location --silent --show-error --connect-timeout 10 --max-time 45 \
  "$SOURCE_URL?pin=$PIN_SHA256" --output "$tmp"
got="$(shasum -a 256 "$tmp" | awk '{print $1}')"
if [[ "$got" != "$PIN_SHA256" ]]; then
  echo "error: current GitHub GraphQL schema hashes to $got, expected $PIN_SHA256" >&2
  echo "review the schema diff, then rerun with --sha256 $got and update PIN_SHA256" >&2
  exit 1
fi

if ! grep -q '^type Query' "$tmp" || ! grep -q '^type Mutation' "$tmp"; then
  echo "error: downloaded document is not the GitHub GraphQL SDL" >&2
  exit 1
fi

gzip -n -9 -c "$tmp" > "$DEST"
gzip_sha="$(shasum -a 256 "$DEST" | awk '{print $1}')"
lines="$(wc -l < "$tmp" | tr -d ' ')"
{
  echo "vendored: GitHub GraphQL public schema"
  echo "source: $SOURCE_URL"
  echo "content sha256: $PIN_SHA256"
  echo "gzip sha256: $gzip_sha"
  echo "lines: $lines"
  echo "refreshed: $(date -u +%F)"
  echo "refresh: scripts/update-github-graphql-schema.sh"
} > "$VERSION"
echo "vendored GitHub GraphQL schema: $lines lines, sha256 $PIN_SHA256"
