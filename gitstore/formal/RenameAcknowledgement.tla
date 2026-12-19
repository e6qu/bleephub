--------------------------- MODULE RenameAcknowledgement ----------------------
CONSTANTS ConfirmOnError, MatchBody
VARIABLES durable, stage
vars == <<durable, stage>>

Init ==
    /\ durable = "missing"
    /\ stage = "publishing"

(* A preflight HEAD sees no destination. The conditional PUT must still
   reject a different publisher that wins before it is applied. *)
Compete ==
    /\ stage = "publishing"
    /\ durable = "missing"
    /\ durable' = "other"
    /\ UNCHANGED stage

Publish(loseResponse) ==
    /\ stage = "publishing"
    /\ durable' = (IF durable = "missing" THEN "ours" ELSE durable)
    /\ stage' = (IF (durable = "missing" /\ ~loseResponse) THEN "accepted" ELSE "checking")

FailBeforeWrite ==
    /\ stage = "publishing"
    /\ stage' = "checking"
    /\ UNCHANGED durable

Inspect ==
    /\ stage = "checking"
    /\ ConfirmOnError
    /\ stage' = (IF durable = "ours" \/ (~MatchBody /\ durable # "missing")
                 THEN "accepted" ELSE "refused")
    /\ UNCHANGED durable

SkipCheck ==
    /\ stage = "checking"
    /\ ~ConfirmOnError
    /\ stage' = "refused"
    /\ UNCHANGED durable

ReadUnavailable ==
    /\ stage = "checking"
    /\ ConfirmOnError
    /\ stage' = "unresolved"
    /\ UNCHANGED durable

Next == Compete \/ Publish(TRUE) \/ Publish(FALSE) \/ FailBeforeWrite \/
        Inspect \/ SkipCheck \/ ReadUnavailable
Spec == Init /\ [][Next]_vars

AcceptedOwnPublication == stage = "accepted" => durable = "ours"
RecoverDurableResult == stage = "refused" => durable # "ours"
=============================================================================
