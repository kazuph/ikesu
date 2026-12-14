import Init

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

def xEdges (ps : List Pane) : List Int :=
  ps.flatMap fun p => [p.rect.x, p.rect.right]

def yEdges (ps : List Pane) : List Int :=
  ps.flatMap fun p => [p.rect.y, p.rect.bottom]

def axisSamples (lo hi : Int) (edges : List Int) : List Int :=
  (lo :: edges).eraseDups.filter fun x => decide (lo ≤ x ∧ x < hi)

-- A pane's cell membership only changes at one of its rectangle edges.
-- Check the cell at the low corner of each region of constant membership.
def tileBool (ps : List Pane) (area : Rect) : Bool :=
  (axisSamples area.x area.right (xEdges ps)).all fun x =>
    (axisSamples area.y area.bottom (yEdges ps)).all fun y =>
      decide (ps.countP (fun p => decide (p.rect.contains x y)) = 1)

inductive Op (ρ : Type)
  | splitAt (target : Nat) (dir : Dir) (newPane : Nat) (ratio : ρ) (focus : Bool)
  | close (pane : Nat)
  | focus (pane : Nat)
  | cycle (next : Bool)
  | focusDir (dir : Nav) (area : Rect)
  | swapLeaves (a b : Nat)
  | rotate (forward : Bool)
  | equalize
  | moveToSide (pane : Nat) (side : Nav)
  | resizeDir (pane : Nat) (dir : Nav) (delta : ρ)
  | cyclePresets
  | splitImplicit (dir : Dir) (newPane : Nat) (ratio : ρ) (focus : Bool)
  | removeLeaf (pane : Nat)
  | splitFocused (dir : Dir) (newPane : Nat)
  | setRatioAt (path : List Bool) (ratio : ρ)
  | setOrder (ids : List Nat)

def Tree.splitAt (target : Nat) (dir : Dir) (newPane : Nat) (ratio : ρ) :
    Tree ρ → Tree ρ
  | .leaf id =>
    if id == target then .split dir ratio (.leaf id) (.leaf newPane) else .leaf id
  | .split d r a b => .split d r (a.splitAt target dir newPane ratio)
      (b.splitAt target dir newPane ratio)

-- The outside Option marks a miss. The inside Option marks a removed root.
-- The final field records the sibling's first leaf when there is a sibling.
def Tree.remove (pane : Nat) : Tree ρ → Option (Option (Tree ρ) × Option Nat)
  | .leaf id => if id == pane then some (none, none) else none
  | .split dir ratio a b =>
    match a.remove pane with
    | some (none, _) => some (some b, some b.firstLeaf)
    | some (some a', sibling) => some (some (.split dir ratio a' b), sibling)
    | none =>
      match b.remove pane with
      | some (none, _) => some (some a, some a.firstLeaf)
      | some (some b', sibling) => some (some (.split dir ratio a b'), sibling)
      | none => none

def insertAfter (target newPane : Nat) (order : List Nat) : List Nat :=
  match order with
  | [] => [newPane]
  | id :: rest => if id == target then id :: newPane :: rest
      else id :: insertAfter target newPane rest

def splitLayout (ops : RatioOps ρ) (l : Layout ρ) (target : Nat) (dir : Dir) (newPane : Nat)
    (ratio : ρ) (focus append : Bool) : Layout ρ × Bool :=
  if l.root.leaves.contains target then
    (⟨l.root.splitAt target dir newPane (ops.clamp ratio),
      if focus then newPane else l.focus,
      if append then l.order ++ [newPane] else insertAfter target newPane l.order⟩, true)
  else (l, false)

def closeLayout (l : Layout ρ) (pane : Nat) (close : Bool) : Layout ρ × Bool :=
  match l.root.remove pane with
  | some (some root, sibling) =>
    let order := l.order.filter (· != pane)
    let focus :=
      if l.focus == pane || !root.leaves.contains l.focus then
        if close then order[l.order.idxOf pane]?.getD (order.getLast?.getD l.focus)
        else sibling.getD l.focus
      else l.focus
    (⟨root, focus, order⟩, true)
  | _ => (l, false)

def cycleLayout (l : Layout ρ) (next : Bool) : Layout ρ :=
  let ids := sanitizeOrder l.root.leaves l.order
  let current := ids.idxOf l.focus
  let index := if current >= ids.length then 0
    else if next then (current + 1) % ids.length else (current + ids.length - 1) % ids.length
  { l with focus := ids[index]?.getD l.focus }

def Nav.axis : Nav → Dir
  | .left | .right => .vertical
  | .up | .down => .horizontal

def Nav.first : Nav → Bool
  | .left | .up => true
  | .right | .down => false

def adjacent (dir : Nav) (origin to : Rect) : Bool :=
  let overlaps (a b c d : Int) := a < d && c < b
  match dir with
  | .left => to.right == origin.x && overlaps to.y to.bottom origin.y origin.bottom
  | .right => origin.right == to.x && overlaps to.y to.bottom origin.y origin.bottom
  | .up => to.bottom == origin.y && overlaps to.x to.right origin.x origin.right
  | .down => origin.bottom == to.y && overlaps to.x to.right origin.x origin.right

-- Twice the center coordinates gives four times the squared distance.
def distance (a b : Rect) : Int :=
  let dx := (2 * a.x + a.w) - (2 * b.x + b.w)
  let dy := (2 * a.y + a.h) - (2 * b.y + b.h)
  dx * dx + dy * dy

def nearer (dir : Nav) (focus : Nat) (origin : Rect) (best : Option Pane) (p : Pane) :
    Option Pane :=
  if p.id != focus && adjacent dir origin p.rect &&
    (best.all fun b => distance p.rect origin < distance b.rect origin)
  then some p else best

def focusDirLayout (ops : RatioOps ρ) (l : Layout ρ) (dir : Nav) (area : Rect) : Layout ρ :=
  let ps := panes ops l.root area
  let origin := ((ps.find? (·.id == l.focus)).map Pane.rect).getD ⟨0, 0, 0, 0⟩
  let best := ps.foldl (nearer dir l.focus origin) none
  { l with focus := (best.map Pane.id).getD l.focus }

def Tree.mapIds (f : Nat → Nat) : Tree ρ → Tree ρ
  | .leaf id => .leaf (f id)
  | .split dir r a b => .split dir r (a.mapIds f) (b.mapIds f)

def swapId (a b id : Nat) : Nat := if id == a then b else if id == b then a else id

def Tree.fill (ids : List Nat) : Tree ρ → Tree ρ
  | .leaf id => .leaf (ids.headD id)
  | .split d r a b =>
    let n := a.leaves.length
    .split d r (a.fill (ids.take n)) (b.fill (ids.drop n))

def rotateIds (forward : Bool) (ids : List Nat) : List Nat :=
  match ids with
  | [] => []
  | a :: rest =>
    if forward then rest.getLastD a :: ids.dropLast else rest ++ [a]

def Tree.equalize (ops : RatioOps ρ) : Tree ρ → Tree ρ
  | .leaf id => .leaf id
  | .split d _ a b => .split d
      (ops.clamp (ops.frac a.leaves.length (a.leaves.length + b.leaves.length)))
      (a.equalize ops) (b.equalize ops)

def moveLayout (ops : RatioOps ρ) (l : Layout ρ) (pane : Nat) (side : Nav) :
    Layout ρ × Bool :=
  match l.root.remove pane with
  | some (some rest, _) =>
    let n := l.root.leaves.length
    let root := if side.first then
        Tree.split side.axis (ops.clamp (ops.frac 1 n)) (.leaf pane) rest
      else Tree.split side.axis (ops.clamp (ops.frac (n - 1) n)) rest (.leaf pane)
    (⟨root, pane, sanitizeOrder root.leaves root.leaves⟩, true)
  | _ => (l, false)

def Tree.editRatio (update : ρ → Option ρ) : Tree ρ → List Bool → Tree ρ × Bool
  | .leaf id, _ => (.leaf id, false)
  | .split dir ratio a b, [] =>
    match update ratio with
    | none => (.split dir ratio a b, false)
    | some ratio' => (.split dir ratio' a b, true)
  | .split dir ratio a b, false :: path =>
    let (a', ok) := a.editRatio update path
    (.split dir ratio a' b, ok)
  | .split dir ratio a b, true :: path =>
    let (b', ok) := b.editRatio update path
    (.split dir ratio a b', ok)

def Tree.resizePath (pane : Nat) (axis : Dir) : Tree ρ → Option (List Bool)
  | .leaf _ => none
  | .split dir _ a b =>
    let here := if dir == axis then some [] else none
    if a.leaves.contains pane then
      (a.resizePath pane axis |>.map (false :: ·)).or here
    else if b.leaves.contains pane then
      (b.resizePath pane axis |>.map (true :: ·)).or here
    else none

def resizeLayout (ops : RatioOps ρ) (l : Layout ρ) (pane : Nat) (dir : Nav) (delta : ρ) :
    Layout ρ × Bool :=
  match l.root.resizePath pane dir.axis with
  | none => (l, false)
  | some path =>
    let (root, ok) := l.root.editRatio (fun r =>
      let updated := ops.clamp (ops.add r delta)
      if ops.eq updated r then none else some updated) path
    ({ l with root }, ok)

def chain (ops : RatioOps ρ) (dir : Dir) (head : Nat) : List Nat → Tree ρ
  | [] => .leaf head
  | next :: rest =>
    .split dir (ops.clamp (ops.frac 1 (rest.length + 2))) (.leaf head) (chain ops dir next rest)

def grid (ops : RatioOps ρ) (head : Nat) (rest : List Nat) : Tree ρ :=
  let topRest := rest.length / 2
  match rest.drop topRest with
  | [] => chain ops .vertical head rest
  | bottom :: tail =>
    .split .horizontal (ops.clamp ops.half)
      (chain ops .vertical head (rest.take topRest)) (chain ops .vertical bottom tail)

def presets (ops : RatioOps ρ) (a b : Nat) (rest : List Nat) : List (Tree ρ) :=
  let half := ops.clamp ops.half
  [chain ops .vertical a (b :: rest),
   chain ops .horizontal a (b :: rest),
   grid ops a (b :: rest),
   .split .vertical half (.leaf a) (grid ops b rest),
   .split .vertical half (grid ops b rest) (.leaf a),
   .split .horizontal half (.leaf a) (chain ops .vertical b rest),
   .split .horizontal half (chain ops .vertical b rest) (.leaf a)]

def Tree.sameShape : Tree ρ → Tree ρ → Bool
  | .leaf a, .leaf b => a == b
  | .split d _ a b, .split e _ c f => d == e && a.sameShape c && b.sameShape f
  | _, _ => false

def presetRoot (ops : RatioOps ρ) (root : Tree ρ) (ids : List Nat) : Tree ρ :=
  match ids with
  | [a, b] =>
    let dir := match root with
      | .split .vertical ratio _ _ => if ops.eq ratio ops.half then .horizontal else .vertical
      | _ => .vertical
    .split dir (ops.clamp ops.half) (.leaf a) (.leaf b)
  | a :: b :: c :: rest =>
    let choices := presets ops a b (c :: rest)
    let current := choices.findIdx root.sameShape
    let next := if current < choices.length then (current + 1) % choices.length else 0
    choices[next]?.getD root
  | _ => root

def stepResult (ops : RatioOps ρ) (op : Op ρ) (l : Layout ρ) :
    Layout ρ × Bool :=
  match op with
  | .splitAt target dir id ratio focus => splitLayout ops l target dir id ratio focus false
  | .close pane => closeLayout l pane true
  | .focus pane => (if l.root.leaves.contains pane then { l with focus := pane } else l, true)
  | .cycle next => (cycleLayout l next, true)
  | .focusDir dir area => (focusDirLayout ops l dir area, true)
  | .swapLeaves a b =>
    if a != b && l.root.leaves.contains a && l.root.leaves.contains b then
      ({ l with root := l.root.mapIds (swapId a b) }, true)
    else (l, false)
  | .rotate forward => ({ l with root := l.root.fill (rotateIds forward l.root.leaves) }, true)
  | .equalize => ({ l with root := l.root.equalize ops }, true)
  | .moveToSide pane side => moveLayout ops l pane side
  | .resizeDir pane dir delta => resizeLayout ops l pane dir delta
  | .cyclePresets =>
    let ids := sanitizeOrder l.root.leaves l.order
    ({ l with root := presetRoot ops l.root ids }, true)
  | .splitImplicit dir id ratio focus =>
    match (sanitizeOrder l.root.leaves l.order).getLast? with
    | none => (l, false)
    | some target => splitLayout ops l target dir id ratio focus true
  | .removeLeaf pane => closeLayout l pane false
  | .splitFocused dir id => splitLayout ops l l.focus dir id ops.half true false
  | .setRatioAt path ratio =>
    let (root, ok) := l.root.editRatio (fun _ => some (ops.clamp ratio)) path
    ({ l with root }, ok)
  | .setOrder ids => ({ l with order := sanitizeOrder l.root.leaves ids }, true)

def step (ops : RatioOps ρ) (op : Op ρ) (l : Layout ρ) : Layout ρ :=
  (stepResult ops op l).1

def Op.Admissible (op : Op ρ) (l : Layout ρ) : Prop :=
  match op with
  | .splitAt _ _ id _ _ | .splitImplicit _ id _ _ | .splitFocused _ id =>
    id ∉ l.root.leaves
  | .removeLeaf _ => 2 ≤ l.root.leaves.length
  | _ => True

def run (ops : RatioOps ρ) (l : Layout ρ) (actions : List (Op ρ)) : Layout ρ :=
  actions.foldl (fun state op => step ops op state) l

def admissibleRun (ops : RatioOps ρ) (l : Layout ρ) : List (Op ρ) → Prop
  | [] => True
  | op :: rest => op.Admissible l ∧ admissibleRun ops (step ops op l) rest

end IkesuLayout
