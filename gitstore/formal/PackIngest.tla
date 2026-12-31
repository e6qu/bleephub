------------------------------ MODULE PackIngest ---------------------------
CONSTANT SkipBoundary, IgnoreWriteError
VARIABLES extent, writeFailed, checked, published
vars == <<extent, writeFailed, checked, published>>

Init ==
    /\ extent = "entries"
    /\ writeFailed = FALSE
    /\ checked = FALSE
    /\ published = FALSE

Finish ==
    /\ extent = "entries"
    /\ extent' \in {"at-checksum", "padded"}
    /\ UNCHANGED <<writeFailed, checked, published>>

WriteError ==
    /\ ~checked
    /\ ~writeFailed
    /\ writeFailed' = TRUE
    /\ UNCHANGED <<extent, checked, published>>

Check ==
    /\ extent # "entries"
    /\ ~checked
    /\ checked' = TRUE
    /\ UNCHANGED <<extent, writeFailed, published>>

Publish ==
    /\ checked /\ ~published
    /\ (extent = "at-checksum" \/ SkipBoundary)
    /\ (~writeFailed \/ IgnoreWriteError)
    /\ published' = TRUE
    /\ UNCHANGED <<extent, writeFailed, checked>>

Spec == Init /\ [][Finish \/ WriteError \/ Check \/ Publish]_vars
OnlyCompleteInputPublishes == published => (extent = "at-checksum" /\ ~writeFailed)
=============================================================================
