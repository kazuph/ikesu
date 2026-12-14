import IkesuLayout.Proofs.Reorder

namespace IkesuLayout

private def splitIds (target fresh : Nat) (ids : List Nat) : List Nat :=
  ids.flatMap (fun id => if id == target then [id, fresh] else [id])

private theorem leaves_splitAt (t : Tree ρ) (target : Nat) (dir : Dir) (fresh : Nat) (ratio : ρ) :
    (t.splitAt target dir fresh ratio).leaves = splitIds target fresh t.leaves := by
  induction t with
  | leaf id => by_cases h : id = target <;> simp [Tree.splitAt, splitIds, h]
  | split d r a b ha hb => simp [Tree.splitAt, ha, hb, splitIds]

private theorem splitIds_miss (target fresh : Nat) (ids : List Nat) (hm : target ∉ ids) :
    splitIds target fresh ids = ids := by
  induction ids with
  | nil => rfl
  | cons id rest ih =>
    have h : id ≠ target := fun e => hm (e ▸ List.mem_cons_self)
    have hr := ih (fun e => hm (List.mem_cons_of_mem _ e))
    simp [splitIds] at hr
    simp [splitIds, h, hr]

private theorem splitIds_perm (target fresh : Nat) (ids : List Nat)
    (hn : ids.Nodup) (hm : target ∈ ids) : (splitIds target fresh ids).Perm (fresh :: ids) := by
  induction ids with
  | nil => simp at hm
  | cons id rest ih =>
    have ⟨hrest, hnrest⟩ := List.nodup_cons.mp hn
    by_cases e : id = target
    · subst id
      simp only [splitIds, List.flatMap_cons, beq_self_eq_true, if_true, List.cons_append,
        List.nil_append]
      rw [← splitIds, splitIds_miss _ _ _ hrest]
      exact List.Perm.swap _ _ _
    · have hmrest : target ∈ rest := (List.mem_cons.mp hm).resolve_left (Ne.symm e)
      simp only [splitIds, List.flatMap_cons, beq_eq_false_iff_ne.mpr e, Bool.false_eq_true,
        if_false, List.singleton_append]
      exact ((ih hnrest hmrest).cons id).trans (List.Perm.swap _ _ _)

theorem leaves_splitAt_perm (t : Tree ρ) (target : Nat) (dir : Dir) (fresh : Nat) (ratio : ρ)
    (hn : t.leaves.Nodup) (hm : target ∈ t.leaves) :
    (t.splitAt target dir fresh ratio).leaves.Perm (t.leaves ++ [fresh]) := by
  rw [leaves_splitAt]
  exact (splitIds_perm target fresh t.leaves hn hm).trans (List.perm_append_singleton _ _).symm

private theorem insertAfter_perm (target fresh : Nat) (ids : List Nat) :
    (insertAfter target fresh ids).Perm (fresh :: ids) := by
  induction ids with
  | nil => exact List.Perm.refl _
  | cons id rest ih =>
    unfold insertAfter
    split
    · exact List.Perm.swap _ _ _
    · exact (ih.cons id).trans (List.Perm.swap _ _ _)

theorem split_wf (ops : RatioOps ρ) {l : Layout ρ} (hw : WF l) (target : Nat) (dir : Dir)
    (fresh : Nat) (ratio : ρ) (focus append : Bool) :
    WF (splitLayout ops l target dir fresh ratio focus append).1 := by
  unfold splitLayout
  split
  next hc =>
    simp only [Bool.and_eq_true, Bool.not_eq_eq_eq_not, Bool.not_true] at hc
    have hm : l.root.leaves.contains target = true := hc.1
    have hfresh : fresh ∉ l.root.leaves := by
      intro h
      have h2 := hc.2
      rw [List.contains_iff_mem.mpr h] at h2
      exact Bool.noConfusion h2
    have hroot := splitIds_perm target fresh l.root.leaves hw.nodup
      (List.contains_iff_mem.mp hm)
    rw [← leaves_splitAt l.root target dir fresh (ops.clamp ratio)] at hroot
    have horder : (if append then l.order ++ [fresh] else
        insertAfter target fresh l.order).Perm (fresh :: l.order) := by
      cases append
      · exact insertAfter_perm _ _ _
      · exact List.perm_append_singleton _ _
    refine ⟨hroot.symm.nodup (List.nodup_cons.mpr ⟨hfresh, hw.nodup⟩), ?_,
      horder.symm.nodup (List.nodup_cons.mpr ⟨fun h => hfresh ((hw.order_mem _).mp h), hw.order_nodup⟩),
      ?_⟩
    · apply hroot.mem_iff.mpr
      cases focus
      · exact List.mem_cons_of_mem _ hw.focus_mem
      · simp
    · intro id
      rw [horder.mem_iff, hroot.mem_iff]
      simp only [List.mem_cons, hw.order_mem]
  next => exact hw

end IkesuLayout
