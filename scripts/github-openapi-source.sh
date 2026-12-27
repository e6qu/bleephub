#!/usr/bin/env bash
# Fetch the exact revision through either of GitHub's official endpoints.
fetch_github_openapi() {
  local commit="$1" path="$2" destination="$3"
  local -a options=(--fail --silent --show-error --location --connect-timeout 8 --max-time 30 --retry 1)
  if curl "${options[@]}" --output "$destination" \
    "https://raw.githubusercontent.com/github/rest-api-description/$commit/$path"; then
    return 0
  fi
  echo "Raw OpenAPI download unavailable for $path. Trying GitHub's Contents API." >&2
  options+=(--header 'Accept: application/vnd.github.raw+json')
  if [[ -n "${GH_TOKEN:-}" ]]; then
    options+=(--header "Authorization: Bearer $GH_TOKEN")
  fi
  curl "${options[@]}" --output "$destination" \
    "https://api.github.com/repos/github/rest-api-description/contents/$path?ref=$commit"
}
