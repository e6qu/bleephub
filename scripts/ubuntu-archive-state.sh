#!/usr/bin/env bash
# Prints a digest of the named image's Ubuntu archive metadata for its
# UBUNTU_ARCHIVE_STATE build argument. An index change invalidates the package
# layers so security updates reach the next build.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
dockerfile="${1:-Dockerfile.runner}"
version="$(sed -nE 's|^FROM (public\.ecr\.aws/docker/library\|mirror\.gcr\.io/library)/ubuntu:([0-9.]+)@.*|\2|p' "$ROOT/$dockerfile" | sort -u)"
if [[ ! "$version" =~ ^[0-9]+\.[0-9]+$ ]]; then
  echo "error: $dockerfile names no single Ubuntu release (found '$version')" >&2
  exit 1
fi
codename="$(curl --fail --silent --show-error --retry 3 --max-time 30 https://changelogs.ubuntu.com/meta-release |
  awk -v v="$version" '/^Dist:/{d=$2} $1=="Version:" && ($2==v || index($2, v ".")==1) && !found {print d; found=1}')"
if [[ -z "$codename" ]]; then
  echo "error: Ubuntu's meta-release list has no release $version" >&2
  exit 1
fi
for suite in "$codename" "$codename-updates" "$codename-security"; do
  # Capture each complete response so a broken transfer cannot contribute bytes
  # to the digest before the secondary mirror succeeds.
  index="$(curl --fail --silent --show-error --retry 2 --max-time 20 "https://archive.ubuntu.com/ubuntu/dists/$suite/InRelease")" ||
    index="$(curl --fail --silent --show-error --retry 2 --max-time 20 "https://security.ubuntu.com/ubuntu/dists/$suite/InRelease")" ||
    exit 1
  printf '%s\n' "$index"
done | sha256sum | cut -d' ' -f1
