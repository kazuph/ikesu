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

def WfBoolIff : Prop := ∀ (ρ : Type) (l : Layout ρ), wfBool l = true ↔ WF l

-- Width or height zero is allowed. An ID remains in the result even if its
-- rectangle has no visible terminal cells.
def PanesIds : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (t : Tree ρ) area,
  (panes ops t area).map Pane.id = t.leaves

def PanesInside : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (t : Tree ρ) area p,
  p ∈ panes ops t area → p.rect.inside area

-- Count list entries, so two identical panes would also be an overlap.
def PanesTile : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (t : Tree ρ) area x y,
  area.contains x y →
  ((panes ops t area).filter fun p => decide (p.rect.contains x y)).length = 1

def FocusedUnique : Prop := ∀ (ρ : Type) (ops : RatioOps ρ) (l : Layout ρ) area,
  WF l → ((panes ops l.root area).filter fun p => p.id == l.focus).length = 1

end Spec
end IkesuLayout
