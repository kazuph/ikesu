import Std

namespace IkesuLayout

inductive Dir
  | vertical | horizontal
  deriving BEq, DecidableEq

inductive Nav
  | left | right | up | down
  deriving BEq

inductive Tree (ρ : Type)
  | leaf (id : Nat)
  | split (dir : Dir) (ratio : ρ) (first second : Tree ρ)

structure Layout (ρ : Type) where
  root : Tree ρ
  focus : Nat
  order : List Nat

structure Rect where
  x : Int
  y : Int
  w : Nat
  h : Nat

structure RatioOps (ρ : Type) where
  clamp : ρ → ρ
  half : ρ
  frac : Nat → Nat → ρ
  add : ρ → ρ → ρ
  eq : ρ → ρ → Bool
  cut : Nat → ρ → Nat

@[simp] def Tree.leaves : Tree ρ → List Nat
  | .leaf id => [id]
  | .split _ _ a b => a.leaves ++ b.leaves

@[simp] def Tree.firstLeaf : Tree ρ → Nat
  | .leaf id => id
  | .split _ _ a _ => a.firstLeaf

def new (id : Nat) : Layout ρ := ⟨.leaf id, id, [id]⟩

-- Keep the first occurrence of each ID.
def unique : List Nat → List Nat
  | [] => []
  | id :: rest => id :: (unique rest).filter (· != id)

def sanitizeOrder (leaves order : List Nat) : List Nat :=
  unique ((order.filter fun id => leaves.contains id) ++ leaves)

def restore (root : Tree ρ) (focus : Nat) (order : List Nat) : Layout ρ :=
  ⟨root, if root.leaves.contains focus then focus else root.firstLeaf,
    sanitizeOrder root.leaves order⟩

def Rect.right (r : Rect) : Int := r.x + r.w
def Rect.bottom (r : Rect) : Int := r.y + r.h

def Rect.contains (r : Rect) (x y : Int) : Prop :=
  r.x ≤ x ∧ x < r.right ∧ r.y ≤ y ∧ y < r.bottom

instance (r : Rect) (x y : Int) : Decidable (r.contains x y) :=
  inferInstanceAs (Decidable (_ ∧ _ ∧ _ ∧ _))

def Rect.inside (r area : Rect) : Prop :=
  area.x ≤ r.x ∧ r.right ≤ area.right ∧ area.y ≤ r.y ∧ r.bottom ≤ area.bottom

instance (r area : Rect) : Decidable (r.inside area) :=
  inferInstanceAs (Decidable (_ ∧ _ ∧ _ ∧ _))

def Rect.overlaps (r s : Rect) : Prop :=
  r.w > 0 ∧ r.h > 0 ∧ s.w > 0 ∧ s.h > 0 ∧
  r.x < s.right ∧ s.x < r.right ∧ r.y < s.bottom ∧ s.y < r.bottom

instance (r s : Rect) : Decidable (r.overlaps s) :=
  inferInstanceAs (Decidable (_ ∧ _ ∧ _ ∧ _ ∧ _ ∧ _ ∧ _ ∧ _))

def splitRect (ops : RatioOps ρ) (area : Rect) (dir : Dir) (ratio : ρ) : Rect × Rect :=
  match dir with
  | .vertical =>
    let w := min (ops.cut area.w ratio) area.w
    (⟨area.x, area.y, w, area.h⟩, ⟨area.x + w, area.y, area.w - w, area.h⟩)
  | .horizontal =>
    let h := min (ops.cut area.h ratio) area.h
    (⟨area.x, area.y, area.w, h⟩, ⟨area.x, area.y + h, area.w, area.h - h⟩)

structure Pane where
  id : Nat
  rect : Rect

def panes (ops : RatioOps ρ) : Tree ρ → Rect → List Pane
  | .leaf id, area => [⟨id, area⟩]
  | .split dir ratio a b, area =>
    let (first, second) := splitRect ops area dir ratio
    panes ops a first ++ panes ops b second

def wfBool (l : Layout ρ) : Bool :=
  decide l.root.leaves.Nodup && l.root.leaves.contains l.focus &&
    decide l.order.Nodup && l.order.all l.root.leaves.contains &&
    l.root.leaves.all l.order.contains

def tileBool (ps : List Pane) (area : Rect) : Bool :=
  ps.all (fun p => decide (p.rect.inside area)) &&
    ps.all (fun p => ps.all (fun q => p.id == q.id || !(decide (p.rect.overlaps q.rect)))) &&
    decide ((ps.map (fun p => p.rect.w * p.rect.h)).sum = area.w * area.h)

end IkesuLayout
