------------------------------ MODULE FilterIntegrity ----------------------
CONSTANT TrustUnchecked
VARIABLES contents, published, stored, hasTrailer, probe, result
vars == <<contents, published, stored, hasTrailer, probe, result>>
ObjectIds == {"present", "absent"}

Init ==
    /\ contents = {"present"}
    /\ published \in {contents, ObjectIds}
    /\ stored = published
    /\ hasTrailer \in BOOLEAN
    /\ probe \in ObjectIds
    /\ result = "pending"

Damage ==
    /\ result = "pending"
    /\ stored' \in SUBSET ObjectIds
    /\ UNCHANGED <<contents, published, hasTrailer, probe, result>>

Answer ==
    /\ result = "pending"
    /\ LET verified == hasTrailer /\ stored = published
       IN result' == IF (verified \/ TrustUnchecked) /\ probe \notin stored
                     THEN "absent"
                     ELSE IF probe \in contents THEN "present" ELSE "absent"
    /\ UNCHANGED <<contents, published, stored, hasTrailer, probe>>

Spec == Init /\ [][Damage \/ Answer]_vars
ProbePreservesMembership == result # "pending" => (result = "present") = (probe \in contents)
=============================================================================
