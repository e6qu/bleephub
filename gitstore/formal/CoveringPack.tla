------------------------------ MODULE CoveringPack ---------------------------
EXTENDS Naturals, FiniteSets
CONSTANT CountsOnly
VARIABLES live, retired, selection, knownObjects
vars == <<live, retired, selection, knownObjects>>

Objects(pack) == CASE pack = "cover" -> {"a", "b"}
                  [] pack = "overlap" -> {"a"}
                  [] OTHER -> {"c"}

Present(packs) == UNION {Objects(pack) : pack \in packs}

Init ==
    /\ live \in {{"cover", "overlap"}, {"cover", "different"}}
    /\ retired = {}
    /\ selection = {}
    /\ knownObjects = Present(live)

Select ==
    /\ selection = {}
    /\ retired = {}
    /\ selection' = live \ {"cover"}
    /\ UNCHANGED <<live, retired, knownObjects>>

Reuse ==
    /\ selection # {}
    /\ {"cover"} \cup selection \subseteq live
    /\ IF CountsOnly THEN Cardinality(Present(selection)) <= Cardinality(Objects("cover"))
                    ELSE Present(selection) \subseteq Objects("cover")
    /\ live' = live \ selection
    /\ retired' = retired \cup selection
    /\ selection' = {}
    /\ UNCHANGED knownObjects

Keep == UNCHANGED vars

Spec == Init /\ [][Select \/ Reuse \/ Keep]_vars
ReusePreservesObjects == knownObjects \subseteq Present(live)
=============================================================================
