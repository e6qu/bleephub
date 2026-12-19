--------------------------- MODULE StorageRecovery ---------------------------
EXTENDS FiniteSets

CONSTANTS EagerDelete, ForgetRetirementEarly
VARIABLES present, manifest, writer, selected, deletionStarted
vars == <<present, manifest, writer, selected, deletionStarted>>
Parts == {"pack", "sidecar"}

Init == /\ present = {}
        /\ manifest = "absent"
        /\ writer = "uploading"
        /\ selected = FALSE
        /\ deletionStarted = FALSE

(* Each successful PUT has its own effect. Loss of the application process can
   leave either part behind. An upload is eligible to publish after both PUTs. *)
Put(part) == /\ writer = "uploading"
             /\ part \in Parts \ present
             /\ present' = present \cup {part}
             /\ writer' = IF present' = Parts THEN "ready" ELSE writer
             /\ UNCHANGED <<manifest, selected, deletionStarted>>

(* The store accepts the manifest CAS before its acknowledgement reaches the
   client. Retrying the old CAS can now return a conflict. *)
Publish(loseResponse) == /\ writer = "ready"
                          /\ manifest = "absent"
                          /\ manifest' = "live"
                          /\ writer' = IF loseResponse THEN "uncertain" ELSE "done"
                          /\ UNCHANGED <<present, selected, deletionStarted>>

Retry == /\ writer = "uncertain"
         /\ writer' = "refused"
         /\ UNCHANGED <<present, manifest, selected, deletionStarted>>

EagerCleanup(part) == /\ EagerDelete
                       /\ writer = "refused"
                       /\ part \in present
                       /\ present' = present \ {part}
                       /\ deletionStarted' = TRUE
                       /\ UNCHANGED <<manifest, writer, selected>>

Crash == /\ (writer # "done" \/ selected)
         /\ writer' = "done"
         /\ selected' = FALSE
         /\ UNCHANGED <<present, manifest, deletionStarted>>

(* A durable retirement either supersedes a live pack or fences a stopped
   publisher's orphan. The grace period is abstracted by allowing selection
   immediately after retirement. *)
Retire == /\ (manifest = "live" \/ (manifest = "absent" /\ present # {} /\ writer = "done"))
          /\ manifest' = "retired"
          /\ UNCHANGED <<present, writer, selected, deletionStarted>>

Select == /\ manifest = "retired" /\ ~selected
          /\ selected' = TRUE
          /\ UNCHANGED <<present, manifest, writer, deletionStarted>>

Delete(part) == /\ selected
                 /\ part \in Parts
                 /\ present' = present \ {part}
                 /\ deletionStarted' = TRUE
                 /\ UNCHANGED <<manifest, writer, selected>>

Finish == /\ selected
           /\ (present = {} \/ (ForgetRetirementEarly /\ deletionStarted))
           /\ manifest' = "collected"
           /\ selected' = FALSE
           /\ UNCHANGED <<present, writer, deletionStarted>>

Next == \/ \E part \in Parts : (Put(part) \/ EagerCleanup(part) \/ Delete(part))
        \/ Publish(TRUE) \/ Publish(FALSE) \/ Retry \/ Crash \/ Retire \/ Select \/ Finish
Spec == Init /\ [][Next]_vars

ManifestArtifactsExist == manifest = "live" => present = Parts
PartialDeletionHasRecoveryRecord == (deletionStarted /\ present # {}) => manifest = "retired"
=============================================================================
