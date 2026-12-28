------------------------------ MODULE CopyGeneration ------------------------
CONSTANT TrustCache
VARIABLES generation, objects, outcome
vars == <<generation, objects, outcome>>

Init ==
    /\ generation = "original"
    /\ objects = {"source-object"}
    /\ outcome = "waiting"

(* The handle still has its original generation and proof of coverage. A
   different replica can replace that repository before this copy runs. *)
Replace ==
    /\ outcome = "waiting"
    /\ generation = "original"
    /\ generation' = "replacement"
    /\ objects' = {}
    /\ UNCHANGED outcome

Complete ==
    /\ outcome = "waiting"
    /\ outcome' = IF TrustCache \/ generation = "original" THEN "copied" ELSE "gone"
    /\ UNCHANGED <<generation, objects>>

Keep == UNCHANGED vars

Spec == Init /\ [][Replace \/ Complete \/ Keep]_vars
CopyReportsCurrentCoverage == outcome = "copied" => "source-object" \in objects
=============================================================================
