import IkesuLayout.Spec

namespace IkesuLayout

theorem Tree.firstLeaf_mem (t : Tree ρ) : t.firstLeaf ∈ t.leaves := by
  induction t with
  | leaf id => simp
  | split dir ratio a b ha hb => simp [ha]

theorem mem_unique (ids : List Nat) (id : Nat) : id ∈ unique ids ↔ id ∈ ids := by
  induction ids with
  | nil => simp [unique]
  | cons a rest ih =>
    by_cases h : id = a <;> simp [unique, ih, h]

theorem unique_nodup (ids : List Nat) : (unique ids).Nodup := by
  induction ids with
  | nil => simp [unique]
  | cons a rest ih =>
    exact List.nodup_cons.mpr ⟨by simp, ih.filter _⟩

theorem sanitizeOrder_mem (leaves order : List Nat) (id : Nat) :
    id ∈ sanitizeOrder leaves order ↔ id ∈ leaves := by
  simp only [sanitizeOrder, mem_unique, List.mem_append, List.mem_filter,
    List.contains_iff_mem]
  exact ⟨fun h => h.elim And.right _root_.id, Or.inr⟩

theorem new_wf : Spec.NewWF := by
  intro ρ id
  exact ⟨by simp [new], by simp [new], by simp [new], by simp [new]⟩

theorem restore_wf : Spec.RestoreWF := by
  intro ρ root focus order h
  refine ⟨h, ?_, ?_, sanitizeOrder_mem _ _⟩
  · simp only [restore, List.contains_iff_mem]
    split
    · assumption
    · exact root.firstLeaf_mem
  · exact unique_nodup _

theorem wfBool_iff : Spec.WfBoolIff := by
  intro ρ l
  simp only [wfBool, Bool.and_eq_true, decide_eq_true_eq, List.contains_iff_mem,
    List.all_eq_true]
  constructor
  · rintro ⟨⟨⟨⟨hn, hf⟩, hon⟩, ho⟩, hr⟩
    exact ⟨hn, hf, hon, fun id => ⟨ho id, hr id⟩⟩
  · intro h
    exact ⟨⟨⟨⟨h.nodup, h.focus_mem⟩, h.order_nodup⟩,
      fun id hm => (h.order_mem id).mp hm⟩,
      fun id hm => (h.order_mem id).mpr hm⟩

example : wfBool (ρ := Unit) ⟨.split .vertical () (.leaf 1) (.leaf 1), 1, [1]⟩ = false := by
  decide

example : wfBool (ρ := Unit) ⟨.leaf 1, 2, [1]⟩ = false := by
  decide

end IkesuLayout
