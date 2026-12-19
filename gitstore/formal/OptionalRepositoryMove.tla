------------------------- MODULE OptionalRepositoryMove ----------------------
CONSTANT FenceMissing
VARIABLES source, observed, phase, storedWrite, copiedWrite
vars == <<source, observed, phase, storedWrite, copiedWrite>>

Init ==
    /\ source = "absent"
    /\ observed = "unread"
    /\ phase = "preparing"
    /\ storedWrite = FALSE
    /\ copiedWrite = FALSE

(* First use of a wiki and fencing an absent wiki both contend on the source
   manifest's IfAbsent write. Neither can overwrite the other's result. *)
Initialize ==
    /\ phase # "committed"
    /\ source = "absent"
    /\ source' = "writable"
    /\ storedWrite' = TRUE
    /\ UNCHANGED <<observed, phase, copiedWrite>>

Read ==
    /\ phase = "preparing"
    /\ observed' = source
    /\ UNCHANGED <<source, phase, storedWrite, copiedWrite>>

ReserveEmpty ==
    /\ phase = "preparing"
    /\ FenceMissing
    /\ observed = "absent"
    /\ source = "absent"
    /\ source' = "fenced"
    /\ phase' = "prepared"
    /\ UNCHANGED <<observed, storedWrite, copiedWrite>>

FenceExisting ==
    /\ phase = "preparing"
    /\ observed = "writable"
    /\ source = "writable"
    /\ source' = "fenced"
    /\ phase' = "copying"
    /\ UNCHANGED <<observed, storedWrite, copiedWrite>>

OmitMissing ==
    /\ phase = "preparing"
    /\ ~FenceMissing
    /\ observed = "absent"
    /\ phase' = "prepared"
    /\ UNCHANGED <<source, observed, storedWrite, copiedWrite>>

Copy ==
    /\ phase = "copying"
    /\ copiedWrite' = storedWrite
    /\ phase' = "prepared"
    /\ UNCHANGED <<source, observed, storedWrite>>

Cutover ==
    /\ phase = "prepared"
    /\ phase' = "committed"
    /\ UNCHANGED <<source, observed, storedWrite, copiedWrite>>

Next == Initialize \/ Read \/ ReserveEmpty \/ FenceExisting \/ OmitMissing \/ Copy \/ Cutover
Spec == Init /\ [][Next]_vars

AcknowledgedWriteMoved == (phase = "committed" /\ storedWrite) => copiedWrite
=============================================================================
