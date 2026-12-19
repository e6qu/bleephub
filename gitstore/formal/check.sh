#!/usr/bin/env bash
set -euo pipefail

model_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
jar="${1:?pass the path to tla2tools.jar}"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

model_status=0
bash "$model_dir/check-tlc.sh" "$jar" || model_status=$?
trace="$scratch/recovery-trace.json"
BLEEPHUB_STORAGE_TRACE="$trace" GOWORK=off go -C "$model_dir/.." test \
  -run '^Test(StorageRecoveryTrace|ManifestSequenceCannotWrap|PackEpochCannotWrapDuringReclamation|OptionalRename.*|RenameDoesNotPublishAfterPartialCopy|RepositoryMovePreservesModuleTree|AnAuxiliaryNameCannotReachGitsOwnData)$' \
  -count=1 -timeout=90s .
test -s "$trace"
cd "$model_dir"
lean -DwarningAsError=true -o "$scratch/StorageSafety.olean" StorageSafety.lean
LEAN_PATH="$scratch" lean -DwarningAsError=true Audit.lean
lean -DwarningAsError=true --run StorageSafety.lean "$trace"
exit "$model_status"
