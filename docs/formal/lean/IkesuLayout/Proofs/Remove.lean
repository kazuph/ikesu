import IkesuLayout.Proofs.Reorder

namespace IkesuLayout

private theorem mem_kept (ids : List Nat) (pane id : Nat) :
    id ∈ ids.filter (· != pane) ↔ id ∈ ids ∧ id ≠ pane := by
  simp

private theorem filter_miss {ids : List Nat} {pane : Nat} (hm : pane ∉ ids) :
    ids.filter (· != pane) = ids :=
  List.filter_eq_self.mpr fun id h => by
    simpa using (fun (e : id = pane) => hm (e ▸ h))

private def Removal (pane : Nat) (t : Tree ρ) :
    Option (Option (Tree ρ) × Option Nat) → Prop
  | none => pane ∉ t.leaves
  | some (none, _) => t.leaves = [pane]
  | some (some root, sibling) =>
    pane ∈ t.leaves ∧ root.leaves = t.leaves.filter (· != pane) ∧
      ∃ id, sibling = some id ∧ id ∈ root.leaves

private theorem remove_sound (pane : Nat) (t : Tree ρ) (hn : t.leaves.Nodup) :
    Removal pane t (t.remove pane) := by
  induction t with
  | leaf id =>
    by_cases e : id = pane <;> simp [Tree.remove, Removal, e, Ne.symm]
  | split d r a b ha hb =>
    have ⟨hna, hnb, disjoint⟩ := List.nodup_append.mp hn
    have noB (h : pane ∈ a.leaves) : pane ∉ b.leaves :=
      fun h' => disjoint pane h pane h' rfl
    have noA (h : pane ∈ b.leaves) : pane ∉ a.leaves :=
      fun h' => disjoint pane h' pane h rfl
    have hA := ha hna
    have hB := hb hnb
    cases ea : a.remove pane with
    | none =>
      rw [ea] at hA
      change pane ∉ a.leaves at hA
      cases eb : b.remove pane with
      | none =>
        rw [eb] at hB
        change pane ∉ b.leaves at hB
        simp [Tree.remove, ea, eb, Removal, hA, hB]
      | some br =>
        obtain ⟨root, sib⟩ := br
        rw [eb] at hB
        cases root with
        | none =>
          change b.leaves = [pane] at hB
          simp [Tree.remove, ea, eb, Removal, hB, filter_miss hA, a.firstLeaf_mem]
        | some b' =>
          obtain ⟨hm, hfilter, id, hsib, hmid⟩ := hB
          simp [Tree.remove, ea, eb, Removal, hm, hfilter, filter_miss (noA hm),
            hsib]
          exact Or.inr ((mem_kept _ _ _).mp (hfilter ▸ hmid))
    | some ar =>
      obtain ⟨root, sib⟩ := ar
      rw [ea] at hA
      cases root with
      | none =>
        change a.leaves = [pane] at hA
        have hm : pane ∈ a.leaves := by simp [hA]
        simp [Tree.remove, ea, Removal, hA, filter_miss (noB hm), b.firstLeaf_mem]
      | some a' =>
        obtain ⟨hm, hfilter, id, hsib, hmid⟩ := hA
        simp [Tree.remove, ea, Removal, hm, hfilter, filter_miss (noB hm), hsib]
        exact Or.inl ((mem_kept _ _ _).mp (hfilter ▸ hmid))

private theorem getD_member {xs : List Nat} (hne : xs ≠ []) (index fallback : Nat) :
    xs[index]?.getD (xs.getLast?.getD fallback) ∈ xs := by
  cases h : xs[index]? with
  | some id => exact List.mem_of_getElem? h
  | none =>
    simp only [Option.getD_none]
    cases hl : xs.getLast? with
    | none => exact False.elim (hne (List.getLast?_eq_none_iff.mp hl))
    | some id => exact List.mem_of_getLast? hl

theorem close_wf {l : Layout ρ} (hw : WF l) (pane : Nat) (close : Bool) :
    WF (closeLayout l pane close).1 := by
  have hs := remove_sound pane l.root hw.nodup
  unfold closeLayout
  split
  next root sibling h =>
    rw [h] at hs
    obtain ⟨_, hfilter, id, hsib, hid⟩ := hs
    have horder (x : Nat) : x ∈ l.order.filter (· != pane) ↔ x ∈ root.leaves := by
      rw [hfilter, mem_kept, mem_kept, hw.order_mem]
    have hne : l.order.filter (· != pane) ≠ [] := by
      intro e
      have hm := (horder root.firstLeaf).mpr root.firstLeaf_mem
      simp [e] at hm
    refine ⟨hfilter ▸ hw.nodup.filter _, ?_, hw.order_nodup.filter _, horder⟩
    dsimp only
    split
    · cases close
      · simpa [hsib] using hid
      · exact (horder _).mp (getD_member hne _ _)
    · rename_i noChange
      simp only [Bool.or_eq_true, not_or] at noChange
      exact List.contains_iff_mem.mp (by simpa using noChange.2)
  next => exact hw

theorem move_wf (ops : RatioOps ρ) {l : Layout ρ} (hw : WF l) (pane : Nat) (side : Nav) :
    WF (moveLayout ops l pane side).1 := by
  have hs := remove_sound pane l.root hw.nodup
  unfold moveLayout
  split
  next rest sibling h =>
    rw [h] at hs
    obtain ⟨_, hfilter, _, _, _⟩ := hs
    have hrest : rest.leaves.Nodup := by
      rw [hfilter]
      exact hw.nodup.filter _
    have hnot : pane ∉ rest.leaves := by simp [hfilter]
    split
    · refine ⟨List.nodup_cons.mpr ⟨hnot, hrest⟩, by simp, unique_nodup _, sanitizeOrder_mem _ _⟩
    · refine ⟨(List.perm_append_singleton pane rest.leaves).symm.nodup
        (List.nodup_cons.mpr ⟨hnot, hrest⟩), by simp, unique_nodup _, sanitizeOrder_mem _ _⟩
  next => exact hw

end IkesuLayout
