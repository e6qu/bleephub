--------------------------- MODULE RenamePublication -------------------------
EXTENDS Naturals

CONSTANTS MaxVersion, PublishAfterCopy, ReserveThaw
VARIABLES version, expected, frozen, destination, copied, route, refs, copiedRefs, phase
vars == <<version, expected, frozen, destination, copied, route, refs, copiedRefs, phase>>
Parts == {"pack", "refs"}

(* The application has acquired the owner lease and persisted an intent. Only
   its live move path can publish metadata. Recovery of an unpublished intent
   goes through Abort, never through Route. *)
Init ==
    /\ version = 0
    /\ expected = 0
    /\ frozen = FALSE
    /\ destination = FALSE
    /\ copied = {}
    /\ route = "source"
    /\ refs = 0
    /\ copiedRefs = 0
    /\ phase = "moving"

BeginWrite ==
    /\ route = "source"
    /\ ~frozen
    /\ expected' = version
    /\ UNCHANGED <<version, frozen, destination, copied, route, refs, copiedRefs, phase>>

Commit ==
    /\ route = "source"
    /\ ~frozen
    /\ version < MaxVersion
    /\ expected = version
    /\ refs' = refs + 1
    /\ version' = version + 1
    /\ UNCHANGED <<expected, frozen, destination, copied, route, copiedRefs, phase>>

Freeze ==
    /\ phase = "moving"
    /\ ~frozen
    /\ version < MaxVersion
    /\ (~ReserveThaw \/ version + 1 < MaxVersion)
    /\ frozen' = TRUE
    /\ version' = version + 1
    /\ UNCHANGED <<expected, destination, copied, route, refs, copiedRefs, phase>>

(* The object copies can become durable in either order. The destination
   manifest PUT and the metadata cutover are separate from those copies. *)
CopyPart(part) ==
    /\ phase = "moving"
    /\ frozen
    /\ part \in Parts \ copied
    /\ copied' = copied \cup {part}
    /\ copiedRefs' = (IF part = "refs" THEN refs ELSE copiedRefs)
    /\ UNCHANGED <<version, expected, frozen, destination, route, refs, phase>>

PublishCopy ==
    /\ phase = "moving"
    /\ frozen
    /\ ~destination
    /\ (~PublishAfterCopy \/ copied = Parts)
    /\ destination' = TRUE
    /\ UNCHANGED <<version, expected, frozen, copied, route, refs, copiedRefs, phase>>

Route ==
    /\ phase = "moving"
    /\ destination
    /\ route' = "destination"
    /\ phase' = "committed"
    /\ UNCHANGED <<version, expected, frozen, destination, copied, refs, copiedRefs>>

Abort ==
    /\ phase = "moving"
    /\ phase' = "rollback"
    /\ UNCHANGED <<version, expected, frozen, destination, copied, route, refs, copiedRefs>>

Thaw ==
    /\ phase = "rollback"
    /\ frozen
    /\ version < MaxVersion
    /\ frozen' = FALSE
    /\ version' = version + 1
    /\ UNCHANGED <<expected, destination, copied, route, refs, copiedRefs, phase>>

(* Cleanup can fail between Thaw and Purge. Source writes can resume even
   while the unused copy and the recovery intent are still durable. *)
Purge ==
    /\ phase = "rollback"
    /\ ~frozen
    /\ destination' = FALSE
    /\ copied' = {}
    /\ phase' = "aborted"
    /\ UNCHANGED <<version, expected, frozen, route, refs, copiedRefs>>

Idle ==
    /\ (route = "destination" \/ version = MaxVersion)
    /\ UNCHANGED vars

Next == BeginWrite \/ Commit \/ Freeze \/ (\E part \in Parts : CopyPart(part)) \/ PublishCopy \/
        Route \/ Abort \/ Thaw \/ Purge \/ Idle
Spec == Init /\ [][Next]_vars

RouteHasCompleteCopy ==
    route = "destination" => destination /\ copied = Parts /\ frozen /\ copiedRefs = refs
RollbackKeepsSourceRoute == phase \in {"rollback", "aborted"} => route = "source"
FenceLeavesRollbackHeadroom == frozen => version < MaxVersion

(* Historical overclaim. The real rollback sequence violates this predicate. *)
EveryCopyKeepsSourceFrozen == destination => frozen
=============================================================================
