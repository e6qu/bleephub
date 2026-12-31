------------------------------- MODULE PushCache ---------------------------
CONSTANT PromoteRefused, KeepClosedView
VARIABLES outcome, live, privateEntry, publicEntry, closed, servedAfterClose
vars == <<outcome, live, privateEntry, publicEntry, closed, servedAfterClose>>

Init ==
    /\ outcome = "pending"
    /\ live = FALSE
    /\ privateEntry = FALSE
    /\ publicEntry = FALSE
    /\ closed = FALSE
    /\ servedAfterClose = FALSE

Decode ==
    /\ outcome = "pending"
    /\ privateEntry' = TRUE
    /\ UNCHANGED <<outcome, live, publicEntry, closed, servedAfterClose>>

FinishPush ==
    /\ outcome = "pending"
    /\ \/ /\ outcome' = "accepted"
          /\ live' = TRUE
       \/ /\ outcome' \in {"refused", "aborted"}
          /\ live' = FALSE
       \/ /\ outcome' = "unconfirmed"
          /\ live' \in BOOLEAN
    /\ UNCHANGED <<privateEntry, publicEntry, closed, servedAfterClose>>

FinishCache ==
    /\ outcome # "pending"
    /\ ~closed
    /\ publicEntry' = (privateEntry /\ (outcome = "accepted" \/ PromoteRefused))
    /\ privateEntry' = (privateEntry /\ KeepClosedView)
    /\ closed' = TRUE
    /\ UNCHANGED <<outcome, live, servedAfterClose>>

ReadAfterClose ==
    /\ closed
    /\ servedAfterClose' = (live \/ publicEntry \/ privateEntry)
    /\ UNCHANGED <<outcome, live, privateEntry, publicEntry, closed>>

Spec == Init /\ [][Decode \/ FinishPush \/ FinishCache \/ ReadAfterClose]_vars
OnlyLiveObjectsReachReaders == (publicEntry \/ servedAfterClose) => live
=============================================================================
