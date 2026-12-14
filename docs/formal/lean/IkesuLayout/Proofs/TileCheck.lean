import IkesuLayout.Spec

namespace IkesuLayout

private theorem mem_axisSamples {lo hi : Int} {edges : List Int} {x : Int} :
    x ∈ axisSamples lo hi edges ↔ (x ∈ lo :: edges) ∧ lo ≤ x ∧ x < hi := by
  simp only [axisSamples, List.mem_filter, List.mem_eraseDups, decide_eq_true_eq]

-- Pick the greatest boundary at or below the cell on this axis. The area
-- origin acts as a boundary even if it is absent from every pane.
private theorem representative (edges : List Int) (lo point : Int) (hlo : lo ≤ point) :
    ∃ r ∈ lo :: edges, lo ≤ r ∧ r ≤ point ∧ ∀ e ∈ edges, e ≤ point → e ≤ r := by
  induction edges with
  | nil => exact ⟨lo, by simp, Int.le_refl _, hlo, by simp⟩
  | cons e rest ih =>
    obtain ⟨r, hr, lower, upper, greatest⟩ := ih
    by_cases h : e ≤ point ∧ r < e
    · refine ⟨e, by simp, by omega, h.1, ?_⟩
      intro u hu hp
      rcases List.mem_cons.mp hu with rfl | hu
      · exact Int.le_refl _
      · have := greatest u hu hp
        omega
    · refine ⟨r, ?_, lower, upper, ?_⟩
      · simp only [List.mem_cons] at hr ⊢
        exact hr.elim Or.inl (fun h => Or.inr (Or.inr h))
      · intro u hu hp
        rcases List.mem_cons.mp hu with rfl | hu
        · omega
        · exact greatest u hu hp

private theorem representative_sample (edges : List Int) (lo hi point : Int)
    (hlo : lo ≤ point) (hhi : point < hi) :
    ∃ r ∈ axisSamples lo hi edges, r ≤ point ∧ ∀ e ∈ edges, e ≤ point → e ≤ r := by
  obtain ⟨r, hr, lower, upper, greatest⟩ := representative edges lo point hlo
  exact ⟨r, mem_axisSamples.mpr ⟨hr, lower, by omega⟩, upper, greatest⟩

private theorem sample_contains_iff (ps : List Pane) (p : Pane) (hp : p ∈ ps)
    {x y rx ry : Int} (hx : rx ≤ x) (hy : ry ≤ y)
    (ex : ∀ e ∈ xEdges ps, e ≤ x → e ≤ rx)
    (ey : ∀ e ∈ yEdges ps, e ≤ y → e ≤ ry) :
    p.rect.contains x y ↔ p.rect.contains rx ry := by
  have px : p.rect.x ∈ xEdges ps := List.mem_flatMap.mpr ⟨p, hp, by simp⟩
  have pr : p.rect.right ∈ xEdges ps := List.mem_flatMap.mpr ⟨p, hp, by simp⟩
  have py : p.rect.y ∈ yEdges ps := List.mem_flatMap.mpr ⟨p, hp, by simp⟩
  have pb : p.rect.bottom ∈ yEdges ps := List.mem_flatMap.mpr ⟨p, hp, by simp⟩
  simp only [Rect.contains]
  constructor
  · rintro ⟨left, right, top, bottom⟩
    exact ⟨ex _ px left, by omega, ey _ py top, by omega⟩
  · rintro ⟨left, right, top, bottom⟩
    refine ⟨by omega, ?_, by omega, ?_⟩
    · by_cases h : p.rect.right ≤ x
      · have := ex _ pr h
        omega
      · omega
    · by_cases h : p.rect.bottom ≤ y
      · have := ey _ pb h
        omega
      · omega

theorem tileBool_iff : Spec.TileBoolIff := by
  intro ps area
  simp only [tileBool, List.all_eq_true, decide_eq_true_eq, List.countP_eq_length_filter, Spec.Tiles]
  constructor
  · intro h x y hcell
    obtain ⟨left, right, top, bottom⟩ := hcell
    obtain ⟨rx, hxs, hx, ex⟩ := representative_sample (xEdges ps) area.x area.right x left right
    obtain ⟨ry, hys, hy, ey⟩ := representative_sample (yEdges ps) area.y area.bottom y top bottom
    have hf : ps.filter (fun p => decide (p.rect.contains x y)) =
        ps.filter (fun p => decide (p.rect.contains rx ry)) :=
      List.filter_congr fun p hp => decide_eq_decide.mpr (sample_contains_iff ps p hp hx hy ex ey)
    rw [hf]
    exact h rx hxs ry hys
  · intro h x hxs y hys
    obtain ⟨_, left, right⟩ := mem_axisSamples.mp hxs
    obtain ⟨_, top, bottom⟩ := mem_axisSamples.mp hys
    exact h x y ⟨left, right, top, bottom⟩

end IkesuLayout
