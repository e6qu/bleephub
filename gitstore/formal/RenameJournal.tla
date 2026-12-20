------------------------------ MODULE RenameJournal --------------------------
CONSTANTS CheckDestination, WaitForIntent, WaitForCutover
VARIABLES phase, hadOther, destination, observed, intent, route, sourcePresent
vars == <<phase, hadOther, destination, observed, intent, route, sourcePresent>>

Init ==
    /\ phase = "reserved"
    /\ hadOther \in BOOLEAN
    /\ destination = (IF hadOther THEN "other" ELSE "empty")
    /\ observed = "unread"
    /\ intent = "none"
    /\ route = "source"
    /\ sourcePresent = TRUE

Inspect ==
    /\ phase = "reserved"
    /\ observed' = destination
    /\ phase' = "checked"
    /\ UNCHANGED <<hadOther, destination, intent, route, sourcePresent>>

QueueIntent ==
    /\ phase = "checked"
    /\ (~CheckDestination \/ observed = "empty")
    /\ phase' = "intent queued"
    /\ UNCHANGED <<hadOther, destination, observed, intent, route, sourcePresent>>

CommitIntent ==
    /\ phase = "intent queued"
    /\ intent' = "purge destination"
    /\ phase' = "ready"
    /\ UNCHANGED <<hadOther, destination, observed, route, sourcePresent>>

Copy ==
    /\ (phase = "ready" \/ (~WaitForIntent /\ phase = "intent queued"))
    /\ destination = "empty"
    /\ destination' = "copy"
    /\ phase' = "copied"
    /\ UNCHANGED <<hadOther, observed, intent, route, sourcePresent>>

QueueCutover ==
    /\ phase = "copied"
    /\ phase' = "cutover queued"
    /\ UNCHANGED <<hadOther, destination, observed, intent, route, sourcePresent>>

(* One database transaction publishes the route and changes what recovery
   may purge. Queueing it makes neither update durable. *)
CommitCutover ==
    /\ phase = "cutover queued"
    /\ phase' = "published"
    /\ route' = "destination"
    /\ intent' = "purge source"
    /\ UNCHANGED <<hadOther, destination, observed, sourcePresent>>

PurgeSource ==
    /\ (phase = "published" \/ (~WaitForCutover /\ phase = "cutover queued") \/
          (phase = "stopped" /\ intent = "purge source"))
    /\ sourcePresent' = FALSE
    /\ phase' = "done"
    /\ intent' = "none"
    /\ UNCHANGED <<hadOther, destination, observed, route>>

Crash ==
    /\ phase \notin {"stopped", "done"}
    /\ phase' = "stopped"
    /\ UNCHANGED <<hadOther, destination, observed, intent, route, sourcePresent>>

PurgeDestination ==
    /\ phase = "stopped"
    /\ intent = "purge destination"
    /\ phase' = "done"
    /\ destination' = "empty"
    /\ intent' = "none"
    /\ UNCHANGED <<hadOther, observed, route, sourcePresent>>

Next == Inspect \/ QueueIntent \/ CommitIntent \/ Copy \/ QueueCutover \/
        CommitCutover \/ PurgeSource \/ Crash \/ PurgeDestination
Spec == Init /\ [][Next]_vars

PreExistingObjectsSurvive == hadOther => destination = "other"
UnpublishedCopyHasIntent == (destination = "copy" /\ route = "source") => intent = "purge destination"
DurableRouteHasObjects == (route = "source" => sourcePresent) /\
                          (route = "destination" => destination = "copy")
=============================================================================
