import IkesuLayout.Proofs.Geometry

namespace IkesuLayout

theorem WF.withFocus {l : Layout ρ} (hw : WF l) {focus : Nat}
    (hf : focus ∈ l.root.leaves) : WF { l with focus } :=
  ⟨hw.nodup, hf, hw.order_nodup, hw.order_mem⟩

theorem WF.withRoot {l : Layout ρ} (hw : WF l) {root : Tree ρ}
    (hp : l.root.leaves.Perm root.leaves) : WF { l with root } :=
  ⟨hp.nodup hw.nodup, hp.mem_iff.mp hw.focus_mem, hw.order_nodup,
    fun id => (hw.order_mem id).trans hp.mem_iff⟩

theorem WF.withOrder {l : Layout ρ} (hw : WF l) (order : List Nat) :
    WF { l with order := sanitizeOrder l.root.leaves order } :=
  ⟨hw.nodup, hw.focus_mem, unique_nodup _, sanitizeOrder_mem _ _⟩

theorem Tree.leaves_ne_nil (t : Tree ρ) : t.leaves ≠ [] := by
  intro h
  have hm := t.firstLeaf_mem
  simp [h] at hm

private theorem getD_mem_of_getElem? {xs : List α} {i : Nat} {fallback : α}
    (h : fallback ∈ xs) : xs[i]?.getD fallback ∈ xs := by
  cases he : xs[i]? with
  | none => exact h
  | some x => exact List.mem_of_getElem? he

theorem cycle_wf {l : Layout ρ} (hw : WF l) (next : Bool) : WF (cycleLayout l next) := by
  apply hw.withFocus
  apply (sanitizeOrder_mem _ _ _).mp
  apply getD_mem_of_getElem?
  exact (sanitizeOrder_mem _ _ _).mpr hw.focus_mem

private theorem nearer_mem (dir : Nav) (focus : Nat) (origin : Rect)
    (ps : List Pane) (best : Option Pane) (hb : ∀ b ∈ best, b ∈ ps) (p : Pane)
    (hp : p ∈ ps) :
    ∀ b ∈ nearer dir focus origin best p, b ∈ ps := by
  intro b h
  unfold nearer at h
  split at h
  · simpa using (Option.mem_some_iff.mp h ▸ hp)
  · exact hb b h

private theorem best_mem (dir : Nav) (focus : Nat) (origin : Rect)
    (ps remaining : List Pane) (best : Option Pane)
    (ha : ∀ p ∈ remaining, p ∈ ps) (hb : ∀ p ∈ best, p ∈ ps) :
    ∀ p ∈ remaining.foldl (nearer dir focus origin) best, p ∈ ps := by
  induction remaining generalizing best with
  | nil => exact hb
  | cons p rest ih =>
    exact ih _ (fun q hq => ha q (List.mem_cons_of_mem p hq))
      (nearer_mem dir focus origin ps best hb p (ha p (by simp)))

theorem focusDir_wf (ops : RatioOps ρ) (area : Rect) (dir : Nav) {l : Layout ρ}
    (hw : WF l) : WF (focusDirLayout ops l dir area) := by
  apply hw.withFocus
  let ps := panes ops l.root area
  let origin := ((ps.find? (·.id == l.focus)).map Pane.rect).getD ⟨0, 0, 0, 0⟩
  change ((ps.foldl (nearer dir l.focus origin) none).map Pane.id).getD l.focus ∈ l.root.leaves
  cases heq : ps.foldl (nearer dir l.focus origin) none with
  | none => exact hw.focus_mem
  | some p =>
    have hm := best_mem dir l.focus origin ps ps none (fun _ h => h) (by simp) p (by simp [heq])
    rw [← panes_ids ρ ops l.root area]
    exact List.mem_map_of_mem hm

theorem Tree.leaves_mapIds (t : Tree ρ) (f : Nat → Nat) :
    (t.mapIds f).leaves = t.leaves.map f := by
  induction t <;> simp [Tree.mapIds, *]

private theorem swapId_involution (a b id : Nat) :
    swapId a b (swapId a b id) = id := by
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

theorem swap_wf {l : Layout ρ} (hw : WF l) {a b : Nat}
    (ha : a ∈ l.root.leaves) (hb : b ∈ l.root.leaves) :
    WF { l with root := l.root.mapIds (swapId a b) } := by
  have swap_mem (id : Nat) (hm : id ∈ l.root.leaves) :
      swapId a b id ∈ l.root.leaves := by
    unfold swapId
    split
    · exact hb
    · split
      · exact ha
      · exact hm
  have hmem (id : Nat) :
      id ∈ (l.root.mapIds (swapId a b)).leaves ↔ id ∈ l.root.leaves := by
    rw [Tree.leaves_mapIds, List.mem_map]
    constructor
    · rintro ⟨x, hx, rfl⟩
      exact swap_mem x hx
    · intro h
      exact ⟨swapId a b id, swap_mem id h, swapId_involution a b id⟩
  have hinj : ∀ x y, swapId a b x = swapId a b y → x = y := by
    intro x y h
    simpa only [swapId_involution] using congrArg (swapId a b) h
  have hn : (l.root.mapIds (swapId a b)).leaves.Nodup := by
    rw [Tree.leaves_mapIds, List.Nodup, List.pairwise_map]
    exact hw.nodup.imp (fun h e => h (hinj _ _ e))
  exact ⟨hn, (hmem _).mpr hw.focus_mem, hw.order_nodup,
    fun id => (hw.order_mem id).trans (hmem id).symm⟩

theorem Tree.leaves_fill (t : Tree ρ) (ids : List Nat) (h : ids.length = t.leaves.length) :
    (t.fill ids).leaves = ids := by
  induction t generalizing ids with
  | leaf id =>
    cases ids with
    | nil => simp at h
    | cons x rest => simp at h; simp [Tree.fill, h]
  | split dir ratio a b ha hb =>
    simp only [Tree.leaves, List.length_append] at h
    have htake : (ids.take a.leaves.length).length = a.leaves.length := by
      simp only [List.length_take]
      omega
    have hdrop : (ids.drop a.leaves.length).length = b.leaves.length := by
      simp only [List.length_drop]
      omega
    simp only [Tree.fill, Tree.leaves, ha _ htake, hb _ hdrop, List.take_append_drop]

private theorem rotateIds_perm (forward : Bool) (ids : List Nat) : (rotateIds forward ids).Perm ids := by
  cases ids with
  | nil => exact List.Perm.refl _
  | cons a rest =>
    cases forward
    · exact List.perm_append_singleton a rest
    · change (rest.getLastD a :: (a :: rest).dropLast).Perm (a :: rest)
      have hne : a :: rest ≠ [] := by simp
      have h := List.dropLast_concat_getLast hne
      rw [List.getLast_eq_getLastD] at h
      exact (List.perm_append_singleton _ _).symm.trans (List.Perm.of_eq h)

theorem rotate_wf {l : Layout ρ} (hw : WF l) (forward : Bool) :
    WF { l with root := l.root.fill (rotateIds forward l.root.leaves) } := by
  apply hw.withRoot
  have hp := rotateIds_perm forward l.root.leaves
  rw [Tree.leaves_fill _ _ hp.length_eq]
  exact hp.symm

theorem Tree.leaves_equalize (t : Tree ρ) (ops : RatioOps ρ) :
    (t.equalize ops).leaves = t.leaves := by
  induction t <;> simp [Tree.equalize, *]

theorem Tree.leaves_editRatio (t : Tree ρ) (f : ρ → Option ρ) (path : List Bool) :
    (t.editRatio f path).1.leaves = t.leaves := by
  induction t generalizing path with
  | leaf id => cases path <;> rfl
  | split d r a b ha hb =>
    cases path with
    | nil => cases hr : f r <;> simp [Tree.editRatio, hr]
    | cons first rest => cases first <;> simp [Tree.editRatio, ha, hb]

theorem resize_wf (ops : RatioOps ρ) {l : Layout ρ} (hw : WF l) (pane : Nat) (dir : Nav)
    (delta : ρ) : WF (resizeLayout ops l pane dir delta).1 := by
  unfold resizeLayout
  split
  · exact hw
  · apply hw.withRoot
    rw [Tree.leaves_editRatio]

end IkesuLayout
