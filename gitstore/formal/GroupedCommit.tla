------------------------------ MODULE GroupedCommit --------------------------
EXTENDS Naturals
CONSTANT EarlyRefusal
VARIABLES version, guard, branch, phase, baseVersion, draftGuard, draftBranch, second
vars == <<version, guard, branch, phase, baseVersion, draftGuard, draftBranch, second>>

Init ==
    /\ version = 0
    /\ guard = 0
    /\ branch = 0
    /\ phase = "ready"
    /\ baseVersion = 0
    /\ draftGuard = 0
    /\ draftBranch = 0
    /\ second = "waiting"

(* First mutation changes both refs when guard is zero. The second can
   change the branch only when its old value is still zero. *)
Draft ==
    /\ phase = "ready"
    /\ phase' = "drafted"
    /\ baseVersion' = version
    /\ draftGuard' = IF guard = 0 THEN 1 ELSE guard
    /\ draftBranch' = IF guard = 0 THEN 1 ELSE IF second = "waiting" THEN 2 ELSE branch
    /\ second' = IF EarlyRefusal /\ guard = 0 THEN "refused" ELSE second
    /\ UNCHANGED <<version, guard, branch>>

Compete ==
    /\ phase # "done"
    /\ guard = 0
    /\ guard' = 3
    /\ version' = version + 1
    /\ UNCHANGED <<branch, phase, baseVersion, draftGuard, draftBranch, second>>

LoseSwap ==
    /\ phase = "drafted"
    /\ version # baseVersion
    /\ phase' = "ready"
    /\ UNCHANGED <<version, guard, branch, baseVersion, draftGuard, draftBranch, second>>

Swap ==
    /\ phase = "drafted"
    /\ version = baseVersion
    /\ version' = version + 1
    /\ guard' = draftGuard
    /\ branch' = draftBranch
    /\ phase' = "done"
    /\ second' = IF draftBranch = 2 THEN "accepted" ELSE "refused"
    /\ UNCHANGED <<baseVersion, draftGuard, draftBranch>>

Completed == phase = "done" /\ UNCHANGED vars

Spec == Init /\ [][Draft \/ Compete \/ LoseSwap \/ Swap \/ Completed]_vars
RefusalHasCommittedCause == second = "refused" => branch = 1
RetryCanCommitSecondMutation == (phase = "done" /\ guard = 3) => second = "accepted"
=============================================================================
