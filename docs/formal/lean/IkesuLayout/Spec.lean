import IkesuLayout.Model

namespace IkesuLayout

structure WF (l : Layout ρ) : Prop where
  nodup : l.root.leaves.Nodup
  focus_mem : l.focus ∈ l.root.leaves
  order_nodup : l.order.Nodup
  order_mem : ∀ id, id ∈ l.order ↔ id ∈ l.root.leaves

namespace Spec

def NewWF : Prop := ∀ (ρ : Type) (id : Nat), WF (new (ρ := ρ) id)

def RestoreWF : Prop := ∀ (ρ : Type) (root : Tree ρ) focus order,
  root.leaves.Nodup → WF (restore root focus order)

-- The transition invariant describes live layouts. The final RemoveLeaf
-- may empty the Go tree as its owning tab dissolves, outside this domain.
def StepWF : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ) (op : Op ρ),
  WF l → op.Admissible l → WF (step ops op l)

def RunWF : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ) (actions : List (Op ρ)),
  WF l → admissibleRun ops l actions → WF (run ops l actions)

def AdmissibleStepExists : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ),
  WF l → ∃ fresh : Nat,
    let op := Op.splitFocused (ρ := ρ) .vertical fresh
    let next := step ops op l
    op.Admissible l ∧ (stepResult ops op l).2 = true ∧ WF next ∧
      next.root.leaves.Perm (l.root.leaves ++ [fresh]) ∧ next.focus = fresh

def WfBoolIff : Prop := ∀ (ρ : Type) (l : Layout ρ), wfBool l = true ↔ WF l

-- Width or height zero is allowed. An ID remains in the result even if its
-- rectangle has no visible terminal cells.
def PanesIds : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (t : Tree ρ) area,
  (panes ops t area).map Pane.id = t.leaves

def PanesInside : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (t : Tree ρ) area p,
  p ∈ panes ops t area → p.rect.inside area

-- Count list entries, so two identical panes would also be an overlap.
def Tiles (ps : List Pane) (area : Rect) : Prop := ∀ x y, area.contains x y →
  (ps.filter fun p => decide (p.rect.contains x y)).length = 1

def PanesTile : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (t : Tree ρ) area,
  Tiles (panes ops t area) area

def TileBoolIff : Prop := ∀ ps area, tileBool ps area = true ↔ Tiles ps area

def FocusedUnique : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ) area,
  WF l → ((panes ops l.root area).filter fun p => p.id == l.focus).length = 1

-- Functional correctness, beyond well-formedness.

-- Rotate moves every pane one place along the traversal order.
def RotateLeaves : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ) (forward : Bool),
  (step ops (.rotate forward) l).root.leaves = rotateIds forward l.root.leaves

-- Rotating back undoes a rotation exactly (shape, ratios and ids).
def RotateInverse : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ) (forward : Bool),
  (step ops (.rotate (!forward)) (step ops (.rotate forward) l)).root = l.root

-- Swapping the same two panes twice restores the tree.
def SwapInvolution : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ) (a b : Nat),
  (step ops (.swapLeaves a b) (step ops (.swapLeaves a b) l)).root = l.root

-- Equalize and SetRatioAt change ratios only: the pane sequence is unchanged.
def RatioOnlyKeepsLeaves : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ) path ratio,
  (step ops .equalize l).root.leaves = l.root.leaves ∧
  (step ops (.setRatioAt path ratio) l).root.leaves = l.root.leaves

end Spec
end IkesuLayout
