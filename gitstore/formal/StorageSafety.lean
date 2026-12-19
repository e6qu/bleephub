import Std

namespace StorageSafety

/-- Each physical pack instance progresses through these phases at most once.
The epoch on an upload remains recorded after its tombstone is deleted. -/
inductive PackPhase where
  | unused | staged | live | retired | selected | deleted
  deriving DecidableEq

structure Pack where
  phase : PackPhase
  uploadedAt : Nat

def Pack.hasBytes (p : Pack) : Bool :=
  match p.phase with
  | .unused | .deleted => false
  | _ => true

inductive PackStep : Nat → Pack → Nat → Pack → Prop where
  | stage : PackStep e ⟨.unused, n⟩ e ⟨.staged, e⟩
  | publish : PackStep e ⟨.staged, e⟩ e ⟨.live, e⟩
  | retire : PackStep e ⟨.live, n⟩ e ⟨.retired, n⟩
  | fence : PackStep e ⟨.staged, n⟩ (e + 1) ⟨.retired, n⟩
  | select : PackStep e ⟨.retired, n⟩ e ⟨.selected, n⟩
  | delete : PackStep e ⟨.selected, n⟩ e ⟨.deleted, n⟩
  | delayedDelete : PackStep e ⟨.deleted, n⟩ e ⟨.deleted, n⟩
  | unrelatedFence : PackStep e p (e + 1) p

theorem livePackHasBytes (p : Pack) (h : p.phase = .live) : p.hasBytes = true := by
  simp [Pack.hasBytes, h]

theorem deleteRequiresSelection (step : PackStep e p e' q)
    (present : p.hasBytes = true) (missing : q.hasBytes = false) :
    p.phase = .selected := by
  cases step <;> simp_all [Pack.hasBytes]

theorem fenceCannotRestorePublication (step : PackStep e p e' q)
    (staged : p.phase = .staged) (obsolete : p.uploadedAt < e) :
    q.phase ≠ .live ∧ q.uploadedAt < e' := by
  cases step <;> simp_all <;> omega

inductive PackSteps : Nat → Pack → Nat → Pack → Prop where
  | refl : PackSteps e p e p
  | next : PackSteps e p f q → PackStep f q g r → PackSteps e p g r

theorem deletionIsPermanent (steps : PackSteps e p f q)
    (deleted : p.phase = .deleted) : q.phase = .deleted := by
  induction steps with
  | refl => exact deleted
  | next _ step ih =>
    cases step <;> simp_all

structure SnapshotKey where
  sequence : Nat
  nonce : Nat
  deriving DecidableEq

/-- A fold uploads its snapshot for the immediately following CAS sequence. -/
def canPublishSnapshot (key : SnapshotKey) (current : Nat) : Prop :=
  key.sequence = current + 1

def canCollectSnapshot (key : SnapshotKey) (active : Option SnapshotKey) (current : Nat) : Prop :=
  some key ≠ active ∧ key.sequence ≤ current

theorem selectedSnapshotCannotPublish (key : SnapshotKey) (active : Option SnapshotKey)
    (selected : canCollectSnapshot key active observed) (later : observed ≤ current) :
    ¬ canPublishSnapshot key current := by
  rcases selected with ⟨_, age⟩
  unfold canPublishSnapshot
  omega

structure ManifestVersion where
  generation : Nat
  sequence : Nat
  deriving DecidableEq

theorem replacedGenerationRejectsCAS (expected actual : ManifestVersion)
    (replaced : expected.generation ≠ actual.generation) :
    expected ≠ actual := by
  intro equal
  exact replaced (congrArg ManifestVersion.generation equal)

structure Costs where
  reads : Nat := 0
  heads : Nat := 0
  writes : Nat := 0
  copies : Nat := 0
  listings : Nat := 0
  deriving DecidableEq, Repr

/-- One successful grouped commit with a held manifest. A fold also writes
the immutable snapshot. The number of references does not enter the cost. -/
def warmRefCommit (_refCount : Nat) (fold : Bool) : Costs :=
  { writes := if fold then 2 else 1 }

theorem warmRefCommitBudget (refs : Nat) (fold : Bool) :
    (warmRefCommit refs fold).writes ≤ 2 ∧
    (warmRefCommit refs fold).reads = 0 ∧ (warmRefCommit refs fold).listings = 0 := by
  cases fold <;> simp [warmRefCommit]

/-- Each live pack copied carries one pack object and one sidecar. Optional
metadata attempts (config, index, shallow) are independent of pack count. -/
def repositoryCopy (packs : Nat) (snapshot : Bool) : Costs :=
  { reads := 1, heads := 1, writes := 1, copies := 2 * packs + (if snapshot then 1 else 0) + 3 }

theorem repositoryCopyBudget (packs : Nat) (snapshot : Bool) :
    (repositoryCopy packs snapshot).copies ≤ 2 * packs + 4 ∧
    (repositoryCopy packs snapshot).reads = 1 ∧ (repositoryCopy packs snapshot).heads = 1 ∧
    (repositoryCopy packs snapshot).listings = 0 := by
  cases snapshot <;> simp [repositoryCopy]

end StorageSafety
