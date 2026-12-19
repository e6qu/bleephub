--------------------------- MODULE RenamePublication -------------------------
EXTENDS Naturals

CONSTANT MaxVersion
VARIABLES version, expected, frozen, destination, route, refs, copiedRefs, phase
vars == <<version, expected, frozen, destination, route, refs, copiedRefs, phase>>

(* The application has acquired the owner lease and persisted an intent. Only
   its live move path can publish metadata. Recovery of an unpublished intent
   goes through Abort, never through Route. *)
Init ==
    /\ version = 0
    /\ expected = 0
    /\ frozen = FALSE
    /\ destination = FALSE
    /\ route = "source"
    /\ refs = 0
    /\ copiedRefs = 0
    /\ phase = "moving"

BeginWrite ==
    /\ route = "source"
    /\ ~frozen
    /\ expected' = version
    /\ UNCHANGED <<version, frozen, destination, route, refs, copiedRefs, phase>>

Commit ==
    /\ route = "source"
    /\ ~frozen
    /\ version < MaxVersion
    /\ expected = version
    /\ refs' = refs + 1
    /\ version' = version + 1
    /\ UNCHANGED <<expected, frozen, destination, route, copiedRefs, phase>>

Freeze ==
    /\ phase = "moving"
    /\ ~frozen
    /\ version < MaxVersion
    /\ frozen' = TRUE
    /\ version' = version + 1
    /\ UNCHANGED <<expected, destination, route, refs, copiedRefs, phase>>

Copy ==
    /\ phase = "moving"
    /\ frozen
    /\ ~destination
    /\ destination' = TRUE
    /\ copiedRefs' = refs
    /\ UNCHANGED <<version, expected, frozen, route, refs, phase>>

Route ==
    /\ phase = "moving"
    /\ destination
    /\ route' = "destination"
    /\ phase' = "committed"
    /\ UNCHANGED <<version, expected, frozen, destination, refs, copiedRefs>>

Abort ==
    /\ phase = "moving"
    /\ phase' = "rollback"
    /\ UNCHANGED <<version, expected, frozen, destination, route, refs, copiedRefs>>

Thaw ==
    /\ phase = "rollback"
    /\ frozen
    /\ version < MaxVersion
    /\ frozen' = FALSE
    /\ version' = version + 1
    /\ UNCHANGED <<expected, destination, route, refs, copiedRefs, phase>>

(* Cleanup can fail between Thaw and Purge. Source writes can resume even
   while the unused copy and the recovery intent are still durable. *)
Purge ==
    /\ phase = "rollback"
    /\ ~frozen
    /\ destination' = FALSE
    /\ phase' = "aborted"
    /\ UNCHANGED <<version, expected, frozen, route, refs, copiedRefs>>

Idle ==
    /\ (route = "destination" \/ version = MaxVersion)
    /\ UNCHANGED vars

Next == BeginWrite \/ Commit \/ Freeze \/ Copy \/ Route \/ Abort \/ Thaw \/ Purge \/ Idle
Spec == Init /\ [][Next]_vars

RouteHasCompleteCopy == route = "destination" => destination /\ frozen /\ copiedRefs = refs
RollbackKeepsSourceRoute == phase \in {"rollback", "aborted"} => route = "source"

(* Historical overclaim. The real rollback sequence violates this predicate. *)
EveryCopyKeepsSourceFrozen == destination => frozen
=============================================================================
