# Git object-store verification

The manifest is the publication point. A reader follows its live pack names
and reference snapshot. New bytes are written before the conditional manifest
write. An object key identifies a single physical instance, even when multiple
instances contain the same Git pack bytes.

## Requirements and implementation mapping

| Check | Property and observation point | Go implementation and test |
| --- | --- | --- |
| [PackLifecycle](PackLifecycle.tla) | A delayed delete cannot target a live pack or remove its bytes after physical key reuse. Upload completion, epoch fencing, retirement, and deletion are separate actions. | `uploadPackAt`, `draft.addPack`, `repository.sweep` and [the fenced-upload and delayed-reclaimer tests](../compact_test.go). |
| [ReferenceSnapshot](ReferenceSnapshot.tla) | The manifest's current snapshot exists. A sweeper can advance the manifest sequence by CAS to fence an abandoned fold. If the writer wins, the resulting manifest protects the snapshot it names. The model uses a bounded sequence and fresh nonces, and lets the sweeper choose any staged key as aged. | `committer.write`, `refSnapshotSequence`, `repository.sweep` and [the tests where the fence and the fold each win the CAS](../compact_test.go). Lean proves the sequence inequality for arbitrary natural numbers. `ReferenceSnapshotBeforeFence.cfg` admits deletion after choosing to fence and before the CAS takes effect. |
| [RenamePublication](RenamePublication.tla) | The destination becomes active after a source write fence and a complete copy. An aborted copy can remain while the source accepts writes again. A new fence reserves a sequence for rollback. | `Store.PrepareRename`, `Store.copyManifest`, and the application's pending-rename protocol. [Rename regressions](../rename_recovery_test.go) · [Application rename test](../../internal/server/object_store_test.go) |
| [RenameAcknowledgement](RenameAcknowledgement.tla) | A reported success identifies the manifest this attempt published. A readable, applied PUT can be confirmed after a lost response. | `storeShared.putRenameManifest`, with [lost acknowledgements and a competing manifest](../rename_recovery_test.go). |
| [RenameJournal](RenameJournal.tla) | Recovery preserves existing destination objects, retains an intent for unpublished copies, and keeps bytes at the durable metadata route. | `moveObjectStoreRepo`, its prefix check and persistence waits, and [the failed-commit and occupied-prefix regressions](../../internal/server/store_repos_rename_lock_test.go). |
| [OwnerDeletion](OwnerDeletion.tla) | A package with durable metadata retains its bytes, and replay leaves a replacement organization outside the old cascade. | `finishOwnerDeletion`, `deleteOrgMetadata`, and [the rejected commit, reused login, and replica recovery tests](../../internal/server/store_orgs_cascade_test.go). |
| [GroupedCommit](GroupedCommit.tla) | A group refuses a request once its reason is established by the committed state. A competing write that invalidates the first mutation can leave the second valid on retry. | `committer.swap` and [the grouped refusal regression](../manifest_test.go), which races two replicas through conditional bucket writes. |
| [CoveringPack](CoveringPack.tla) | Compaction can retire redundant packs while retaining every object in a live pack. A higher object count does not establish coverage. | `hashesInPacks` compares actual indexed identities. `repository.Compact` checks the retained pack in the bucket and its exact instance in the manifest swap. [Reuse and missing-pack regression](../compact_test.go) |
| [CopyGeneration](CopyGeneration.tla) | An all-present object copy confirms coverage in its destination generation. | `repository.CopyObjectsFrom` revalidates the destination before testing coverage. [Replacement regression](../copy_test.go) |
| [FilterIntegrity](FilterIntegrity.tla) | A cold membership probe agrees with the exact index even when its filter is damaged or comes from an older writer. | `storedPack.find` calls `loadFilter` and falls back to the exact index when `decodePackFilter` rejects the bytes. [Bucket regression](../objectindex_test.go) |
| [PackIngest](PackIngest.tla) | Publication requires both the checksum at the declared object boundary and successful spool writes. | `readPackLayout` checks the entry boundary and the end of the stream. `packIngest.Close` rejects a failed write before invoking the publisher. [Ingest regressions](../ingest_test.go) |
| [PushCache](PushCache.tla) | A decoded object reaches the public cache or an ended push view only after its pack becomes live. | `pushTransaction.Commit`, `Abort`, `view`, and `finishDecoded`. [Committed and refused pushes](../manifest_test.go) · [Abort and late decode](../decodedcache_test.go) |
| [OptionalRepositoryMove](OptionalRepositoryMove.tla) | An acknowledged first wiki write reaches the destination even when creation races an initially missing source. | `Store.PrepareOptionalRename` and the competing conditional creation in `OpenOrInitRepository`. [Wiki and submodule move regressions](../rename_recovery_test.go) |
| [StorageRecovery](StorageRecovery.tla) | An accepted manifest write keeps its pack and sidecar when a response is lost and a retry is refused. A partially reclaimed pack retains the retirement record necessary to resume cleanup. | `committer.swap`, `repository.Compact`, `repository.sweep`, and [the Go recovery test](../recovery_test.go). |
| [StorageSafety](StorageSafety.lean) | The executable replay accepts a trace only when every prefix retains all artifacts required by the manifest. Publication and physical existence advance independently, so the checker represents and rejects a bad delete. | [The Go recovery test](../recovery_test.go) supplies the raw manifest from the actual successful bucket PUT. A fresh replica reads Git objects and resolves a folded reference after both injected failures. |
| [Request budgets](../copy_test.go) | A large warm reference group uses one manifest write and an optional snapshot write. A repository copy uses bucket-side copies for pack and snapshot bytes. | [Copy budget](../store_test.go) · [Bulk reference benchmark](../measure_test.go) |

`StorageRecoveryEagerDelete.cfg` reproduces the lost-response defect by enabling
the original eager cleanup after a conflict. `StorageRecoveryForgetRetirement.cfg`
removes the recovery record while a partially deleted pack still has bytes.
The two older negative controls admit reuse of a pack key or collection of a
still-publishable snapshot. The runner requires each variant to violate the
named invariant. The optional-wiki legacy variant skips fencing an absent
source. The atomic-rollback configuration checks the old, overly broad claim
that every completed copy leaves its source frozen. The real rollback sequence
violates that claim while preserving the active source route. The early-cutover
variant allows the destination's manifest PUT to precede completion of its
object copies and shows that routing alone does not establish completeness.
The exhausted-thaw variant consumes the sequence needed for rollback. The
acknowledgement controls show what happens when the writer skips verification
or accepts any existing destination instead of comparing the manifest bytes.
The journal controls skip the destination check, start copying before the
intent commits, or purge the source before the metadata cutover commits.
The owner deletion controls start byte cleanup on an enqueued transaction or
resume a cascade against whichever organization occupies the old login.
The grouped commit control allows a tentative refusal to reach its caller
before the group's conditional write resolves.
The covering-pack control uses only counts to decide coverage and loses an
object unique to the smaller pack.
The copy-generation control accepts a cached destination after another replica
replaces it.
The filter control accepts an unchecked negative after the stored filter changes.
The ingest controls allow a trailer beyond the declared objects or discard a
reported spool-write failure before publication.
The push-cache controls promote a refused entry or keep the closed transaction's
private lookup available.

## Assumptions and limits

- **Store contract.** A completed object PUT makes the whole object durable and
  visible to a subsequent read. The manifest CAS atomically compares the version
  and installs bytes. Version tokens are opaque. A failed or lost response can
  follow an applied PUT, and deleting a missing key succeeds. The model
  treats pack and sidecar writes and deletes separately in `StorageRecovery`.
  [Bucket interface](../objstore/objstore.go) · [Driver conformance](../objstore/conform.go)
- **Identity and ordering.** An allocated physical pack key or snapshot key
  identifies one instance. Git digests are treated as opaque content identities.
  Version sequences increase within an active repository generation, and pack
  epochs increase when fencing current uploads. Go refuses to wrap either
  counter. A copied repository starts a new generation with fresh object keys.
  Clearing a legacy fence at an exhausted sequence changes only the fence.
  The snapshot collector lists candidates before it reads the
  manifest. Cloud providers do not independently overwrite or delete live
  objects. The checks establish presence. The Go regression also reads the
  promised Git objects and resolves a reference across replica restart.
- **Namespace ownership and timing.** The application reserves the source and
  destination namespaces for rename and serializes namespace lifecycle
  operations. The application does not create Git submodule repositories while
  moving a repository. Callers using `Storer.Module` directly must also
  serialize creation of new submodule repositories with a move. Individual
  materialized submodules have their own manifest fences. The optional wiki
  model follows initialization through the metadata cutover. It does not model
  clients that address a retired name after routing and cleanup.
  The journal model starts with both names reserved under the owner lease.
  A prefix listing must observe existing destination bytes, including
  objects without a manifest. Independent writers cannot create new objects
  in the reserved destination between its inspection and cleanup.
  The retirement grace period protects readers holding an older
  manifest. The model can select a retired or abandoned instance without waiting
  for a wall clock. It does not claim that readers holding pre-retirement
  references forever continue to work. Requests and workers can stop at the
  modeled failure points.
- **Model bounds and progress.** The `.cfg` files declare every search bound.
  The grouped commit model follows two mutations of two refs and at most one
  competing write. A definitive version mismatch discards the draft, and the
  model explores retries with both requests still present. It omits network
  errors and additional attempts, which the Go committer bounds.
  A [separate bucket regression](../recovery_test.go) checks response loss
  after a completed CAS. The driver returns user metadata from the same object
  version as its bytes. The engine can confirm the write while its attempt ID
  remains on that manifest version. A later write can replace this evidence.
  The covering-pack model starts with two live packs and fixed, indexed object
  sets. It treats the bucket's immutable pack bytes and their validated index
  as one instance. Pack existence and concurrent retirement are checked by
  `PackLifecycle` and the Go bucket tests.
  The copy-generation model follows an all-present copy through its destination
  read. It starts with a handle bound to the original generation and permits a
  peer to replace that generation before the read. The check concerns coverage
  at acknowledgement. Later deletion is a separate operation.
  The filter model keeps one pack and exact index, one present and one absent
  object ID, and one cold probe. It permits an initial filter with a false
  positive and arbitrary later changes to its reported membership. The model
  abstracts checksum matching as a comparison to the published filter. It
  assumes storage corruption does not change the bytes into a different
  payload with a valid trailer for the same pack. It assumes the writer
  constructs its initial filter from the validated index, with no false
  negatives. The Go tests exercise filter construction and legacy, damaged,
  and mismatched payloads independently.
  The ingest model follows one pack from entry parsing to publication. It
  distinguishes the trailer position and spool errors from the decision to
  publish, and allows a padded stream to have a valid outer digest. The Go
  implementation uses the pinned go-git scanner to identify the entry
  boundary. The model omits hash arithmetic and models publication after
  validation. `PackLifecycle` and `StorageRecovery` check subsequent bucket
  and manifest updates.
  The push-cache model follows one new object and one transaction. A successful
  acknowledgement implies the manifest made the pack live, as modeled by the
  publication checks. An unconfirmed write can have either bucket outcome.
  The cache starts empty and its mutation is independent of the manifest
  write. The model omits eviction, subsequent repository deletion, and reads
  that started while the transaction was open. The Go regression checks that
  a late decoder cannot refill a closed scope.
  The pack model has two keys, two workers, and two epoch increments.
  The snapshot model has one writer and bounded sequences. Rename bounds
  manifest versions and distinguishes cutover from rollback cleanup. The
  acknowledgement model follows one conditional publication and includes a
  read that cannot confirm the outcome. The optional-wiki model has one
  possible first write and one mover.
  The journal model follows one mover, one recovery, and a crash at any
  queued or durable step. A destination copy stands for any durable bytes.
  State transitions distinguish an enqueued metadata write from its commit.
  The owner deletion model follows one organization intent and one reuse of
  its login. Owner identities are distinct. Legacy intents lack an owner ID,
  so the implementation resumes against a live organization only if its
  creation timestamp predates the intent. The Go tests cover the legacy
  comparison and require shared refresh to leave cleanup to the owner lease.
  The recovery model follows one pack
  pair through upload, publication, and collection. The configurations that
  disable deadlock checking explore safety with stopped workers or completed
  finite histories. None assumes fairness or proves eventual progress. The
  concrete recovery test checks that a successful retry finishes the interrupted
  deletion it observes.
- **Proof trust.** The Lean checker theorem concerns the replay over event
  values. The test adapter and JSON projection must faithfully report them.
  The proof audit permits `propext` (propositional extensionality) and
  `Quot.sound` (the quotient constructor respects its relation) as foundational
  dependencies and prints the dependencies actually used. It also checks the
  exported theorems against independently written statements. The checks of
  checker behavior still depend on the trace fixtures and negative controls.
  [Audit](Audit.lean)
- **Trace boundary.** The test observes one fake bucket and one repository.
  Successful pack and sidecar writes commute, and the Go writer waits for
  both before attempting the manifest CAS. The trace orders those observations
  before the committed CAS. Replaying a fault-injected trace checks that
  execution. The recovery replay requires a publication and a deletion so a
  recorder missing either kind of operation fails the check. TLC separately
  explores the abstract schedules. Driver contracts,
  projection review, and the other Go tests provide additional evidence.

See [Contributing](../../CONTRIBUTING.md#formal-verification) for the commands,
review workflow, and research references.
