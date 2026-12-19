# Git object-store verification

The manifest is the publication point. A reader follows its live pack names
and reference snapshot. New bytes are written before the conditional manifest
write. An object key identifies a single physical instance, even when multiple
instances contain the same Git pack bytes.

| Model | Protocol covered |
| --- | --- |
| [PackLifecycle](PackLifecycle.tla) | Staging both objects of a pack, publishing, retiring, fencing an orphan, and overlapping reclaims. Live keys retain their bytes. A delayed delete cannot target a live pack. |
| [ReferenceSnapshot](ReferenceSnapshot.tla) | Uploading a folded snapshot for the next manifest sequence, publishing it, losing the CAS, and reclaiming old snapshots. The manifest's current snapshot retains its bytes. |
| [RenamePublication](RenamePublication.tla) | Fencing source writes by CAS, completing the destination copy, changing the route, and cancelling an unpublished rename. Tracked warm ref commits use one manifest write with an optional snapshot write. |
| [StorageSafety](StorageSafety.lean) | Pack lifecycle properties over arbitrary epochs, snapshot sequence fencing, repository generation checks, and warm ref and copy operation budgets. |

The legacy pack configuration permits reuse of a physical name and publication
without an epoch check. TLC finds a missing live pack after a staged upload is
selected for deletion, reclaimed, and then published. Reusing content after
an overlapping deletion is covered by the same physical-name rule. The legacy
snapshot configuration lets a sweeper select the next snapshot by age while
the writer can still publish it. Both legacy runs must produce their expected
counterexamples for the CI check to pass.

The Go pack actions are `uploadPackAt`, `draft.addPack`, `draft.retire`, and
`repository.sweep`. A snapshot is uploaded by `committer.write`, fenced by the
manifest CAS and tested for collection in `repository.sweep`. The rename model
follows `Store.PrepareRename` and the application's pending-rename protocol.
The application reserves each namespace and serializes its lifecycle actions.

The models assume unique instance identifiers, atomic conditional manifest
writes, and nondecreasing sequence within each repository generation. Git
digests are opaque content identities. The bounds in the TLC configs limit the
explored instances, workers, and counters. The Lean proofs check the abstract
transitions and budgets. Go tests connect these assumptions to request counts,
real pack bytes, and forced interleavings. Old readers use the production grace
period. Driver retries, multipart copy, cold reads, and store latency are
measured or tested separately from the warm operation budgets.

A ref batch sorts its changes once and publishes through one manifest write
plus one snapshot write when it folds. A warm ref-only manifest refresh
reuses the existing pack order and parsed indexes. A repository copy performs
one source manifest GET, one destination HEAD and one conditional manifest
PUT. It issues two server-side Copy operations per live pack, one for the
snapshot when present, and three attempts for optional Git metadata. There
are no client pack downloads or listings in that path. The copy budget counts
bucket operations, which drivers may implement with multiple requests.

Run the bounded models and Lean proofs with:

```sh
bash gitstore/formal/check-tlc.sh /absolute/path/to/tla2tools.jar
cd gitstore/formal
lean -DwarningAsError=true StorageSafety.lean
```

The CI job pins TLC 1.7.4 and Lean 4.28.0. Large-repository and disk-cache-disabled
checks run in the hosted CI gate.
