#!/usr/bin/env bash
set -euo pipefail

jar="${1:?pass the path to tla2tools.jar}"
if [[ "$jar" != /* ]]; then
  jar="$PWD/$jar"
fi
model_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$model_dir"
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT

run_model() {
  local model="$1" config="$2" invariant="${3:-}" status=0
  local output="$scratch/$config.log"
  java -Xmx192m -XX:ActiveProcessorCount=1 -cp "$jar" tlc2.TLC -workers 1 \
    -metadir "$scratch/$config" -config "$config.cfg" "$model.tla" >"$output" 2>&1 || status=$?
  cat "$output"
  if [[ -z "$invariant" ]]; then
    [[ "$status" -eq 0 ]]
    grep -Fq 'Model checking completed. No error has been found.' "$output"
  else
    [[ "$status" -eq 12 ]]
    grep -Fq "Invariant $invariant is violated." "$output"
  fi
}

run_model PackLifecycle PackLifecycleLegacy LivePacksExist
run_model ReferenceSnapshot ReferenceSnapshotLegacy CurrentSnapshotExists
run_model ReferenceSnapshot ReferenceSnapshotBeforeFence CurrentSnapshotExists
run_model StorageRecovery StorageRecoveryEagerDelete ManifestArtifactsExist
run_model StorageRecovery StorageRecoveryForgetRetirement PartialDeletionHasRecoveryRecord
run_model RenamePublication RenamePublicationAtomicRollback EveryCopyKeepsSourceFrozen
run_model RenamePublication RenamePublicationEarlyCutover RouteHasCompleteCopy
run_model RenamePublication RenamePublicationExhaustedThaw FenceLeavesRollbackHeadroom
run_model RenameAcknowledgement RenameAcknowledgementExistenceOnly AcceptedOwnPublication
run_model RenameAcknowledgement RenameAcknowledgementUnconfirmed RecoverDurableResult
run_model RenameJournal RenameJournalUncheckedDestination PreExistingObjectsSurvive
run_model RenameJournal RenameJournalEarlyCopy UnpublishedCopyHasIntent
run_model RenameJournal RenameJournalEarlyPurge DurableRouteHasObjects
run_model OwnerDeletion OwnerDeletionEarlyCleanup LivePackagesRetainBytes
run_model OwnerDeletion OwnerDeletionLoginOnly ReplacementOwnerSurvives
run_model GroupedCommit GroupedCommitEarlyRefusal RefusalHasCommittedCause
run_model CoveringPack CoveringPackCountsOnly ReusePreservesObjects
run_model CopyGeneration CopyGenerationCached CopyReportsCurrentCoverage
run_model FilterIntegrity FilterIntegrityUnchecked ProbePreservesMembership
run_model PackIngest PackIngestPadding OnlyCompleteInputPublishes
run_model PackIngest PackIngestWriteError OnlyCompleteInputPublishes
run_model PushCache PushCachePromoteRefused OnlyLiveObjectsReachReaders
run_model PushCache PushCacheKeepClosedView OnlyLiveObjectsReachReaders
run_model OptionalRepositoryMove OptionalRepositoryMoveLegacy AcknowledgedWriteMoved
run_model PackLifecycle PackLifecycle
run_model ReferenceSnapshot ReferenceSnapshot
run_model RenamePublication RenamePublication
run_model RenameAcknowledgement RenameAcknowledgement
run_model RenameJournal RenameJournal
run_model OwnerDeletion OwnerDeletion
run_model GroupedCommit GroupedCommit
run_model CoveringPack CoveringPack
run_model CopyGeneration CopyGeneration
run_model FilterIntegrity FilterIntegrity
run_model PackIngest PackIngest
run_model PushCache PushCache
run_model StorageRecovery StorageRecovery
run_model OptionalRepositoryMove OptionalRepositoryMove
