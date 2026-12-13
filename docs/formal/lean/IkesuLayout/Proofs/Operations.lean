import IkesuLayout.Proofs.Split
import IkesuLayout.Proofs.Remove
import IkesuLayout.Proofs.Presets

namespace IkesuLayout

theorem step_wf : Spec.StepWF := by
  intro ρ ops area l op hw admissible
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
  | focusDir dir => exact focusDir_wf ops area dir hw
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
  intro ρ ops area l actions
  induction actions generalizing l with
  | nil => intro hw _; exact hw
  | cons op rest ih =>
    intro hw h
    exact ih _ (step_wf ρ ops area l op hw h.1) h.2

end IkesuLayout
