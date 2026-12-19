import StorageSafety

-- Keep the required statements independent of their implementations so a
-- proof cannot pass the audit by changing a theorem to an easier claim.
example (state : StorageSafety.State) (events : List StorageSafety.Event)
    (accepted : StorageSafety.verify state events = .ok ()) :
    StorageSafety.IntactPrefixes state events :=
  StorageSafety.verifySound state events accepted

example (sequence observed current : Nat) (eligible : sequence ≤ observed)
    (later : observed ≤ current) : sequence ≠ current + 1 :=
  StorageSafety.selectedSnapshotCannotPublish sequence observed current eligible later

open Lean Elab Command in
-- Import the completed module so declarations after its last theorem are
-- checked too. collectAxioms follows proof and definition dependencies.
run_cmd do
  let env ← getEnv
  let some proofModule := env.getModuleIdx? `StorageSafety
    | throwError "StorageSafety is missing"
  let allowed := [`propext, `Quot.sound]
  for expected in [`StorageSafety.verifySound, `StorageSafety.selectedSnapshotCannotPublish] do
    match env.find? expected with
    | some (.thmInfo _) => pure ()
    | _ => throwError "Required storage theorem is missing: {expected}"
  for (name, info) in env.constants do
    if env.getModuleIdxFor? name == some proofModule then
      match info with
      | .axiomInfo _ => throwError "Storage proofs declare an axiom: {name}"
      | .thmInfo _ =>
        let axioms ← collectAxioms name
        for dependency in axioms do
          unless allowed.contains dependency do
            throwError "{name} uses unauthorized axiom {dependency}"
        logInfo m!"{name} depends on {axioms}"
      | _ => pure ()
