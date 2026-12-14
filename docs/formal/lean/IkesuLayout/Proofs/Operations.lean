import IkesuLayout.Proofs.Split
import IkesuLayout.Proofs.Remove
import IkesuLayout.Proofs.Presets

namespace IkesuLayout

theorem step_wf : Spec.StepWF := by
  intro ρ ops l op hw admissible
  cases op with
  | splitAt target dir fresh ratio focus =>
    exact split_wf ops hw target dir fresh ratio focus false admissible
  | close pane => exact close_wf hw pane true
  | focus pane =>
    simp only [step, stepResult]
    split
    · apply hw.withFocus
      exact List.contains_iff_mem.mp (by assumption)
    · exact hw
  | cycle next => exact cycle_wf hw next
  | focusDir dir area => exact focusDir_wf ops area dir hw
  | swapLeaves a b =>
    simp only [step, stepResult]
    split
    · rename_i h
      simp only [Bool.and_eq_true, List.contains_iff_mem] at h
      exact swap_wf hw h.1.2 h.2
    · exact hw
  | rotate forward => exact rotate_wf hw forward
  | equalize =>
    apply hw.withRoot
    rw [Tree.leaves_equalize]
  | moveToSide pane side => exact move_wf ops hw pane side
  | resizeDir pane dir delta => exact resize_wf ops hw pane dir delta
  | cyclePresets => exact presets_wf ops hw
  | splitImplicit dir fresh ratio focus =>
    simp only [step, stepResult]
    split
    · exact hw
    · exact split_wf ops hw _ dir fresh ratio focus true admissible
  | removeLeaf pane => exact close_wf hw pane false
  | splitFocused dir fresh => exact split_wf ops hw l.focus dir fresh ops.half true false admissible
  | setRatioAt path ratio =>
    apply hw.withRoot
    rw [Tree.leaves_editRatio]
  | setOrder ids => exact hw.withOrder ids

theorem run_wf : Spec.RunWF := by
  intro ρ ops l actions
  induction actions generalizing l with
  | nil => intro hw _; exact hw
  | cons op rest ih =>
    intro hw h
    exact ih _ (step_wf ρ ops l op hw h.1) h.2


private theorem le_sum_of_mem (ids : List Nat) (id : Nat) (h : id ∈ ids) : id ≤ ids.sum := by
  induction ids with
  | nil => simp at h
  | cons a rest ih =>
    simp only [List.sum_cons]
    rcases List.mem_cons.mp h with rfl | hr
    · omega
    · have := ih hr
      omega

theorem admissible_step_exists : Spec.AdmissibleStepExists := by
  intro ρ ops l hw
  let id := l.root.leaves.sum + 1
  have hfresh : id ∉ l.root.leaves := by
    intro hm
    have h := le_sum_of_mem l.root.leaves id hm
    omega
  refine ⟨id, hfresh, ?_, step_wf ρ ops l (.splitFocused .vertical id) hw hfresh, ?_, ?_⟩
  · simp [stepResult, splitLayout, hw.focus_mem]
  · simpa [step, stepResult, splitLayout, hw.focus_mem] using
      leaves_splitAt_perm l.root l.focus .vertical id (ops.clamp ops.half) hw.nodup hw.focus_mem
  · simp [step, stepResult, splitLayout, hw.focus_mem]

end IkesuLayout
