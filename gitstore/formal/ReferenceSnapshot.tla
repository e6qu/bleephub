-------------------------- MODULE ReferenceSnapshot --------------------------
EXTENDS Naturals

CONSTANTS MaxSequence, Safe, DurableFence
VARIABLES seq, snapshot, staged, keySequence, present, fence, selected
vars == <<seq, snapshot, staged, keySequence, present, fence, selected>>
Keys == 1..MaxSequence

Init == /\ seq = 0
        /\ snapshot = 0
        /\ staged = 0
        /\ keySequence = [key \in Keys |-> 0]
        /\ present = {}
        /\ fence = 0
        /\ selected = 0

(* The key includes the sequence the pending compare-and-swap would install.
   Each key represents a distinct nonce. An expired or deleted key is never
   reused, even by a retry at the same sequence. Zero means absent. *)
Upload(key) == /\ staged = 0
               /\ seq < MaxSequence
               /\ keySequence[key] = 0
               /\ staged' = key
               /\ keySequence' = [keySequence EXCEPT ![key] = seq + 1]
               /\ present' = present \cup {key}
               /\ UNCHANGED <<seq, snapshot, fence, selected>>

Commit == /\ staged # 0
          /\ keySequence[staged] = seq + 1
          /\ seq' = seq + 1
          /\ snapshot' = staged
          /\ staged' = 0
          /\ UNCHANGED <<keySequence, present, fence, selected>>

(* A failed writer can leave a staged key behind without a manifest swap. *)
Abandon == /\ staged # 0
           /\ staged' = 0
           /\ UNCHANGED <<seq, snapshot, keySequence, present, fence, selected>>

(* A listed candidate has aged out. Model age nondeterministically by
   allowing a listing to choose any present key for the next sequence. *)
PrepareFence(key) == /\ fence = 0
                     /\ key \in present
                     /\ keySequence[key] = seq + 1
                     /\ fence' = key
                     /\ UNCHANGED <<seq, snapshot, staged, keySequence, present, selected>>

(* A fence consumes a sequence by CAS. If the fold wins first, the snapshot
   named by the newer manifest is still excluded from deletion. *)
CommitFence == /\ fence # 0
               /\ seq < MaxSequence
               /\ seq' = seq + 1
               /\ fence' = 0
               /\ staged' = 0
               /\ UNCHANGED <<snapshot, keySequence, present, selected>>

Select(k) == /\ selected = 0
             /\ k \in present \ {snapshot}
             /\ ~Safe \/ keySequence[k] <= seq \/ (~DurableFence /\ fence = k)
             /\ selected' = k
             /\ UNCHANGED <<seq, snapshot, staged, keySequence, present, fence>>

Delete == /\ selected # 0
          /\ present' = present \ {selected}
          /\ selected' = 0
          /\ UNCHANGED <<seq, snapshot, staged, keySequence, fence>>

Next == Commit \/ Abandon \/ CommitFence \/ Delete
        \/ (\E k \in Keys : Upload(k) \/ PrepareFence(k) \/ Select(k))
Spec == Init /\ [][Next]_vars
CurrentSnapshotExists == snapshot = 0 \/ snapshot \in present
=============================================================================
