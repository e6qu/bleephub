------------------------------ MODULE OwnerDeletion --------------------------
CONSTANTS WaitForCommit, MatchOwnerID
VARIABLES phase, owner, intent, livePackages, bytes, reused
vars == <<phase, owner, intent, livePackages, bytes, reused>>

Init ==
    /\ phase = "ready"
    /\ owner = "original"
    /\ intent = FALSE
    /\ livePackages = {"original"}
    /\ bytes = {"original"}
    /\ reused = FALSE

(* An organization intent can survive independently of the transaction
   removing its package metadata. The queued transaction can be lost. *)
QueueRemoval ==
    /\ phase = "ready"
    /\ phase' = "queued"
    /\ intent' = TRUE
    /\ UNCHANGED <<owner, livePackages, bytes, reused>>

CommitRemoval ==
    /\ phase = "queued"
    /\ phase' = "committed"
    /\ owner' = "none"
    /\ livePackages' = livePackages \ {"original"}
    /\ UNCHANGED <<intent, bytes, reused>>

Crash ==
    /\ phase \in {"queued", "committed"}
    /\ phase' = "stopped"
    /\ UNCHANGED <<owner, intent, livePackages, bytes, reused>>

ReuseLogin ==
    /\ owner = "none"
    /\ ~reused
    /\ owner' = "replacement"
    /\ livePackages' = livePackages \cup {"replacement"}
    /\ bytes' = bytes \cup {"replacement"}
    /\ reused' = TRUE
    /\ UNCHANGED <<phase, intent>>

(* Legacy recovery looked up the login. A record with an owner identifier
   can remove metadata only when the currently loaded owner matches it. *)
Resume ==
    LET matches == owner = "original" \/ (~MatchOwnerID /\ owner = "replacement") IN
    /\ phase = "stopped"
    /\ intent
    /\ phase' = "committed"
    /\ owner' = (IF matches THEN "none" ELSE owner)
    /\ livePackages' = (IF matches THEN livePackages \ {owner} ELSE livePackages)
    /\ UNCHANGED <<intent, bytes, reused>>

Cleanup ==
    /\ (phase = "committed" \/ (~WaitForCommit /\ phase = "queued"))
    /\ bytes' = bytes \ {"original"}
    /\ phase' = "done"
    /\ intent' = FALSE
    /\ UNCHANGED <<owner, livePackages, reused>>

Next == QueueRemoval \/ CommitRemoval \/ Crash \/ ReuseLogin \/ Resume \/ Cleanup
Spec == Init /\ [][Next]_vars

LivePackagesRetainBytes == livePackages \subseteq bytes
ReplacementOwnerSurvives == reused => owner = "replacement"
=============================================================================
