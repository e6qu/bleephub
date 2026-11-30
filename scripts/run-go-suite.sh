#!/usr/bin/env bash
# Start fresh server test processes to keep instrumentation and test memory bounded.
set -euo pipefail

mode=${1:-}
case "$mode" in
  race)
    [[ $# -eq 1 ]] || exit 2
    shards=${RACE_SHARDS:-8}
    timeout=${RACE_TIMEOUT:-20m}
    flags=(-race)
    ;;
  coverage)
    if [[ $# -ne 2 || -z "$2" ]]; then
      echo "usage: $0 coverage OUTPUT" >&2
      exit 2
    fi
    output=$2
    shards=${COVERAGE_SHARDS:-8}
    timeout=${COVERAGE_TIMEOUT:-12m}
    flags=(-p 2 -parallel 2 -covermode=set -coverpkg=./...)
    profile_dir=$(mktemp -d)
    trap 'rm -rf "$profile_dir"' EXIT
    profiles=()
    ;;
  *)
    echo "usage: $0 race | coverage OUTPUT" >&2
    exit 2
    ;;
esac

if ! [[ "$shards" =~ ^[1-9][0-9]*$ ]]; then
  echo "$mode shard count must be a positive integer" >&2
  exit 2
fi

tags=noui
server_pkg=github.com/e6qu/bleephub/internal/server

run_tests() {
  local name=$1 shape_report=""
  shift
  local test_flags=("${flags[@]}")
  if [[ "$mode" = coverage ]]; then
    local profile="$profile_dir/$name.out"
    test_flags+=("-coverprofile=$profile")
    profiles+=("$profile")
    if [[ "$name" != other ]]; then
      shape_report="$profile_dir/$name.json"
    fi
  fi
  BLEEPHUB_SHAPE_REPORT="$shape_report" \
    go test -tags "$tags" -count=1 -timeout "$timeout" "${test_flags[@]}" "$@"
  if [[ -n "$shape_report" && ! -s "$shape_report" ]]; then
    echo "missing OpenAPI shape report for $name" >&2
    return 1
  fi
}

packages=$(go list -tags "$tags" ./...)
other=()
while IFS= read -r pkg; do
  if [[ "$pkg" != "$server_pkg" ]]; then
    other+=("$pkg")
  fi
done <<<"$packages"
echo "== $mode: ${#other[@]} packages (excluding internal/server) =="
run_tests other "${other[@]}"

if ! listed=$(go test -tags "$tags" -run '^$' -list '^(Test|Example|Fuzz)' "$server_pkg"); then
  printf '%s\n' "$listed" >&2
  exit 1
fi
names=$(awk '/^(Test|Example|Fuzz)/' <<<"$listed" | sort)
if [[ -z "$names" ]]; then
  echo "no tests found in $server_pkg" >&2
  exit 1
fi
tests=()
while IFS= read -r name; do
  tests+=("$name")
done <<<"$names"
total=${#tests[@]}
echo "== $mode: internal/server has $total top-level tests across $shards shards =="

for ((shard = 0; shard < shards && shard < total; shard++)); do
  group=()
  for ((i = shard; i < total; i += shards)); do
    group+=("${tests[i]}")
  done
  regex="^($(IFS='|'; echo "${group[*]}"))\$"
  echo "== $mode shard $((shard + 1))/$shards: ${#group[@]} tests =="
  run_tests "server-$shard" -run "$regex" "$server_pkg"
done

if [[ "$mode" = coverage ]]; then
  BLEEPHUB_SHAPE_REPORT_DIR="$profile_dir" \
    go test -v -tags "$tags" -count=1 -timeout "$timeout" -run '^$' "$server_pkg"
  # go tool cover merges repeated locations with logical OR in set mode.
  awk '
    BEGIN { print "mode: set" }
    FNR == 1 { if ($0 != "mode: set") exit 1; next }
    { print }
  ' "${profiles[@]}" > "$profile_dir/merged.out"
  mv "$profile_dir/merged.out" "$output"
fi
