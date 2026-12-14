import IkesuLayout.Proofs.Tree

namespace IkesuLayout

private theorem inside_trans {a b c : Rect} (hab : a.inside b) (hbc : b.inside c) :
    a.inside c := by
  simp only [Rect.inside] at *
  omega

private theorem contains_inside {a b : Rect} {x y : Int}
    (hab : a.inside b) (ha : a.contains x y) : b.contains x y := by
  simp only [Rect.inside, Rect.contains] at *
  omega

private theorem split_inside (ops : RatioOps ρ) (area : Rect) (dir : Dir) (ratio : ρ) :
    (splitRect ops area dir ratio).1.inside area ∧
    (splitRect ops area dir ratio).2.inside area := by
  cases dir
  · have h := Nat.min_le_right (ops.cut area.w ratio) area.w
    simp only [splitRect, Rect.inside, Rect.right, Rect.bottom]
    omega
  · have h := Nat.min_le_right (ops.cut area.h ratio) area.h
    simp only [splitRect, Rect.inside, Rect.right, Rect.bottom]
    omega

private theorem split_partition (ops : RatioOps ρ) (area : Rect) (dir : Dir) (ratio : ρ)
    (x y : Int) (harea : area.contains x y) :
    let ab := splitRect ops area dir ratio
    (ab.1.contains x y ∧ ¬ ab.2.contains x y) ∨ (ab.2.contains x y ∧ ¬ ab.1.contains x y) := by
  cases dir
  · have h := Nat.min_le_right (ops.cut area.w ratio) area.w
    simp only [splitRect, Rect.contains, Rect.right, Rect.bottom] at *
    omega
  · have h := Nat.min_le_right (ops.cut area.h ratio) area.h
    simp only [splitRect, Rect.contains, Rect.right, Rect.bottom] at *
    omega

theorem panes_ids : Spec.PanesIds := by
  intro ρ ops t
  induction t with
  | leaf id => intro area; rfl
  | split dir ratio a b ha hb => intro area; simp [panes, ha, hb]

theorem panes_inside : Spec.PanesInside := by
  intro ρ ops t
  induction t with
  | leaf id =>
    intro area p h
    simp [panes] at h
    subst p
    exact ⟨Int.le_refl _, Int.le_refl _, Int.le_refl _, Int.le_refl _⟩
  | split dir ratio a b ha hb =>
    intro area p hp
    have h := split_inside ops area dir ratio
    simp only [panes, List.mem_append] at hp
    exact hp.elim (fun pa => inside_trans (ha _ p pa) h.1)
      (fun pb => inside_trans (hb _ p pb) h.2)

private theorem filter_outside (ops : RatioOps ρ) (t : Tree ρ) (area : Rect) (x y : Int)
    (hout : ¬ area.contains x y) :
    (panes ops t area).filter (fun p => decide (p.rect.contains x y)) = [] := by
  apply List.filter_eq_nil_iff.mpr
  intro p hp
  intro h
  exact hout (contains_inside (panes_inside ρ ops t area p hp) (of_decide_eq_true h))

theorem panes_tile : Spec.PanesTile := by
  intro ρ ops t
  induction t with
  | leaf id => intro area x y h; simp [panes, h]
  | split dir ratio a b ha hb =>
    intro area x y h
    rcases split_partition ops area dir ratio x y h with ⟨inA, outB⟩ | ⟨inB, outA⟩
    · simp only [panes, List.filter_append, List.length_append]
      rw [filter_outside ops b _ x y outB, ha _ x y inA]
      rfl
    · simp only [panes, List.filter_append, List.length_append]
      rw [filter_outside ops a _ x y outA, hb _ x y inB]
      rfl

theorem focused_unique : Spec.FocusedUnique := by
  intro ρ ops l area hw
  have h := hw.nodup.count (a := l.focus)
  rw [if_pos hw.focus_mem, ← panes_ids ρ ops l.root area] at h
  rw [List.count_eq_countP, List.countP_map, List.countP_eq_length_filter] at h
  exact h

end IkesuLayout
