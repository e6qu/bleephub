import Std
import Lean

namespace StorageSafety

/-- An operation observed after the bucket applied it. Manifest publication
changes the keys a cold reader needs. Physical puts and deletes change which
keys exist independently of that publication. -/
inductive Event where
  | put (key : String)
  | publish (required : List String)
  | delete (key : String)

structure State where
  present : List String := []
  required : List String := []

def apply (state : State) : Event → State
  | .put key => { state with present := key :: state.present }
  | .publish keys => { state with required := keys }
  | .delete key => { state with present := state.present.filter (· != key) }

/-- The requirement is stated separately from the executable replay. The
transition function accepts deleting any key so it can represent faulty Go. -/
def Intact (state : State) : Prop :=
  ∀ key ∈ state.required, key ∈ state.present

def missingArtifact (state : State) : Option String :=
  state.required.find? (fun key => !state.present.contains key)

theorem noMissingArtifact (state : State) :
    missingArtifact state = none ↔ Intact state := by
  simp [missingArtifact, List.find?_eq_none, Intact]

/-- Every prefix is checked, including the initial state and the state directly
after a bad delete that a later PUT could otherwise hide. -/
def verify (state : State) (events : List Event) : Except String Unit :=
  match missingArtifact state with
  | some key => .error s!"published artifact missing: {key}"
  | none =>
    match events with
    | [] => .ok ()
    | event :: rest => verify (apply state event) rest

def IntactPrefixes (state : State) : List Event → Prop
  | [] => Intact state
  | event :: rest => Intact state ∧ IntactPrefixes (apply state event) rest

theorem verifySound (state : State) (events : List Event)
    (accepted : verify state events = .ok ()) : IntactPrefixes state events := by
  induction events generalizing state with
  | nil =>
    cases found : missingArtifact state with
    | none => exact (noMissingArtifact _).mp found
    | some key => simp [verify, found] at accepted
  | cons event rest ih =>
    cases found : missingArtifact state with
    | none =>
      exact ⟨(noMissingArtifact _).mp found, ih _ (by simpa [verify, found] using accepted)⟩
    | some key => simp [verify, found] at accepted

/-- The selected snapshot was eligible at the manifest sequence the sweeper
read. Future writes in the same generation use increasing sequences. -/
theorem selectedSnapshotCannotPublish (keySequence observed current : Nat)
    (eligible : keySequence ≤ observed) (later : observed ≤ current) :
    keySequence ≠ current + 1 := by
  omega

-- Positive and negative controls for the same executable that reads Go traces.
#guard (verify {} [.put "p.pack", .put "p.sidecar", .publish ["p.pack", "p.sidecar"]]).isOk
#guard !(verify { required := ["p"] } []).isOk
#guard !(verify { required := ["p"] } [.put "p"]).isOk
#guard !(verify {} [.put "p.pack", .publish ["p.pack", "p.sidecar"]]).isOk
#guard !(verify {} [.put "p", .publish ["p"], .delete "p", .put "p"]).isOk
#guard (verify {} [.put "p", .publish ["p"], .publish [], .delete "p", .delete "p"]).isOk

open Lean in
/-- Each publication comes from the actual manifest bytes submitted to the
bucket. The trace adapter supplies whole bucket keys relative to one repo. -/
def traceEvent (json : Json) : Except String Event := do
  let operation ← json.getObjValAs? String "operation"
  let key ← json.getObjValAs? String "key"
  match operation, key with
  | "put", "manifest" =>
    let manifest ← json.getObjVal? "manifest"
    let packs ← manifest.getObjValAs? (List Json) "packs"
    let refs ← manifest.getObjVal? "refs"
    let _ ← refs.getObj?
    let snapshot ← match refs.getObjVal? "snapshot" with
      | .ok value => some <$> fromJson? value
      | .error _ => pure none
    let packs ← packs.flatMapM fun entry => do
      let name ← entry.getObjValAs? String "name"
      pure [s!"objects/pack/{name}.pack", s!"objects/pack/{name}.sidecar"]
    pure (.publish (snapshot.toList ++ packs))
  | "put", _ => pure (.put key)
  | "delete", "manifest" => pure (.publish [])
  | "delete", _ => pure (.delete key)
  | _, _ => .error s!"unknown storage operation: {operation}"

def verifyTrace (contents : String) : Except String Unit := do
  let json ← Lean.Json.parse contents
  let events ← json.getArr?
  if events.isEmpty then
    throw "empty storage trace"
  let events ← events.toList.mapM traceEvent
  if !(events.any fun event => match event with
      | .publish keys => !keys.isEmpty
      | _ => false) then
    throw "recovery trace contains no publication of artifacts"
  if !(events.any fun event => match event with
      | .delete _ => true
      | _ => false) then
    throw "recovery trace contains no artifact deletion"
  verify {} events

private def traceRejectedWith (contents expected : String) : Bool :=
  match verifyTrace contents with
  | .error message => message == expected
  | .ok () => false

-- Exercise the decoding and manifest projection as well as the replay.
#guard (verifyTrace r#"[{"operation":"put","key":"s"},{"operation":"put","key":"manifest","manifest":{"packs":[],"refs":{"snapshot":"s"}}},{"operation":"delete","key":"old"}]"#).isOk
#guard traceRejectedWith r#"[{"operation":"put","key":"manifest","manifest":{"packs":[{"name":"p"}],"refs":{}}},{"operation":"delete","key":"old"}]"# "published artifact missing: objects/pack/p.pack"
#guard traceRejectedWith r#"[{"operation":"put","key":"manifest","manifest":{"packs":[],"refs":{"snapshot":"s"}}},{"operation":"delete","key":"old"}]"# "published artifact missing: s"
#guard traceRejectedWith r#"[{"operation":"put","key":"s"},{"operation":"delete","key":"s"}]"# "recovery trace contains no publication of artifacts"
#guard traceRejectedWith r#"[{"operation":"put","key":"s"},{"operation":"put","key":"manifest","manifest":{"packs":[],"refs":{"snapshot":"s"}}}]"# "recovery trace contains no artifact deletion"

end StorageSafety

def main (args : List String) : IO UInt32 := do
  let [path] := args
    | throw (IO.userError "pass the path to the Gitstore recovery trace")
  let contents ← IO.FS.readFile path
  match StorageSafety.verifyTrace contents with
  | .ok () =>
    IO.println "Gitstore recovery trace passed (every published artifact exists)"
    pure 0
  | .error message =>
    IO.eprintln message
    pure 1
