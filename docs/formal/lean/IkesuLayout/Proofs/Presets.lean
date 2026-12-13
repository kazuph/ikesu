import IkesuLayout.Proofs.Reorder

namespace IkesuLayout

private theorem leaves_chain (ops : RatioOps ρ) (dir : Dir) (head : Nat) (rest : List Nat) :
    (chain ops dir head rest).leaves = head :: rest := by
  induction rest generalizing head with
  | nil => rfl
  | cons next rest ih => simp [chain, ih]

private theorem leaves_grid (ops : RatioOps ρ) (head : Nat) (rest : List Nat) :
    (grid ops head rest).leaves = head :: rest := by
  unfold grid
  dsimp only
  split
  · exact leaves_chain _ _ _ _
  · rename_i b tail h
    have hd := List.take_append_drop (i := rest.length / 2) (l := rest)
    rw [h] at hd
    simp only [Tree.leaves, leaves_chain, List.cons_append, hd]

private theorem leaves_presets (ops : RatioOps ρ) (a b : Nat) (rest : List Nat)
    (t : Tree ρ) (hm : t ∈ presets ops a b rest) : t.leaves.Perm (a :: b :: rest) := by
  simp only [presets, List.mem_cons, List.not_mem_nil, or_false] at hm
  rcases hm with rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · rw [leaves_chain]
  · rw [leaves_chain]
  · rw [leaves_grid]
  · simp [leaves_grid]
  · simpa [leaves_grid] using List.perm_append_singleton a (b :: rest)
  · simp [leaves_chain]
  · simpa [leaves_chain] using List.perm_append_singleton a (b :: rest)

private theorem presetRoot_spec (ops : RatioOps ρ) (root : Tree ρ) (ids : List Nat) :
    presetRoot ops root ids = root ∨ (presetRoot ops root ids).leaves.Perm ids := by
  unfold presetRoot
  split
  · exact Or.inr (List.Perm.refl _)
  · rename_i a b c rest
    let choices := presets ops a b (c :: rest)
    let current := choices.findIdx root.sameShape
    let next := if current < choices.length then (current + 1) % choices.length else 0
    change choices[next]?.getD root = root ∨ (choices[next]?.getD root).leaves.Perm (a :: b :: c :: rest)
    cases h : choices[next]? with
    | none => exact Or.inl rfl
    | some t => exact Or.inr (leaves_presets _ _ _ _ _ (List.mem_of_getElem? h))
  · exact Or.inl rfl

theorem presets_wf (ops : RatioOps ρ) {l : Layout ρ} (hw : WF l) :
    WF { l with root := presetRoot ops l.root (sanitizeOrder l.root.leaves l.order) } := by
  rcases presetRoot_spec ops l.root (sanitizeOrder l.root.leaves l.order) with h | h
  · apply hw.withRoot
    rw [h]
  · have hmem (id : Nat) :
        id ∈ (presetRoot ops l.root (sanitizeOrder l.root.leaves l.order)).leaves ↔
        id ∈ l.root.leaves :=
      h.mem_iff.trans (sanitizeOrder_mem _ _ _)
    exact ⟨h.symm.nodup (unique_nodup _), (hmem _).mpr hw.focus_mem, hw.order_nodup,
      fun id => (hw.order_mem id).trans (hmem id).symm⟩

end IkesuLayout
