import Lean
import IkesuLayout

open Lean
open Lean.Elab.Command

private def claims : List (Name × Name) :=
  [(`IkesuLayout.admissible_step_exists, `IkesuLayout.Spec.AdmissibleStepExists),
   (`IkesuLayout.tileBool_iff, `IkesuLayout.Spec.TileBoolIff),
   (`IkesuLayout.new_wf, `IkesuLayout.Spec.NewWF),
   (`IkesuLayout.restore_wf, `IkesuLayout.Spec.RestoreWF),
   (`IkesuLayout.wfBool_iff, `IkesuLayout.Spec.WfBoolIff),
   (`IkesuLayout.panes_ids, `IkesuLayout.Spec.PanesIds),
   (`IkesuLayout.panes_inside, `IkesuLayout.Spec.PanesInside),
   (`IkesuLayout.panes_tile, `IkesuLayout.Spec.PanesTile),
   (`IkesuLayout.focused_unique, `IkesuLayout.Spec.FocusedUnique),
   (`IkesuLayout.step_wf, `IkesuLayout.Spec.StepWF),
   (`IkesuLayout.run_wf, `IkesuLayout.Spec.RunWF),
   (`IkesuLayout.rotate_leaves, `IkesuLayout.Spec.RotateLeaves),
   (`IkesuLayout.rotate_inverse, `IkesuLayout.Spec.RotateInverse),
   (`IkesuLayout.swap_involution, `IkesuLayout.Spec.SwapInvolution),
   (`IkesuLayout.ratio_only_keeps_leaves, `IkesuLayout.Spec.RatioOnlyKeepsLeaves)]

private def allowed : List Name := [`propext, `Classical.choice, `Quot.sound]

run_cmd do
  let env ← getEnv
  for (proofName, specName) in claims do
    let some (.thmInfo proof) := env.checked.get.find? proofName
      | throwError "{proofName}: expected a checked theorem"
    unless proof.type == .const specName [] do
      throwError "{proofName}: type must be exactly the constant {specName}"
    let axioms ← collectAxioms proofName
    for name in axioms do
      unless allowed.contains name do
        throwError "{proofName}: unexpected axiom {name}"
    let names := (axioms.map (·.toString)).qsort (· < ·)
    liftIO <| IO.println s!"{proofName}\t{specName}\t{String.intercalate "," names.toList}"

-- Every proposition stated in IkesuLayout.Spec must be claimed above, so a
-- new specification cannot be added without being proved and audited.
run_cmd do
  let env ← getEnv
  let claimed := claims.map (·.2)
  for (name, info) in env.constants.toList do
    if (`IkesuLayout.Spec).isPrefixOf name then
      if let .defnInfo d := info then
        if d.type == .sort .zero && !claimed.contains name then
          throwError "{name}: Spec proposition has no audited claim"
