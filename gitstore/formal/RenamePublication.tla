--------------------------- MODULE RenamePublication -------------------------
EXTENDS Naturals

CONSTANTS MaxVersion
VARIABLES version, expected, frozen, destination, route, refs,
          copiedRefs, writes, reads, listed
vars == <<version, expected, frozen, destination, route, refs,
          copiedRefs, writes, reads, listed>>

Init == /\ version = 0
        /\ expected = 0
        /\ frozen = FALSE
        /\ destination = FALSE
        /\ route = "source"
        /\ refs = 0
        /\ copiedRefs = 0
        /\ writes = 0
        /\ reads = 0
        /\ listed = 0

BeginWrite == /\ route = "source"
              /\ ~frozen
              /\ expected' = version
              /\ UNCHANGED <<version, frozen, destination, route,
                             refs, copiedRefs, writes, reads, listed>>

(* An uncontended warm ref group advances the version regardless of group size.
   The optional fold contributes one immutable snapshot PUT. *)
Commit(fold) == /\ route = "source"
                /\ ~frozen
                /\ version < MaxVersion
                /\ expected = version
                /\ refs' = refs + 1
                /\ version' = version + 1
                /\ writes' = IF fold THEN 2 ELSE 1
                /\ UNCHANGED <<expected, frozen, destination, route,
                               copiedRefs, reads, listed>>

Freeze == /\ route = "source"
          /\ ~frozen
          /\ version < MaxVersion
          /\ frozen' = TRUE
          /\ version' = version + 1
          /\ UNCHANGED <<expected, destination, route, refs,
                         copiedRefs, writes, reads, listed>>

(* Copy completion includes all live pack pairs and any snapshot. Partial
   copies have no destination manifest and are invisible to the router. *)
Copy == /\ frozen
        /\ ~destination
        /\ route = "source"
        /\ destination' = TRUE
        /\ copiedRefs' = refs
        /\ UNCHANGED <<version, expected, frozen, route,
                       refs, writes, reads, listed>>

Route == /\ frozen
         /\ destination
         /\ route = "source"
         /\ route' = "destination"
         /\ UNCHANGED <<version, expected, frozen, destination,
                        refs, copiedRefs, writes, reads, listed>>

Cancel == /\ frozen
          /\ route = "source"
          /\ version < MaxVersion
          /\ frozen' = FALSE
          /\ destination' = FALSE
          /\ version' = version + 1
          /\ UNCHANGED <<expected, route, refs, copiedRefs, writes, reads, listed>>

(* The model ends after cutover, or when the version bound rules out another
   source write. An idle step marks these as successful terminal states. *)
Idle == /\ (route = "destination" \/ (version = MaxVersion /\ ~frozen))
        /\ UNCHANGED vars

Next == BeginWrite \/ Commit(FALSE) \/ Commit(TRUE) \/ Freeze \/ Copy \/ Route \/ Cancel \/ Idle
Spec == Init /\ [][Next]_vars

RouteHasCompleteCopy == route = "destination" => destination /\ frozen /\ copiedRefs = refs
CopiedSourceRemainsFrozen == destination => frozen /\ copiedRefs = refs
WarmCommitBudget == writes <= 2 /\ reads = 0 /\ listed = 0
=============================================================================
