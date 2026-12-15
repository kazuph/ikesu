import IkesuLayout.Proofs.Operations

namespace IkesuLayout

theorem Tree.fill_fill (t : Tree ρ) (xs ys : List Nat) (hx : xs.length = t.leaves.length)
    (hy : ys.length = t.leaves.length) : (t.fill xs).fill ys = t.fill ys := by
  induction t generalizing xs ys with
  | leaf id =>
    cases ys with
    | nil => simp at hy
    | cons y rest => simp at hy; subst hy; simp [Tree.fill]
  | split dir ratio a b ha hb =>
    simp only [Tree.leaves, List.length_append] at hx hy
    have hxa : (xs.take a.leaves.length).length = a.leaves.length := by simp; omega
    have hxb : (xs.drop a.leaves.length).length = b.leaves.length := by simp; omega
    have hya : (ys.take a.leaves.length).length = a.leaves.length := by simp; omega
    have hyb : (ys.drop a.leaves.length).length = b.leaves.length := by simp; omega
    simp only [Tree.fill, Tree.leaves_fill _ _ hxa, hxa, ha _ _ hxa hya, hb _ _ hxb hyb]

theorem Tree.fill_self (t : Tree ρ) : t.fill t.leaves = t := by
  induction t with
  | leaf id => simp [Tree.fill]
  | split dir ratio a b ha hb =>
    simp [Tree.fill, ha, hb]

theorem rotateIds_length (forward : Bool) (ids : List Nat) :
    (rotateIds forward ids).length = ids.length := by
  cases ids with
  | nil => rfl
  | cons a rest =>
    cases forward
    · simp [rotateIds]
    · simp [rotateIds]

private theorem rotate_true_cons (a : Nat) (rest : List Nat) :
    rotateIds true (a :: rest) = (a :: rest).getLast (by simp) :: (a :: rest).dropLast := by
  simp only [rotateIds, if_true]
  rw [List.getLast_eq_getLastD]

theorem rotateIds_inverse (forward : Bool) (ids : List Nat) :
    rotateIds (!forward) (rotateIds forward ids) = ids := by
  cases ids with
  | nil => cases forward <;> rfl
  | cons a rest =>
    cases forward
    · -- rotate back: the last element returns to the front.
      show rotateIds true (rest ++ [a]) = a :: rest
      cases rest with
      | nil => rfl
      | cons b tail =>
        rw [show b :: tail ++ [a] = b :: (tail ++ [a]) from rfl, rotate_true_cons]
        rw [List.cons.injEq]
        have e : b :: (tail ++ [a]) = (b :: tail) ++ [a] := rfl
        refine ⟨?_, ?_⟩
        · simp [List.getLast_eq_getElem, List.getElem_append_right]
        · rw [e, List.dropLast_concat]
    · rw [rotate_true_cons]
      show (a :: rest).dropLast ++ [(a :: rest).getLast (by simp)] = a :: rest
      exact List.dropLast_concat_getLast (by simp)

theorem rotate_leaves : Spec.RotateLeaves := by
  intro ρ ops l forward
  simp only [step, stepResult]
  exact Tree.leaves_fill _ _ (rotateIds_length _ _)

theorem rotate_inverse : Spec.RotateInverse := by
  intro ρ ops l forward
  simp only [step, stepResult]
  have h1 := rotateIds_length forward l.root.leaves
  rw [Tree.leaves_fill _ _ h1, rotateIds_inverse]
  rw [Tree.fill_fill _ _ _ h1 rfl, Tree.fill_self]

private theorem swapId_twice (a b id : Nat) : swapId a b (swapId a b id) = id := by
  by_cases hab : a = b
  · subst b
    by_cases h : id = a <;> simp [swapId, h]
  · by_cases ha : id = a
    · subst id
      simp [swapId, Ne.symm hab]
    · by_cases hb : id = b
      · subst id
        simp [swapId, Ne.symm hab]
      · simp [swapId, ha, hb]

private theorem Tree.mapIds_comp (t : Tree ρ) (f g : Nat → Nat) :
    (t.mapIds f).mapIds g = t.mapIds (g ∘ f) := by
  induction t <;> simp [Tree.mapIds, *]

private theorem Tree.mapIds_id (t : Tree ρ) (f : Nat → Nat) (h : ∀ x, f x = x) :
    t.mapIds f = t := by
  induction t <;> simp [Tree.mapIds, *]

theorem swap_involution : Spec.SwapInvolution := by
  intro ρ ops l a b
  simp only [step, stepResult]
  by_cases hc : (a != b && l.root.leaves.contains a && l.root.leaves.contains b) = true
  · have ha : l.root.leaves.contains a = true := by simp_all
    have hb : l.root.leaves.contains b = true := by simp_all
    have ha' : (l.root.mapIds (swapId a b)).leaves.contains a = true := by
      rw [Tree.leaves_mapIds]
      simp only [List.contains_iff_mem, List.mem_map] at hb ⊢
      exact ⟨b, hb, by simp [swapId]⟩
    have hb' : (l.root.mapIds (swapId a b)).leaves.contains b = true := by
      rw [Tree.leaves_mapIds]
      simp only [List.contains_iff_mem, List.mem_map] at ha ⊢
      refine ⟨a, ha, ?_⟩
      by_cases hab : a = b
      · simp [swapId, hab]
      · simp [swapId]
    have hc' : (a != b && (l.root.mapIds (swapId a b)).leaves.contains a &&
        (l.root.mapIds (swapId a b)).leaves.contains b) = true := by
      simp only [Bool.and_eq_true] at hc ⊢
      exact ⟨⟨hc.1.1, ha'⟩, hb'⟩
    simp only [hc, if_true, hc']
    rw [Tree.mapIds_comp]
    exact Tree.mapIds_id _ _ (fun x => swapId_twice a b x)
  · rw [if_neg hc]
    dsimp only
    rw [if_neg hc]

theorem ratio_only_keeps_leaves : Spec.RatioOnlyKeepsLeaves := by
  intro ρ ops l path ratio
  refine ⟨?_, ?_⟩
  · simp only [step, stepResult, Tree.leaves_equalize]
  · simp only [step, stepResult, Tree.leaves_editRatio]

end IkesuLayout
