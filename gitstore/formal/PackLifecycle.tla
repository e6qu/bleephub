---------------------------- MODULE PackLifecycle ----------------------------
EXTENDS Naturals, FiniteSets

CONSTANTS Keys, Workers, MaxEpoch, Safe, None
VARIABLES used, bytes, live, retired, epoch, staged, deletions
vars == <<used, bytes, live, retired, epoch, staged, deletions>>

Init == /\ used = {}
        /\ bytes = {}
        /\ live = {}
        /\ retired = {}
        /\ epoch = 0
        /\ staged = [w \in Workers |-> [key |-> None, fence |-> 0]]
        /\ deletions = [w \in Workers |-> None]

(* One action represents completion of both immutable object PUTs. A worker
   can stop after any action, leaving a staged pack or a deletion behind. *)
Upload(w, k) ==
    /\ staged[w].key = None
    /\ ~Safe \/ k \notin used
    /\ used' = used \cup {k}
    /\ bytes' = bytes \cup {k}
    /\ staged' = [staged EXCEPT ![w] = [key |-> k, fence |-> epoch]]
    /\ UNCHANGED <<live, retired, epoch, deletions>>

Publish(w) ==
    LET k == staged[w].key IN
    /\ k \in Keys \ retired
    /\ ~Safe \/ staged[w].fence = epoch
    /\ live' = live \cup {k}
    /\ staged' = [staged EXCEPT ![w].key = None]
    /\ UNCHANGED <<used, bytes, retired, epoch, deletions>>

Abandon(w) ==
    /\ staged[w].key # None
    /\ staged' = [staged EXCEPT ![w].key = None]
    /\ UNCHANGED <<used, bytes, live, retired, epoch, deletions>>

Retire(k) ==
    /\ k \in live
    /\ live' = live \ {k}
    /\ retired' = retired \cup {k}
    /\ UNCHANGED <<used, bytes, epoch, staged, deletions>>

(* The age and listing filters may authorize any unpublished key here. The
   safety argument is independent of clocks, grace periods, and writer speed. *)
FenceOrphan(k) ==
    /\ k \in bytes \ (live \cup retired)
    /\ epoch < MaxEpoch
    /\ epoch' = epoch + 1
    /\ retired' = retired \cup {k}
    /\ UNCHANGED <<used, bytes, live, staged, deletions>>

SelectDeletion(w, k) ==
    /\ deletions[w] = None
    /\ k \in retired
    /\ deletions' = [deletions EXCEPT ![w] = k]
    /\ UNCHANGED <<used, bytes, live, retired, epoch, staged>>

Delete(w) ==
    LET k == deletions[w] IN
    /\ k # None
    /\ bytes' = bytes \ {k}
    /\ retired' = retired \ {k}
    /\ deletions' = [deletions EXCEPT ![w] = None]
    /\ UNCHANGED <<used, live, epoch, staged>>

Next == \/ \E w \in Workers, k \in Keys : Upload(w, k) \/ SelectDeletion(w, k)
        \/ \E w \in Workers : Publish(w) \/ Abandon(w) \/ Delete(w)
        \/ \E k \in Keys : Retire(k) \/ FenceOrphan(k)

Spec == Init /\ [][Next]_vars
LivePacksExist == live \subseteq bytes
DeletionDoesNotTargetLive == \A w \in Workers : deletions[w] \notin live
=============================================================================
