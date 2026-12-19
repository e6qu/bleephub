-------------------------- MODULE ReferenceSnapshot --------------------------
EXTENDS Naturals

CONSTANTS MaxSequence, Safe
VARIABLES seq, snapshot, staged, present, selected
vars == <<seq, snapshot, staged, present, selected>>

Init == /\ seq = 0
        /\ snapshot = 0
        /\ staged = 0
        /\ present = {}
        /\ selected = 0

(* The key includes the sequence the pending compare-and-swap would install.
   One writer suffices to expose a race with a sweeper. Zero means absent. *)
Upload == /\ staged = 0
          /\ seq < MaxSequence
          /\ staged' = seq + 1
          /\ present' = present \cup {seq + 1}
          /\ UNCHANGED <<seq, snapshot, selected>>

Commit == /\ staged = seq + 1
          /\ seq' = staged
          /\ snapshot' = staged
          /\ staged' = 0
          /\ UNCHANGED <<present, selected>>

Advance == /\ seq < MaxSequence
           /\ staged # 0
           /\ seq' = seq + 1
           /\ staged' = 0
           /\ UNCHANGED <<snapshot, present, selected>>

Select(k) == /\ selected = 0
             /\ k \in present \ {snapshot}
             /\ ~Safe \/ k <= seq
             /\ selected' = k
             /\ UNCHANGED <<seq, snapshot, staged, present>>

Delete == /\ selected # 0
          /\ present' = present \ {selected}
          /\ selected' = 0
          /\ UNCHANGED <<seq, snapshot, staged>>

Next == Upload \/ Commit \/ Advance \/ Delete \/ (\E k \in present : Select(k))
Spec == Init /\ [][Next]_vars
CurrentSnapshotExists == snapshot = 0 \/ snapshot \in present
=============================================================================
